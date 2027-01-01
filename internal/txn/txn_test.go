package txn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

var (
	before  = map[string]string{"mods/a/main.js": "old", "mods/a/gone.js": "gone", "keep": "mine"}
	after   = map[string]string{"mods/a/main.js": "new", "mods/b/x.js": "x", "keep": "mine"}
	changes = []Change{{Path: "mods/b/x.js", New: []byte("x"), Mode: 0o644}, {Path: "mods/a/gone.js", Old: []byte("gone")}, {Path: "mods/a/main.js", Old: []byte("old"), New: []byte("new")}, {Path: "mods/a/none.js"}}
)

type stage struct {
	*testing.T
	dir, root string
	*Store
}

func newStage(t *testing.T) *stage {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	s := &stage{T: t, dir: dir, root: dir + "/root"}
	s.ok(err)
	for path, text := range before {
		s.put(path, text)
	}
	s.Store = &Store{Tool: "test", Root: s.root, Dir: dir + "/state/outrider/test"}
	return s
}

func (s *stage) ok(err error) {
	s.Helper()
	if err != nil {
		s.Fatal(err)
	}
}

func (s *stage) put(path, text string) {
	s.Helper()
	path = filepath.Join(s.root, path)
	s.ok(os.MkdirAll(filepath.Dir(path), 0o755))
	s.ok(os.WriteFile(path, []byte(text), 0o644))
}

func (s *stage) files() map[string]string {
	s.Helper()
	out := map[string]string{}
	s.ok(filepath.WalkDir(s.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		rel, _ := filepath.Rel(s.root, path)
		out[rel] = string(data)
		return err
	}))
	return out
}

func (s *stage) is(want map[string]string) {
	s.Helper()
	if got := s.files(); !maps.Equal(got, want) {
		s.Fatal(got, want)
	}
}

// fails 要求返回可以展示给用户的错误，内容符合 want。
func (s *stage) fails(err error, want string) {
	s.Helper()
	if _, ok := errors.AsType[Problem](err); !ok || !regexp.MustCompile("(?s)"+want).MatchString(err.Error()) {
		s.Fatalf("%v，应为 %s", err, want)
	}
}

// locked 取得锁再执行。并行用例启动子进程的瞬间，子进程也持有这里打开的锁文件，因此稍等再试。
func (s *Store) locked(action func() error) error {
	release, err := s.Lock()
	for end := time.Now().Add(5 * time.Second); err != nil && strings.Contains(err.Error(), "另一个") && time.Now().Before(end); release, err = s.Lock() {
		time.Sleep(time.Millisecond)
	}
	if err != nil {
		return err
	}
	defer release()
	return action()
}

func (s *Store) apply(changes []Change) error {
	return s.locked(func() error {
		_, err := s.Commit(context.Background(), changes, map[string]int{"v": 1}, "测试")
		return err
	})
}

func (s *Store) restore(keep bool) (done *Recovery, err error) {
	err = s.locked(func() error { done, err = s.Recover(keep); return err })
	return done, err
}

func (s *stage) data() string {
	s.Helper()
	state, err := s.State()
	s.ok(err)
	return string(state.Data)
}

func (s *stage) unfinished() bool {
	s.Helper()
	p, err := s.Unfinished()
	s.ok(err)
	return p
}

// 强制结束。子进程在指定的一步之前杀死自己，与断电或 kill -9 一样，不执行任何收尾。

