package txn

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// newUndoable 与 newStage 相同，但可以撤销，并已执行过一次 changes。
func newUndoable(t *testing.T) *stage {
	t.Helper()
	s := newStage(t)
	s.Undo = true
	s.ok(s.apply(changes))
	s.is(after)
	return s
}

// revert 撤销最近一次操作。
func (s *Store) revert() error {
	return s.locked(func() error {
		u, err := s.undoPlan()
		if err != nil {
			return err
		}
		return s.undo(context.Background(), u)
	})
}

func (s *stage) value() (v int) {
	s.Helper()
	var data map[string]int
	state, err := s.State()
	s.ok(err)
	if state.Data != nil {
		s.ok(json.Unmarshal(state.Data, &data))
	}
	return data["v"]
}

func TestUndo(t *testing.T) {
	s := newStage(t)
	s.Undo = true
	s.ok(os.Chmod(s.root+"/mods/a/gone.js", 0o600))
	s.ok(s.apply(changes))
	s.ok(s.apply([]Change{{Path: "keep", Old: []byte("mine"), New: []byte("second")}}))
	s.ok(s.revert())
	s.is(after)
	s.ok(s.revert())
	s.is(before)
	if info, err := os.Stat(s.root + "/mods/a/gone.js"); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	if _, err := os.Stat(s.root + "/mods/b"); !os.IsNotExist(err) || s.value() != 0 {
		t.Fatal(err, s.value())
	}
	s.fails(s.revert(), "没有可以撤销")
}

func TestUndoKilledAtEveryStep(t *testing.T) {
	t.Parallel()
	results := make(chan bool, 100)
	steps(t, func(s *stage, step int) bool {
		s.Undo = true
		s.ok(s.apply(changes))
		killed := s.killed("undo", step)
		if s.unfinished() {
			s.fails(s.revert(), "recover")
		}
		_, err := s.restore(false)
		s.ok(err)
		undone := maps.Equal(s.files(), before)
		if results <- undone; undone != (s.value() == 0) || s.unfinished() {
			s.Fatal(undone, s.value())
		}
		if !undone {
			s.is(after)
			s.ok(s.revert()) // 还原后仍可以撤销
			s.is(before)
		}
		return killed
	})
	close(results)
	seen := map[bool]bool{}
	for r := range results {
		seen[r] = true
	}
	if len(seen) != 2 {
		t.Fatal(seen)
	}
}

// 操作之后又被修改、备份缺失或损坏时不撤销，任何文件都不变。
func TestUndoRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		change func(s *stage, folder string)
		want   string
	}{
		"改过":   {func(s *stage, _ string) { s.put("mods/a/main.js", "edited") }, "又被修改.*main.js.*备份"},
		"放回":   {func(s *stage, _ string) { s.put("mods/a/none.js", "mine") }, "又被修改.*none.js"},
		"备份":   {func(s *stage, d string) { s.ok(os.WriteFile(d+"/2.old", []byte("other"), 0o600)) }, "缺失或已损坏"},
		"记录缺失": {func(s *stage, d string) { s.ok(os.Remove(d + "/journal.json")) }, "缺失或已损坏"},
		"记录损坏": {func(s *stage, d string) { s.ok(os.WriteFile(d+"/journal.json", []byte("{}"), 0o600)) }, "已损坏"},
		"记录缺字段": {func(s *stage, d string) { // 缺少的字段不能当作原来没有这个文件，从而删掉它
			data, err := os.ReadFile(d + "/journal.json")
			s.ok(err)
			s.ok(os.WriteFile(d+"/journal.json", regexp.MustCompile(`(?m)^ *"old": "[0-9a-f]+",\n`).ReplaceAll(data, nil), 0o600))
		}, "已损坏"},
		"链接": {func(s *stage, d string) {
			s.ok(os.Rename(d, s.dir+"/moved"))
			s.ok(os.Symlink(s.dir+"/moved", d))
		}, "软链接"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newUndoable(t)
			folders, _ := filepath.Glob(s.Dir + "/txn/*")
			c.change(s, folders[0])
			now := s.files()
			s.fails(s.revert(), c.want)
			s.is(now)
			if s.value() != 1 || s.unfinished() {
				t.Fatal(s.value())
			}
		})
	}
}

// 执行时在锁内重新计算，别的进程不能在显示和执行之间改动。
func TestExecutePlansInsideTheLock(t *testing.T) {
	for _, apply := range []bool{false, true} {
		s := newUndoable(t)
		ran := false
		s.ok(s.locked(func() error { return nil }))
		err := s.Execute(apply, func() (bool, error) {
			release, err := s.Lock()
			if err == nil {
				release()
			}
			if (err != nil) != apply {
				t.Error(apply, err)
			}
			return true, nil
		}, func() error { ran = true; return nil })
		if err != nil || ran != apply {
			t.Fatal(apply, ran, err)
		}
	}
}

