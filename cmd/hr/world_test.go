package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/testkit"
)

var build = program("hr", "")

// buildPausing 编译的程序可以停在写入的指定一步，见 internal/txn/pause.go。
var buildPausing = program("hr-pausing", "outrider_pause")

func program(name, tags string) func() (string, error) {
	return sync.OnceValues(func() (string, error) { return compile(name, tags) })
}

func compile(name, tags string) (string, error) {
	file := testkit.Dir + "/build/" + name
	c := exec.Command("go", "build", "-race="+strconv.FormatBool(raceOn), "-tags="+tags, "-o", file, ".")
	c.Env = append(os.Environ(), testkit.Env())
	if !raceOn {
		c.Env = append(c.Env, "CGO_ENABLED=0")
	}
	if out, err := c.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w %s", err, out)
	}
	return file, nil
}

const (
	session = "11111111-1111-4111-8111-111111111111"
	another = "22222222-2222-4222-8222-222222222222"
)

type world struct {
	fake
	t                *testing.T
	root, home, repo string
	bin              string // PATH 中的第一个目录，hr 也在其中
	env              []string
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// newWorld 建立隔离的 HOME 和 PATH，其中只有 hr 与替身。
func newWorld(t *testing.T) *world {
	t.Helper()
	t.Parallel()
	program, err := build()
	check(t, err)
	root, mark := testkit.NewRoot(t)
	w := &world{fake: fake{root + "/fake"}, t: t, root: root, home: root + "/home", repo: root + "/home/repo", bin: root + "/bin"}
	for _, d := range []string{w.dir, w.repo, w.bin, root + "/tmp"} {
		check(t, os.MkdirAll(d, 0o700))
	}
	check(t, os.Symlink(program, w.bin+"/hr"))
	w.link("hc", "herdr-app")
	git, err := exec.LookPath("git")
	check(t, err)
	w.env = []string{"HOME=" + w.home, "PATH=" + w.bin + ":" + filepath.Dir(git) + ":/usr/bin:/bin", "FAKE=" + w.dir, "TMPDIR=" + root + "/tmp",
		"LC_ALL=en_US.UTF-8", "GORACE=atexit_sleep_ms=0", mark}
	t.Cleanup(func() {
		if bad := w.text("unexpected"); bad != "" {
			t.Error("调用了预期之外的命令", bad)
		}
	})
	return w
}

func (w *world) link(names ...string) {
	w.t.Helper()
	self, err := os.Executable()
	check(w.t, err)
	for _, n := range names {
		check(w.t, os.Symlink(self, w.bin+"/"+n))
	}
}

// git 在目录中建立仓库。
func (w *world) git(dir string) string {
	w.t.Helper()
	check(w.t, os.MkdirAll(dir, 0o755))
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		w.t.Fatal(err, string(out))
	}
	return dir
}

// put 写入文件，缺少的目录一并建立。
func put(t *testing.T, path, text string) string {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(path), 0o755))
	check(t, os.WriteFile(path, []byte(text), 0o644))
	return path
}

func (w *world) put(path, text string) string { w.t.Helper(); return put(w.t, path, text) }

// script 在 PATH 中放一个 shell 脚本。
func (w *world) script(name, body string) string {
	w.t.Helper()
	path := w.put(w.bin+"/"+name, "#!/bin/sh\n"+body+"\n")
	check(w.t, os.Chmod(path, 0o755))
	return path
}

func slurp(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	check(t, err)
	return string(data)
}

func (w *world) slurp(path string) string { w.t.Helper(); return slurp(w.t, path) }

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func mode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	check(t, err)
	return info.Mode().Perm()
}

// result 是一次运行的结果。val 是标准输出中的 JSON 对象，rows 是数组。
type result struct {
	code     int
	out, err string
	val      obj
	rows     []any
}

func (r result) text() string { return r.out + r.err }

func (r result) get(key string) string { s, _ := r.val[key].(string); return s }

// pick 取出各字段拼成一行，方便一次比较。
func (r result) pick(keys ...string) string { return pick(r.val, keys...) }

func pick(v obj, keys ...string) string {
	var out []string
	for _, k := range keys {
		out = append(out, fmt.Sprint(v[k]))
	}
	return strings.Join(out, " ")
}

func parse(r result) result {
	json.Unmarshal([]byte(r.out), &r.val)
	json.Unmarshal([]byte(r.out), &r.rows)
	return r
}

func same(t *testing.T, got, want any) {
	t.Helper()
	a, b := string(encode(got)), string(encode(want))
	if a == b {
		return
	}
	n := 0
	for n < min(len(a), len(b)) && a[n] == b[n] {
		n++
	}
	near := func(s string) string { return strings.ToValidUTF8(s[max(0, n-200):min(len(s), n+300)], "") } // 内容可能很长，只列出不同之处
	t.Fatalf("得到 %s\n应为 %s", near(a), near(b))
}

func contains(t *testing.T, text, want string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Fatalf("没有 %q：\n%s", want, text)
	}
}

func lacks(t *testing.T, text, bad string) {
	t.Helper()
	if strings.Contains(text, bad) {
		t.Fatalf("不应有 %q：\n%s", bad, text)
	}
}

