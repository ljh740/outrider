package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/testkit"
)

// 替身也带竞态检测，免去每次退出的一秒停顿。
var quiet = []string{"GORACE=atexit_sleep_ms=0"}

var buildOnce = sync.OnceValues(func() (string, error) {
	dir := testkit.Dir + "/build"
	// 用 handoff 核对 hv 留下的连接记录。
	c := exec.Command("go", "build", "-race="+strconv.FormatBool(raceOn), "-o", dir+"/", ".", "../handoff")
	c.Env = append(os.Environ(), testkit.Env())
	if !raceOn {
		c.Env = append(c.Env, "CGO_ENABLED=0")
	}
	if out, err := c.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w %s", err, out)
	}
	return dir, nil
})

type world struct {
	*fake
	t    *testing.T
	home string
	bin  string // 被测程序
	env  []string
	ttys int // 仍在运行 hv 的伪终端
}

// newWorld 建立隔离环境：本机、一台已登记的 lab，以及同名的 SSH 主机。
func newWorld(t *testing.T) *world {
	t.Helper()
	t.Parallel()
	dir, err := buildOnce()
	ok(t, err)
	root, mark := testkit.NewRoot(t)
	w := &world{t: t, home: root + "/home", fake: &fake{dir: root + "/fake"}}
	for _, d := range []string{w.home + "/.config/outrider", w.home + "/.ssh", w.dir, root + "/bin"} {
		ok(t, os.MkdirAll(d, 0o700))
	}
	w.link(root+"/bin", "hc", "herdr-app", "ssh")
	w.bin = dir + "/hv"
	w.env = append([]string{"HOME=" + w.home, "PATH=" + root + "/bin:/usr/bin:/bin", "HC_TERMINAL_ID=t9", "LC_ALL=en_US.UTF-8",
		"FAKE=" + w.dir, "FAKE_SIDE=local", mark}, quiet...)
	w.write(w.home+"/.ssh/config", "Host lab\nHost never-contact\nHost *\n")
	here := &device{Core: localCore, Terms: map[string]facts{"t9": terminal("t9", "sp9", "tb9", "zsh")},
		Spaces: []*space{{ID: "sp9", Name: "本机", Active: true, Tabs: []*tab{{ID: "tb9", Name: "1", Active: true, Terminals: []pane{{Terminal: "t9", Pane: "p9"}}}}}}}
	ok(t, os.WriteFile(w.dir+"/state.json", encode(state{Devices: map[string]*device{"local": here}}), 0o600))
	w.device("lab", sample())
	return w
}

// core 让本机 Core 看起来正在运行。
func (w *world) core() {
	w.t.Helper()
	dir := w.home + "/.local/state/herdr-core/default"
	if _, err := os.Stat(dir); err == nil {
		return
	}
	ok(w.t, os.MkdirAll(dir, 0o700))
	l, err := net.Listen("unix", dir+"/s")
	ok(w.t, err)
	w.t.Cleanup(func() { l.Close() })
	w.write(dir+"/core.lock", dir+"/s")
	w.write(dir+"/core.json", `{"id":"`+localCore+`"}`)
}

// register 把 lab 登记为 HC 目标。kind 为 core 或 app。
func (w *world) register(kind string) {
	w.t.Helper()
	w.core()
	w.config(`{"schema":1,"routes":{"lab":{"kind":"` + kind + `","core_id":"` + farCore + `","ssh_host":"lab"}}}`)
	w.t.Cleanup(w.release)
}

func (w *world) config(body string) { w.t.Helper(); w.write(w.home+"/.config/outrider/hv.json", body) }

// release 结束后台持有者，避免它在临时目录删除后继续运行。
func (w *world) release() {
	w.unflag("pause-ls", "held-ls", "pause-get", "held-get", "held-exec", "rm-fail")
	for _, file := range w.holds() {
		os.Remove(file)
	}
	w.until("持有者退出", func() bool { return w.holders() == 0 })
}

func (w *world) device(name string, d *device) string {
	w.t.Helper()
	far := w.dir + "/hosts/" + name
	ok(w.t, os.MkdirAll(far+"/.local/bin", 0o700))
	w.link(far+"/.local/bin", "hc", "herdr-app")
	w.edit(func(s *state) { s.Devices[name] = d })
	return w.probeable(name, true)
}

// probeable 让设备的 Core 状态文件就绪。running 为假时只留下异常退出后残留的 socket。
func (w *world) probeable(name string, running bool) string {
	w.t.Helper()
	far := w.dir + "/hosts/" + name
	dir := far + "/.local/state/herdr-core/default"
	ok(w.t, os.MkdirAll(dir, 0o700))
	os.Remove(dir + "/s")
	l, err := net.Listen("unix", dir+"/s")
	ok(w.t, err)
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	w.t.Cleanup(func() { l.Close() })
	if !running {
		l.Close()
	}
	w.write(dir+"/core.lock", dir+"/s")
	return far
}