// swap 把根目录移走，在原位置放一个内容相同的新目录。
func (s *stage) swap() {
	s.Helper()
	s.ok(os.Rename(s.root, s.dir+"/moved"))
	s.ok(os.CopyFS(s.root, os.DirFS(s.dir+"/moved")))
}

// 原位置换成另一个目录后，即使内容相同，也不按原来的记录撤销。新的操作从头记录，原来的记录另存。
func TestReplacedRootStartsOver(t *testing.T) {
	s := newUndoable(t)
	old, err := os.ReadFile(s.Dir + "/state.json")
	s.ok(err)
	s.swap()
	s.fails(s.revert(), "已不是原来的目录.*state.json")
	s.is(after)
	if now, _ := os.ReadFile(s.Dir + "/state.json"); string(now) != string(old) || s.value() != 0 {
		t.Fatal("改动了原来的记录，或仍在使用它", string(now))
	}
	s.ok(s.apply([]Change{{Path: "keep", Old: []byte("mine"), New: []byte("second")}}))
	s.ok(s.revert())
	s.is(after)
	s.fails(s.revert(), "没有可以撤销")
	kept, _ := filepath.Glob(s.Dir + "/state-*.json")
	if len(kept) != 1 {
		t.Fatal(kept)
	}
	if data, _ := os.ReadFile(kept[0]); string(data) != string(old) {
		t.Fatal("没有保留原来的记录")
	}
	// 移回原来的目录时，仍按它自己的记录核对，不会用到新目录的记录。
	s.ok(os.RemoveAll(s.root))
	s.ok(os.Rename(s.dir+"/moved", s.root))
	s.fails(s.revert(), "已不是原来的目录")
}

// 中断之后换了目录，新目录中的文件都不是这次写入的，不还原也不删除。
func TestReplacedRootIsNotRecovered(t *testing.T) {
	t.Parallel()
	steps(t, func(s *stage, step int) bool {
		s.Undo = true
		killed := s.killed("undoable", step)
		s.swap()
		now := s.files()
		state, err := s.State()
		s.ok(err)
		if s.unfinished() && state.Txn == "" {
			_, err := s.restore(false)
			s.fails(err, "又被修改.*keep-current")
			s.is(now)
		}
		_, err = s.restore(true)
		s.ok(err)
		s.is(now) // 复制过来的临时文件也不删
		if s.unfinished() {
			s.Fatal("仍未完成")
		}
		return killed
	})
}

// 计划之后、写入途中或提交之前换了目录，都停下，新目录中的文件一个也不动。
func TestRootReplacedWhileWorking(t *testing.T) {
	for _, when := range []string{"计划之后", "mods/a/main.js", "mods/b/x.js", "state.json"} {
		for _, undo := range []bool{true, false} {
			t.Run(fmt.Sprint(when, undo), func(t *testing.T) {
				s := newUndoable(t)
				work := func(plan func()) error {
					if undo {
						u, err := s.undoPlan()
						s.ok(err)
						plan()
						return s.undo(context.Background(), u)
					}
					plan()
					_, err := s.Commit(context.Background(), []Change{{Path: "mods/a/main.js", Old: []byte("new"), New: []byte("3")}, {Path: "mods/b/x.js", Old: []byte("x"), New: []byte("3")}}, nil, "测试")
					return err
				}
				var now map[string]string
				swap := func() {
					if now == nil {
						s.swap()
						now = s.files()
					}
				}
				old := beforeWrite
				defer func() { beforeWrite = old }()
				beforeWrite = func(_ context.Context, path string) {
					if strings.HasSuffix(path, when) {
						swap()
					}
				}
				// 最后一个文件写好之后，提交状态之前。
				defer trap(func(op, path string) error {
					if when == "state.json" && op == "sync" && path == s.root+"/mods/b" {
						swap()
					}
					return nil
				})()
				err := s.locked(func() error {
					return work(func() {
						if when == "计划之后" {
							swap()
						}
					})
				})
				if now == nil {
					t.Fatal("没有换目录")
				}
				s.fails(err, "换成了另一个目录")
				s.is(now)
				if when == "计划之后" {
					return
				}
				_, err = s.restore(true)
				s.ok(err)
				s.is(now)
			})
		}
	}
}

// dirs 列出全部目录。
func (s *stage) dirs() (out []string) {
	s.Helper()
	s.ok(filepath.WalkDir(s.root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			out = append(out, path)
		}
		return err
	}))
	return out
}