// TestKilled 只在子进程中运行，参数为状态、动作和第几步。动作在到达那一步之前完成时正常退出。
func TestKilled(t *testing.T) {
	args := strings.Split(os.Getenv("TXN_KILL"), "|")
	if len(args) != 4 {
		t.Skip("由其他用例运行")
	}
	step, _ := strconv.Atoi(args[3])
	s := &Store{Tool: "test", Root: args[0], Dir: args[1], Undo: args[2] == "undo" || args[2] == "undoable" || args[2] == "state done"}
	die := func() { syscall.Kill(os.Getpid(), syscall.SIGKILL); time.Sleep(time.Minute) } // 信号稍后才到。select {} 会先被判为死锁
	trap(func(op, path string) error {
		if step--; step == 0 || args[2] == "replace" && op == "rename" && strings.HasSuffix(path, "main.js") || args[2] == "state" && op == "rename" && strings.HasSuffix(path, "state.json") || args[2] == "state done" && op == "remove" && strings.HasSuffix(path, "pending.json") {
			die()
		}
		return nil
	})
	var err error
	switch args[2] {
	case "recover":
		_, err = s.restore(false)
	case "undo":
		err = s.revert()
	default:
		err = s.apply(changes)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// trap 在每次改动磁盘之前调用 before，返回还原的函数。
func trap(before func(op, path string) error) (undo func()) {
	real := disk
	disk.rename = func(from, to string) error {
		if err := before("rename", to); err != nil {
			return err
		}
		return real.rename(from, to)
	}
	disk.remove = func(p string) error {
		if err := before("remove", p); err != nil {
			return err
		}
		return real.remove(p) // 保留原来的错误类型
	}
	disk.rmdir = func(p string) error {
		if err := before("rmdir", p); err != nil {
			return err
		}
		return real.rmdir(p)
	}
	disk.mkdirAll = func(p string, m fs.FileMode) error {
		if err := before("mkdir", p); err != nil {
			return err
		}
		return real.mkdirAll(p, m)
	}
	// 强制结束进程不会丢失系统缓存，省去真正的同步。
	disk.sync = func(f *os.File) error { return before("sync", f.Name()) }
	return func() { disk = real }
}

// killed 在子进程中执行 action，返回是否在途中被强制结束。
func (s *stage) killed(action string, step int) bool {
	s.Helper()
	self, err := os.Executable()
	s.ok(err)
	c := exec.Command(self, "-test.run=^TestKilled$")
	c.Env = append(os.Environ(), fmt.Sprintf("TXN_KILL=%s|%s|%s|%d", s.root, s.Dir, action, step), "GORACE=atexit_sleep_ms=0")
	out, err := c.CombinedOutput()
	if err == nil {
		return false
	}
	if st, ok := c.ProcessState.Sys().(syscall.WaitStatus); !ok || st.Signal() != syscall.SIGKILL {
		s.Fatal(err, string(out))
	}
	return true
}

// steps 对每一步并行执行 check，直到操作在被结束之前就已完成。
func steps(t *testing.T, check func(s *stage, step int) (killed bool)) {
	const limit = 60
	most := make([]bool, limit)
	t.Run("步", func(t *testing.T) {
		for step := 1; step < limit; step++ {
			t.Run(strconv.Itoa(step), func(t *testing.T) { t.Parallel(); most[step] = check(newStage(t), step) })
		}
	})
	if !most[15] || most[limit-1] {
		t.Fatal("步数不符", most)
	}
}

// 在每一次改动磁盘之前强制结束，恢复后必须是完整的旧状态或新状态。
func TestKillAtEveryStep(t *testing.T) {
	t.Parallel()
	old, new := 0, 0
	results := make(chan bool, 100)
	steps(t, func(s *stage, step int) bool {
		killed := s.killed("apply", step)
		if s.unfinished() {
			s.fails(s.EnsureIdle(), "recover")
			s.fails(s.apply(changes), "recover")
		}
		_, err := s.restore(false)
		s.ok(err)
		done := maps.Equal(s.files(), after)
		if results <- done; !done {
			s.is(before)
			if _, err := os.Stat(s.root + "/mods/b"); err == nil || s.data() != "" {
				s.Fatal("没有还原干净", s.data())
			}
		} else if s.data() != `{"v":1}` && s.data() != "{\n    \"v\": 1\n  }" {
			s.Fatal(s.data())
		}
		if s.unfinished() {
			s.Fatal("仍未完成")
		}
		return killed
	})
	for close(results); ; {
		done, more := <-results
		if !more {
			break
		}
		if done {
			new++
		} else {
			old++
		}
	}
	if old == 0 || new == 0 {
		t.Fatal(old, new)
	}
}

// 强制结束后由别人写入的内容，恢复时不能删除或覆盖。
func TestKillThenOutsideWrites(t *testing.T) {
	t.Parallel()
	mine := map[string]string{"mods/b/x.js": "mine 1", "mods/a/main.js": "mine 2", "mods/a/gone.js": "mine 3"}
	steps(t, func(s *stage, step int) bool {
		killed := s.killed("apply", step)
		for path, text := range mine {
			s.put(path, text)
		}
		if s.unfinished() && s.data() == "" {
			_, err := s.restore(false)
			s.fails(err, "又被修改.*keep-current")
		}
		_, err := s.restore(true)
		s.ok(err)
		want := maps.Clone(mine)
		want["keep"] = "mine"
		s.is(want)
		return killed
	})
}

// 还原期间再次被强制结束，仍能继续还原。
func TestKillDuringRecovery(t *testing.T) {
	t.Parallel()
	steps(t, func(s *stage, first int) bool {
		for second := 1; second < 60; second++ {
			s := newStage(s.T)
			if !s.killed("apply", first) {
				return false
			}
			if !s.unfinished() {
				return true
			}
			again := s.killed("recover", second)
			_, err := s.restore(false)
			s.ok(err)
			if !maps.Equal(s.files(), after) {
				s.is(before)
			}
			if s.unfinished() {
				s.Fatal("仍未完成", first, second)
			}
			if !again {
				return true
			}
		}
		s.Fatal("还原没有结束")
		return true
	})
}

func TestCommitKeepsModes(t *testing.T) {
	s := newStage(t)
	s.ok(os.Chmod(s.root+"/mods/a/main.js", 0o640))
	s.ok(s.apply(changes))
	s.is(after)
	modes := map[string]fs.FileMode{s.root + "/mods/a/main.js": 0o640, s.root + "/mods/b/x.js": 0o644, s.Dir: 0o700, s.Dir + "/state.json": 0o600}
	saved, _ := filepath.Glob(s.Dir + "/txn/*/*")
	for _, p := range saved {
		modes[p] = 0o600
	}
	for path, want := range modes {
		info, err := os.Stat(path)
		s.ok(err)
		if info.Mode().Perm() != want {
			t.Fatal(path, info.Mode())
		}
	}
	if len(saved) != 3 {
		t.Fatal(saved)
	}
}

func TestCancelledCommitIsRolledBack(t *testing.T) {
	s := newStage(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer trap(func(op, path string) error {
		if op == "remove" && strings.HasSuffix(path, "gone.js") {
			cancel()
		}
		return nil
	})()
	err := s.locked(func() error { _, err := s.Commit(ctx, changes, nil, "测试"); return err })
	s.fails(err, "已中断")
	s.is(before)
	if s.unfinished() {
		t.Fatal("仍未完成")
	}
}

// 准备写入期间，目标文件被修改、删除或抢先创建，都保留别人的内容。
func TestEditsJustBeforeWritingAreKept(t *testing.T) {
	for n, edit := range []struct{ path, text string }{{"mods/a/main.js", "local"}, {"mods/a/main.js", ""}, {"mods/a/gone.js", "local"}, {"mods/b/x.js", "local"}} {
		for _, recovering := range []bool{false, true} {
			t.Run(fmt.Sprint(n, recovering), func(t *testing.T) {
				s := newStage(t)
				if recovering {
					s.killed("state", 0)
				}
				done := false
				undo := trap(func(op, path string) error {
					// 执行之前已经核对过一次，此后、真正改动之前被修改。
					if !done && (recovering && strings.HasPrefix(path, s.root) || op == "rename" && strings.HasSuffix(path, "/pending.json")) {
						done = true
						if edit.text == "" {
							return os.Remove(s.root + "/" + edit.path)
						}
						s.put(edit.path, edit.text)
					}
					return nil
				})
				var err error
				if recovering {
					_, err = s.restore(false)
				} else {
					err = s.apply(changes)
				}
				undo()
				s.fails(err, "期间被修改")
				_, err = s.restore(true)
				s.ok(err)
				want := maps.Clone(before)
				if delete(want, edit.path); edit.text != "" {
					want[edit.path] = edit.text
				}
				s.is(want)
			})
		}
	}
}

// 中断留下的临时文件：写好的和空的都清理，被改过的或换成链接的留给用户。
func TestTemporaryFiles(t *testing.T) {
	for name, c := range map[string]struct {
		tamper func(path string) error
		kept   bool
	}{"写好": {func(string) error { return nil }, false}, "空": {func(p string) error { return os.WriteFile(p, nil, 0o600) }, false}, "改过": {func(p string) error { return os.WriteFile(p, []byte("saved by user"), 0o600) }, true},
		"链接": {func(p string) error { return errors.Join(os.Remove(p), os.Symlink("../../keep", p)) }, true}} {
		t.Run(name, func(t *testing.T) {
			s := newStage(t)
			s.killed("replace", 0)
			found, _ := filepath.Glob(s.root + "/mods/a/main.js.*.tmp")
			if len(found) != 1 {
				t.Fatal(found)
			}
			s.ok(c.tamper(found[0]))
			done, err := s.restore(false)
			s.ok(err)
			if _, err := os.Lstat(found[0]); (err == nil) != c.kept || (len(done.Left) == 1) != c.kept {
				t.Fatal(err, done.Left)
			}
			os.Remove(found[0])
			s.is(before)
		})
	}
}

func TestLinkedStateIsRefused(t *testing.T) {
	s := newStage(t)
	outside, backups := s.dir+"/outside", s.Dir+"/txn"
	s.ok(os.Mkdir(outside, 0o755))
	untouched := func() {
		t.Helper()
		if left, _ := os.ReadDir(outside); len(left) > 0 {
			t.Fatal(left)
		}
		s.is(before)
	}
	for _, link := range []string{backups, s.Dir, filepath.Dir(s.Dir)} {
		s.ok(os.MkdirAll(filepath.Dir(link), 0o755))
		s.ok(os.Symlink(outside, link))
		s.fails(s.apply(changes), "状态目录")
		_, err := s.State()
		s.fails(err, "状态目录")
		untouched()
		s.ok(os.RemoveAll(s.dir + "/state"))
	}
	// 备份目录或其中一次操作的目录被换成链接。
	s.killed("state", 0)
	each, _ := filepath.Glob(backups + "/*")
	for _, folder := range append(each, backups) {
		moved := s.dir + "/moved"
		s.ok(os.Rename(folder, moved))
		s.ok(os.Symlink(moved, folder))
		_, err := s.restore(false)
		s.fails(err, "状态目录")
		s.ok(os.Remove(folder))
		s.ok(os.Rename(moved, folder))
	}
	_, err := s.restore(false)
	s.ok(err)
	s.is(before)
	// 被管理的目录本身是链接。
	s.ok(os.Rename(s.root, s.dir+"/moved"))
	s.ok(os.Symlink(outside, s.root))
	s.fails(s.apply([]Change{{Path: "a/b", New: []byte("x"), Mode: 0o644}}), "链接")
	if left, _ := os.ReadDir(outside); len(left) > 0 {
		t.Fatal(left)
	}
}

// 磁盘报错时如实说明是已还原还是已经生效。
func TestDiskFailures(t *testing.T) {
	broken := errors.New("input/output error")
	for name, c := range map[string]struct {
		when func(op, path string, seen bool) bool
		want string
		kept map[string]string
	}{
		"替换文件":   {func(op, p string, _ bool) bool { return op == "rename" && strings.HasSuffix(p, "main.js") }, "已还原", before},
		"同步记录":   {func(op, p string, _ bool) bool { return op == "sync" && strings.Contains(p, ".state.json.") }, "已还原", before},
		"记录之后同步": {func(op, p string, seen bool) bool { return op == "sync" && seen }, "已经生效", after},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStage(t)
			failed, seen := false, false
			undo := trap(func(op, path string) error {
				if !failed && c.when(op, path, seen) {
					failed = true
					return broken
				}
				seen = seen || op == "rename" && strings.HasSuffix(path, "/state.json")
				return nil
			})
			err := s.apply(changes)
			undo()
			s.fails(err, c.want+".*"+broken.Error())
			s.is(c.kept)
			if s.unfinished() {
				t.Fatal("仍未完成")
			}
		})
	}
}

func TestDamagedBackupStopsRecovery(t *testing.T) {
	s := newStage(t)
	s.killed("state", 0)
	backup, _ := filepath.Glob(s.Dir + "/txn/*/2.old")
	s.ok(os.WriteFile(backup[0], []byte("other"), 0o600))
	_, err := s.restore(false)
	s.fails(err, "已损坏")
	s.is(after)
	s.ok(os.WriteFile(backup[0], []byte("old"), 0o600))
	_, err = s.restore(false)
	s.ok(err)
	s.is(before)
}

func TestRecoverKeepsLaterEdits(t *testing.T) {
	s := newStage(t)
	s.killed("replace", 0)
	s.put("mods/b/x.js", "edited")
	_, err := s.restore(false)
	s.fails(err, "keep-current")
	if _, ok := s.files()["mods/a/gone.js"]; ok {
		t.Fatal("还原了一部分")
	}
	done, err := s.restore(true)
	s.ok(err)
	if got, _ := json.Marshal(done.Restored); string(got) != `["mods/a/gone.js"]` {
		t.Fatal(string(got))
	}
	want := maps.Clone(before)
	want["mods/b/x.js"] = "edited"
	s.is(want)
}

func TestStaleTargetsAndUnsafePaths(t *testing.T) {
	s := newStage(t)
	s.put("mods/a/main.js", "edited")
	s.fails(s.apply(changes), "检查后被修改")
	s.put("mods/a/main.js", "old")
	s.is(before)
	for _, bad := range []string{"../x", "/x", "a/../x", "a//b", "", ".", "a\\b", "./a", "a\x00b"} {
		_, err := s.Read(bad)
		s.fails(err, "不安全")
	}
	s.ok(os.Symlink(s.dir, s.root+"/linked"))
	s.ok(os.Symlink("keep", s.root+"/file"))
	for _, path := range []string{"linked/x", "file", "mods"} {
		_, err := s.Read(path)
		s.fails(err, "软链接或类型不符")
	}
	if data, err := s.Read("keep/x"); err == nil && data != nil {
		t.Fatal(string(data))
	}
}

func TestOnlyOneWriter(t *testing.T) {
	s := newStage(t)
	release, err := s.Lock()
	s.ok(err)
	_, err = s.Lock()
	s.fails(err, "另一个")
	release()
	s.ok(s.apply(changes))
	s.ok(os.WriteFile(s.Dir+"/state.json", []byte(`{"schema": 2}`), 0o600))
	_, err = s.State()
	s.fails(err, "其他版本")
	s.ok(os.WriteFile(s.Dir+"/state.json", []byte("{"), 0o600))
	_, err = s.State()
	s.fails(err, "已损坏")
}

func TestPhysical(t *testing.T) {
	s := newStage(t)
	s.ok(os.Symlink(s.root+"/mods", s.dir+"/link"))
	t.Setenv("HOME", s.dir)
	for path, want := range map[string]string{"~/link/a": s.root + "/mods/a", s.dir + "/link/../keep": s.root + "/keep", s.dir + "/link/none/deeper": s.root + "/mods/none/deeper", "~": s.dir} {
		if got := Physical(path); got != want {
			t.Fatal(path, got, want)
		}
	}
	if _, err := os.Stat(s.dir + "/ROOT"); err == nil { // 不区分大小写的文件系统
		if got := Physical(s.dir + "/ROOT/MODS/none"); got != s.root+"/mods/none" {
			t.Fatal(got)
		}
	}
}

// 环境变量等给出的路径先按系统的规则消去 ..，再用于拼接和显示。
func TestExpandFollowsLinksBeforeDotDot(t *testing.T) {
	s := newStage(t)
	s.ok(os.Symlink(s.root+"/mods", s.dir+"/link"))
	s.ok(os.Symlink(s.dir+"/nowhere/deep", s.dir+"/dead"))
	t.Setenv("HOME", s.dir)
	t.Chdir(s.dir)
	for path, want := range map[string]string{
		"~/link/../keep":                   s.root + "/keep",
		s.dir + "/link/..":                 s.root,
		s.dir + "/link/../mods/../../link": s.dir + "/link",        // 之后的链接保留
		s.dir + "/link/none/../a":          s.dir + "/link/none/a", // 系统打不开的，结果同样打不开
		s.dir + "/dead/../a":               s.dir + "/dead/a",
		s.dir + "/link//a/":                s.dir + "/link//a/",
		"link/../keep":                     "link/../keep",
		"/../..":                           "/",
	} {
		if got := Expand(path); got != want {
			t.Error(path, got, want)
		}
	}
	if got := Absolute("link/../keep"); got != s.root+"/keep" {
		t.Error(got)
	}
	s.ok(os.Symlink(s.root+"/keep", s.dir+"/file"))
	for _, path := range []string{"~/dead/..", "~/none/../a", "file/../a", s.dir + "/link/../keep/.."} {
		s.fails(Check(path), "不是可用的目录")
	}
	for _, path := range []string{"~/link/..", "link/../none", "~/dead", "~/file", "../..", "/../a"} {
		s.ok(Check(path))
	}
}

func TestIncompleteJournalIsKept(t *testing.T) {
	s := newStage(t)
	s.killed("state", 0)
	path := s.Dir + "/pending.json"
	whole, err := os.ReadFile(path)
	s.ok(err)
	halfway := s.files()
	var bad []string
	for _, key := range []string{"schema", "txn", "files", "dirs"} {
		var v map[string]any
		s.ok(json.Unmarshal(whole, &v))
		delete(v, key)
		bad = append(bad, string(encode(v)))
	}
	for i := range 3 {
		for _, key := range []string{"path", "old", "new", "mode"} {
			for _, null := range []bool{false, true} {
				var v map[string]any
				s.ok(json.Unmarshal(whole, &v))
				f := v["files"].([]any)[i].(map[string]any)
				if delete(f, key); null {
					f[key] = nil
				}
				bad = append(bad, string(encode(v)))
			}
		}
	}
	for _, text := range append(bad, "{}", "null", `{"schema":1,"txn":"../x","files":[],"dirs":[]}`, `{"schema":1,"txn":"x","files":[{}],"dirs":[]}`) {
		s.ok(os.WriteFile(path, []byte(text), 0o600))
		_, err := s.restore(true)
		s.fails(err, "已损坏")
		s.fails(s.EnsureIdle(), "已损坏")
		if data, err := os.ReadFile(path); err != nil || string(data) != text {
			t.Fatal("损坏的记录被改动", text)
		}
		s.is(halfway)
	}
	s.ok(os.WriteFile(path, whole, 0o600))
	copies, _ := filepath.Glob(s.Dir + "/txn/*/journal.json")
	s.ok(os.Rename(copies[0], s.dir+"/aside"))
	_, err = s.restore(true)
	s.fails(err, "已损坏")
	s.is(halfway)
	s.ok(os.Rename(s.dir+"/aside", copies[0]))
	_, err = s.restore(false)
	s.ok(err)
	s.is(before)
}