func (w *world) link(dir string, names ...string) {
	w.t.Helper()
	self, err := os.Executable()
	ok(w.t, err)
	for _, n := range names {
		ok(w.t, os.Symlink(self, dir+"/"+n))
	}
}

func (w *world) write(file, body string) {
	w.t.Helper()
	ok(w.t, os.WriteFile(file, []byte(body), 0o600))
}

func (w *world) flag(name string) { w.t.Helper(); w.write(w.dir+"/"+name, "") }

func (w *world) unflag(names ...string) {
	for _, n := range names {
		os.Remove(w.dir + "/" + n)
	}
}

// pause 让接下来第 n 次同名的 hc 调用停住。
func (w *world) pause(name string, n int) {
	w.t.Helper()
	w.write(w.dir+"/pause-"+name, strconv.Itoa(n))
}

func (w *world) held(name string) {
	w.t.Helper()
	w.until(name+" 停住", func() bool { return w.has("held-" + name) })
}

func (w *world) resume(name string) { w.unflag("held-" + name) }

func (w *world) fault(f appFault) { w.t.Helper(); w.write(w.dir+"/app-fault", string(encode(f))) }

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// expect 在条件不成立时给出现场。
func (w *world) expect(good bool, detail ...any) {
	w.t.Helper()
	if !good {
		w.t.Fatal(append(detail, "\n事件", w.calls(""))...)
	}
}

func (w *world) until(what string, check func() bool) {
	w.t.Helper()
	for end := time.Now().Add(20 * time.Second); !check(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatal("未等到", what, "\n事件", w.calls(""), "\n仍在运行", w.links())
		}
	}
}

// calls 按时间列出替身收到的调用，prefix 为空时全部列出。
func (w *world) calls(prefix string) (found []string) {
	for _, e := range w.events() {
		args := e.Args
		if e.Prog == "ssh" && prefix == "" { // 远端命令很长，现场中不列出
			args = []string{args[0], args[len(args)-2]}
		}
		if line := e.Prog + " " + strings.Join(args, " "); strings.HasPrefix(line, prefix) {
			found = append(found, line)
		}
	}
	return
}

func (w *world) events() (all []event) {
	data, _ := os.ReadFile(w.dir + "/events")
	for line := range bytes.Lines(data) {
		var e event
		if json.Unmarshal(line, &e) == nil {
			all = append(all, e)
		}
	}
	return
}

// trail 只保留登录、退出登录和远端执行，用于核对次数与先后。
func (w *world) trail() string {
	var all []string
	for _, line := range w.calls("") {
		switch {
		case strings.HasPrefix(line, "hc machine add "):
			all = append(all, "LOGIN")
		case strings.HasPrefix(line, "hc machine rm "):
			all = append(all, "LOGOUT")
		case strings.HasPrefix(line, "EXEC "):
			all = append(all, "EXEC")
		}
	}
	return strings.Join(all, " ")
}

func (w *world) holds() (files []string) {
	all, _ := filepath.Glob(w.home + "/.local/state/hv/holds/*")
	return slices.DeleteFunc(all, func(f string) bool { return filepath.Ext(f) != "" })
}

// hold 读取当前的持有记录，没有时为空。
func (w *world) hold() (row map[string]any) {
	if all := w.holds(); len(all) == 1 {
		data, _ := os.ReadFile(all[0])
		json.Unmarshal(data, &row)
	}
	return
}

// holders 是仍持有后台锁的数量。
func (w *world) holders() (n int) {
	locks, _ := filepath.Glob(w.home + "/.local/state/hv/holds/*.lock")
	for _, file := range locks {
		if f, err := os.Open(file); err == nil {
			if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
				n++
			}
			f.Close()
		}
	}
	return
}

type result struct {
	code     int
	out, err string
}

func (w *world) command(env []string, args ...string) *exec.Cmd {
	c := exec.CommandContext(w.t.Context(), w.bin, args...)
	c.Env, c.Dir = append(w.env[:len(w.env):len(w.env)], env...), w.home
	return c
}

// hv 不经终端运行一次。后台进程若继承了管道，会因 WaitDelay 报错。
func (w *world) hv(args ...string) result { w.t.Helper(); return w.feed("", nil, args...) }

func (w *world) feed(in string, env []string, args ...string) result {
	w.t.Helper()
	c := w.command(env, args...)
	var out, errs bytes.Buffer
	c.Stdin, c.Stdout, c.Stderr, c.WaitDelay = strings.NewReader(in), &out, &errs, 20*time.Second
	timer := time.AfterFunc(60*time.Second, func() { c.Process.Signal(syscall.SIGQUIT) })
	defer timer.Stop()
	if err := c.Run(); err != nil && c.ProcessState == nil || err == exec.ErrWaitDelay {
		w.t.Error(args, err, errs.String())
	}
	return result{c.ProcessState.ExitCode(), out.String(), errs.String()}
}