// 还原、收尾和清理空目录的每一次改动之前都可能换目录。无论哪一次，新目录都保持原样。
func TestRootReplacedBeforeAnyChange(t *testing.T) {
	for _, action := range []string{"apply", "undo", "recover", "recover 已提交"} {
		t.Run(action, func(t *testing.T) {
			swapped, total := 0, 0
			for step := 1; step < 60; step++ {
				s := newStage(t)
				s.Undo = true
				switch action {
				case "undo":
					s.ok(s.apply(changes))
				case "recover":
					if !s.killed("undoable", 25) || !s.unfinished() { // 文件都已写完，状态还没有提交
						t.Fatal("没有停在中途")
					}
				case "recover 已提交":
					s.killed("state done", 0)
					if !s.unfinished() {
						t.Fatal("没有停在收尾之前")
					}
				}
				var files map[string]string
				var dirs []string
				n := 0
				restore := trap(func(op, path string) error {
					// 只在两次改动之间更换，不模拟检查与系统调用之间的瞬间。
					if n++; n == step && op == "sync" {
						s.swap()
						s.ok(os.MkdirAll(s.root+"/mods/b", 0o755))
						files, dirs = s.files(), s.dirs()
					}
					return nil
				})
				switch action {
				case "apply":
					s.apply(changes)
				case "undo":
					s.revert()
				default:
					s.restore(false)
				}
				restore()
				if total = n; n < step {
					break
				}
				if files == nil {
					continue
				}
				swapped++
				for path, text := range s.files() {
					if files[path] != text {
						t.Fatal(action, step, path, text)
					}
				}
				if got := s.files(); len(got) != len(files) || !slices.Equal(s.dirs(), dirs) {
					t.Fatal(action, step, got, files, s.dirs(), dirs)
				}
			}
			if swapped == 0 || action != "recover 已提交" && swapped < 3 || total >= 59 {
				t.Fatal(swapped, total)
			}
		})
	}
}

// 写临时文件出错时只删除自己刚创建的那个。目录没有换过时不留下它，换过时新目录中的同名文件不动，无论内容是否相同。
func TestFailedSyncRemovesOnlyItsOwnFile(t *testing.T) {
	for _, swap := range []string{"", "复制", "改写"} {
		t.Run(swap, func(t *testing.T) {
			s := newStage(t)
			s.Undo = true
			var now map[string]string
			restore := trap(func(op, path string) error {
				if op != "sync" || !strings.HasPrefix(path, s.root) || !strings.HasSuffix(path, ".tmp") || now != nil {
					return nil
				}
				if swap != "" {
					s.swap()
				}
				if swap == "改写" {
					s.ok(os.WriteFile(path, []byte("mine"), 0o600))
				}
				now = s.files()
				return syscall.EIO
			})
			err := s.apply(changes)
			restore()
			if err == nil || len(now) != len(before)+1 {
				t.Fatal(err, now)
			}
			if swap == "" {
				now = before
			}
			s.is(now)
		})
	}
}