// command 准备一次运行。env 中后出现的优先。
func (w *world) command(dir, in string, env []string, argv ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	c := exec.Command(argv[0], argv[1:]...)
	var out, errs bytes.Buffer
	c.Dir, c.Env = dir, append(slices.Clip(w.env), env...)
	c.Stdin, c.Stdout, c.Stderr, c.WaitDelay = strings.NewReader(in), &out, &errs, 20*time.Second
	return c, &out, &errs
}

func (w *world) run(dir, in string, env []string, argv ...string) result {
	w.t.Helper()
	c, out, errs := w.command(dir, in, env, argv...)
	check(w.t, c.Start())
	timer := time.AfterFunc(60*time.Second, func() { c.Process.Signal(syscall.SIGQUIT) })
	defer timer.Stop()
	c.Wait()
	r := parse(result{code: c.ProcessState.ExitCode(), out: out.String(), err: errs.String()})
	lacks(w.t, r.err, "goroutine ")
	return r
}

// hr 在虚构的 HOME 中运行，不在任何终端里。
func (w *world) hr(args ...string) result {
	w.t.Helper()
	return w.run(w.home, "", nil, append([]string{w.bin + "/hr"}, args...)...)
}

// expect 运行并核对退出码。
func (w *world) expect(code int, args ...string) result {
	w.t.Helper()
	r := w.hr(args...)
	if r.code != code {
		w.t.Fatalf("%q 退出码 %d，应为 %d：%s", args, r.code, code, r.text())
	}
	return r
}

func (w *world) until(what string, ready func() bool) {
	w.t.Helper()
	for end := time.Now().Add(30 * time.Second); !ready(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatal("没有等到", what)
		}
	}
}

// tree 列出 HOME 中的全部文件、链接和目录，不含 hr 自己的状态和数据。
func (w *world) tree() map[string]string {
	w.t.Helper()
	out := map[string]string{}
	check(w.t, filepath.WalkDir(w.home, func(path string, d fs.DirEntry, err error) error {
		rel, _ := filepath.Rel(w.home, path)
		switch {
		case err != nil:
			return err
		case rel == ".local":
			return filepath.SkipDir
		case d.IsDir():
			out[rel] = "目录"
		case d.Type()&fs.ModeSymlink != 0:
			out[rel], err = os.Readlink(path)
			out[rel] = "-> " + out[rel]
		default:
			out[rel] = mode(w.t, path).String() + " " + w.slurp(path)
		}
		return err
	}))
	return out
}

// 终端中的调用者

// caller 在某个终端、某段对话中运行 hr。
type caller struct {
	*world
	terminal, session string
	dir               string
}

func (c caller) as(session string) caller { c.session = session; return c }

func (c caller) vars() []string {
	return []string{"HC_TERMINAL_ID=" + c.terminal, "CODEX_THREAD_ID=" + c.session, "CLAUDE_CODE_SESSION_ID=" + c.session}
}

func (c caller) hr(args ...string) result {
	c.t.Helper()
	return c.run(c.dir, "", c.vars(), append([]string{c.bin + "/hr"}, args...)...)
}

func (c caller) expect(code int, args ...string) result {
	c.t.Helper()
	r := c.hr(args...)
	if r.code != code {
		c.t.Fatalf("%q 退出码 %d，应为 %d：%s", args, r.code, code, r.text())
	}
	return r
}

func (c caller) ok(args ...string) result { c.t.Helper(); return c.expect(0, args...) }

// refused 要求失败并说明原因。
func (c caller) refused(why string, args ...string) result {
	c.t.Helper()
	r := c.hr(args...)
	if r.code != 1 && r.code != 2 {
		c.t.Fatalf("%q 退出码 %d：%s", args, r.code, r.text())
	}
	contains(c.t, r.text(), why)
	return r
}

// live 是一个正在运行的替身客户端，命令由它启动，因此进程关系与真实会话一致。
type live struct {
	*world
	name string
	pid  int
}

func (w *world) start(name string) *live {
	w.t.Helper()
	if !exists(w.bin + "/" + name) {
		w.link(name)
	}
	os.Remove(w.dir + "/" + name + ".s")
	c, _, _ := w.command(w.home, "", nil, w.bin+"/"+name)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	check(w.t, c.Start())
	w.t.Cleanup(func() { syscall.Kill(-c.Process.Pid, syscall.SIGKILL); c.Wait() }) // 连同它启动的命令
	w.until(name+" 启动", func() bool { return exists(w.dir + "/" + name + ".s") })
	return &live{w, name, c.Process.Pid}
}

// send 让客户端执行命令，不等结果。空命令让它退出。
func (w *world) send(name string, o order) net.Conn {
	w.t.Helper()
	conn, err := net.Dial("unix", w.dir+"/"+name+".s")
	check(w.t, err)
	w.t.Cleanup(func() { conn.Close() })
	conn.Write(encode(o))
	return conn
}

func (w *world) ask(name string, o order) (a answer) {
	w.t.Helper()
	check(w.t, json.NewDecoder(w.send(name, o)).Decode(&a))
	return a
}

func (l *live) do(in string, env []string, args ...string) result {
	l.t.Helper()
	a := l.ask(l.name, order{Args: append([]string{l.bin + "/hr"}, args...), Env: append(slices.Clip(l.env), env...), Dir: l.home, In: in})
	return parse(result{code: a.Code, out: a.Out, err: a.Err})
}