// good 要求命令成功，且没有任何错误输出。
func (w *world) good(args ...string) string {
	w.t.Helper()
	r := w.hv(args...)
	if r.code != 0 || r.err != "" {
		w.t.Error(args, r, "\n事件", w.calls(""))
	}
	return r.out
}

// bad 要求命令以 code 退出，并说明原因。
func (w *world) bad(code int, reason string, args ...string) {
	w.t.Helper()
	if r := w.hv(args...); r.code != code || !regexp.MustCompile(reason).MatchString(r.err) {
		w.t.Error(args, r, "\n应为", code, reason)
	}
}

// async 在后台运行，返回取结果的函数。
func async(run func() string) func() string {
	c := make(chan string, 1)
	go func() { c <- run() }()
	return func() string { return <-c }
}

// tty 是运行在真实伪终端中的 hv。
type tty struct {
	*world
	*testkit.TTY
}

func (w *world) tty(cols, rows int) *tty {
	w.t.Helper()
	return &tty{w, testkit.NewTTY(w.t, cols, rows)}
}

// start 启动 hv。term 为 dumb 时使用编号菜单，否则为全屏菜单。
func (p *tty) start(term string, args ...string) {
	p.t.Helper()
	p.launch([]string{"TERM=" + term}, append([]string{p.bin}, args...)...)
}

func (p *tty) launch(env []string, argv ...string) {
	p.t.Helper()
	p.Start(p.home, append(p.env[:len(p.env):len(p.env)], env...), argv...)
	p.ttys++
}

// see 等到输出中出现 text，返回此前的内容。
func (p *tty) see(text string) string {
	p.t.Helper()
	defer func() {
		if p.t.Failed() {
			p.t.Logf("事件 %q", p.calls(""))
		}
	}()
	return p.See(text)
}

const (
	dumb   = "选择 › "
	screen = "Ctrl+C 退出"
)

// pick 在编号菜单中选择一项，返回下一个菜单的内容。
func (p *tty) pick(option string) string { p.t.Helper(); p.Send(option + "\r"); return p.see(dumb) }

// quit 从编号菜单退出。
func (p *tty) quit() { p.t.Helper(); p.Send("q\r"); p.finish(0) }

// finish 等待退出，并确认终端已复原、没有残留的连接。返回全部输出。
func (p *tty) finish(code int) string {
	p.t.Helper()
	out := p.Finish(code)
	if p.ttys--; p.ttys == 0 {
		p.gone()
	}
	return out
}

// gone 确认没有残留的 ssh、接入和事件进程，也没有意外的调用。
func (p *tty) gone() {
	p.t.Helper()
	p.until("连接进程退出", func() bool { return p.links() == nil })
	p.expect(p.calls("unexpected") == nil, "意外的调用")
}

// links 是仍在运行的连接进程。
func (w *world) links() (left []string) {
	for _, e := range w.events() {
		if (e.Prog == "ssh" || e.Prog == "hc" && len(e.Args) > 0 && (e.Args[0] == "attach" || e.Args[0] == "events")) && alive(e.PID) {
			left = append(left, fmt.Sprint(e.Prog, " ", e.Args[0], " ", e.PID))
		}
	}
	return
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func number(v any) int { n, _ := strconv.Atoi(fmt.Sprint(v)); return n }

// sample 是一台装有 App 的设备：两个同名 Space，以及应当排除的代理和其他机器的终端。
func sample() *device {
	make := func(sid, tid string, addresses ...string) *space {
		t := &tab{ID: tid, Name: "1"}
		for _, a := range addresses {
			t.Terminals = append(t.Terminals, pane{Terminal: a, Pane: "p" + a})
		}
		return &space{ID: sid, Name: "同名", Tabs: []*tab{t}}
	}
	home := "home"
	other := make("sp3", "tb3", "home/t1", "t7")
	other.Machine = &home
	return &device{Core: farCore, Spaces: []*space{make("sp1", "tb1", "t1", "t2", "t4", "t5", "t6"), make("sp2", "tb2", "t3"), other},
		Terms: map[string]facts{
			"t1": terminal("t1", "sp1", "tb1", "codex"),
			"t2": terminal("t2", "sp1", "tb1", "zsh"),
			"t3": terminal("t3", "sp2", "tb2", "claude-code"),
			"t4": terminal("t4", "sp1", "tb1", "ssh"),
			"t5": terminal("t5", "sp1", "tb1", "python3", "python3", "/opt/tools/hv", "device"),
			"t6": terminal("t6", "sp1", "tb1", "zsh", "zsh", "-lc", "exec /bin/hc attach t1"),
			"t7": terminal("t7", "sp3", "tb3", "codex"),
			"t8": terminal("t8", "", "", "zsh"),
		}}
}