// 第一次写入时根目录还不存在。失败时不留下空目录，成功后可以撤销。
func TestUndoInNewRoot(t *testing.T) {
	s := newStage(t)
	s.Undo = true
	s.Root = s.dir + "/fresh/dir"
	fresh := []Change{{Path: "a/x", New: []byte("x"), Mode: 0o644}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.fails(s.locked(func() error { _, err := s.Commit(ctx, fresh, nil, "测试"); return err }), "已中断")
	if _, err := os.Stat(s.Root); !os.IsNotExist(err) {
		t.Fatal("留下了空目录", err)
	}
	// 建好之后被换成别的空目录，不能当作自己建的删掉。
	old := beforeWrite
	beforeWrite = func(context.Context, string) {
		beforeWrite = old
		s.ok(os.Rename(s.Root, s.dir+"/elsewhere"))
		s.ok(os.Mkdir(s.Root, 0o755))
	}
	s.fails(s.apply(fresh), "换成了另一个目录")
	if _, err := os.Stat(s.Root); err != nil {
		t.Fatal(err)
	}
	_, err := s.restore(true)
	s.ok(err)
	s.ok(s.apply(fresh))
	s.ok(s.revert())
	if left, err := os.ReadDir(s.Root); err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
}

func TestIncompleteStateIsRefused(t *testing.T) {
	for _, field := range []string{"txn", "data", "root_id"} {
		s := newUndoable(t)
		data, err := os.ReadFile(s.Dir + "/state.json")
		s.ok(err)
		var all map[string]any
		s.ok(json.Unmarshal(data, &all))
		delete(all, field)
		data, _ = json.Marshal(all)
		s.ok(os.WriteFile(s.Dir+"/state.json", data, 0o600))
		s.fails(s.revert(), "已损坏")
		s.is(after)
	}
}

func TestTidy(t *testing.T) {
	s := newUndoable(t)
	release, err := s.Lock()
	s.ok(err)
	defer release()
	s.put("mods/c/.x", "")
	s.put("mods/c/a", "")
	for rel, want := range map[string]string{"mods/c": ".x a", "mods/none": ""} {
		if got, err := s.Tidy(rel); err != nil || strings.Join(got, " ") != want {
			t.Fatal(rel, got, err)
		}
	}
	s.ok(os.Mkdir(s.root+"/mods/empty", 0o755))
	_, err = s.Tidy("mods/empty")
	s.ok(err)
	if _, err := os.Stat(s.root + "/mods/empty"); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	// 上级目录被换成链接时，不会清理到别处。
	s.ok(os.MkdirAll(s.dir+"/outside/c", 0o755))
	s.ok(os.Rename(s.root+"/mods", s.root+"/moved"))
	s.ok(os.Symlink(s.dir+"/outside", s.root+"/mods"))
	_, err = s.Tidy("mods/c")
	s.fails(err, "软链接")
	_, err = os.Stat(s.dir + "/outside/c")
	s.ok(err)
}

func TestAliasesShareStateAndLock(t *testing.T) {
	s := newStage(t)
	t.Setenv("XDG_STATE_HOME", s.dir+"/state")
	open := func(path string) *Store {
		t.Helper()
		o, err := Open("test", path)
		s.ok(err)
		return o
	}
	for path, want := range map[string]bool{s.dir + "/root2": false, s.root + "/missing/deeper": true, s.dir: true, s.root: true, "/": true} {
		if Overlaps(s.root, path) != want || Overlaps(path, s.root) != want {
			t.Error(path, want)
		}
	}
	_, err := Open("test", s.dir+"/state")
	s.fails(err, "重叠")
	_, err = Open("test", s.dir+"/none/..")
	s.fails(err, "不是可用的目录")
	s.ok(os.Symlink(s.root, s.dir+"/link"))
	if open(s.dir+"/link").Dir != open(s.root).Dir || open(s.root).Dir == open(s.root+"/mods").Dir {
		t.Error("记录没有按目录分开")
	}
	// 取得锁之前目录被换成链接。
	moved := open(s.dir + "/new")
	s.ok(os.Symlink(s.root, s.dir+"/new"))
	_, err = moved.Lock()
	s.fails(err, "另一种写法")
	if _, err := os.Stat(s.dir + "/ROOT"); err != nil {
		t.Skip("文件系统区分大小写")
	}
	if open(s.dir+"/ROOT").Dir != open(s.root).Dir || open(s.dir+"/ROOT/MODS/none").Root != s.root+"/mods/none" || !Overlaps(s.dir+"/ROOT", s.root) {
		t.Error("大小写不同的写法没有归为同一目录")
	}
	first, second := open(s.dir+"/Case"), open(s.dir+"/case")
	s.ok(first.apply([]Change{{Path: "x", New: []byte("1"), Mode: 0o644}}))
	s.fails(second.apply([]Change{{Path: "y", New: []byte("2"), Mode: 0o644}}), "另一种写法")
}

// TestSignalled 只在子进程中运行：写入途中给自己发送信号。
func TestSignalled(t *testing.T) {
	args := strings.Split(os.Getenv("TXN_SIGNAL"), "|")
	if len(args) != 2 {
		t.Skip("由其他用例运行")
	}
	s := &Store{Tool: "test", Root: args[0], Dir: args[1]}
	code := Main("test", func(ctx context.Context, _ []string) (int, error) {
		trap(func(op, path string) error {
			if op == "rename" && strings.HasSuffix(path, "x.js") {
				syscall.Kill(os.Getpid(), syscall.SIGTERM)
				<-ctx.Done()
			}
			return nil
		})
		_, err := s.Commit(ctx, changes, nil, "测试")
		return 0, err
	})
	os.Exit(code)
}

// 收到终止信号时先还原，再按信号退出。
func TestSignalRestoresBeforeExit(t *testing.T) {
	s := newStage(t)
	release, err := s.Lock()
	s.ok(err)
	defer release()
	self, err := os.Executable()
	s.ok(err)
	c := exec.Command(self, "-test.run=^TestSignalled$")
	c.Env = append(os.Environ(), "TXN_SIGNAL="+s.root+"|"+s.Dir, "GORACE=atexit_sleep_ms=0")
	out, _ := c.CombinedOutput()
	if c.ProcessState.ExitCode() != 143 || strings.Contains(string(out), "test：") {
		t.Fatal(c.ProcessState, string(out))
	}
	s.is(before)
	if s.unfinished() {
		t.Fatal("仍未完成")
	}
}
