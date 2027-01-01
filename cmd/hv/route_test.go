package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// 短命令共用一次登录，直到主动断开。
func TestCommandsShareOneLogin(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.expect(w.good("exec", "lab", "--", "echo", "one") == "one\n")
	w.expect(number(w.hold()["idle"]) == 300, w.hold())
	w.bad(7, "^$", "exec", "lab", "--", "sh", "-c", "exit 7")
	w.good("exec", "lab", "--", "true")
	w.expect(w.trail() == "LOGIN EXEC EXEC EXEC", w.trail())
	w.expect(strings.Contains(w.good("disconnect", "lab"), "已释放"))
	w.expect(w.trail() == "LOGIN EXEC EXEC EXEC LOGOUT" && w.hold() == nil, w.trail())
	w.bad(1, "当前终端没有此连接", "disconnect", "lab")
}

func TestConcurrentCommandsLogInOnce(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	all := func() {
		var wait []func() string
		for n := range 5 {
			wait = append(wait, async(func() string { return w.good("exec", "lab", "--", "echo", fmt.Sprint(n)) }))
		}
		for n, get := range wait {
			w.expect(get() == fmt.Sprintln(n))
		}
	}
	all()
	w.expect(strings.Count(w.trail(), "LOGIN") == 1 && strings.Count(w.trail(), "EXEC") == 5 && !strings.Contains(w.trail(), "LOGOUT"), w.trail())
	w.expect(w.hold() != nil)
	// 连接离线后，并发的命令也只恢复一次，每条命令只执行一次。
	w.offline()
	all()
	w.expect(strings.Count(w.trail(), "LOGIN") == 2 && strings.Count(w.trail(), "EXEC") == 10, w.trail())
}

func (w *world) offline() {
	w.edit(func(s *state) {
		for i := range s.Machines {
			s.Machines[i].State = "unreachable"
		}
	})
}

func TestOfflineConnectionIsReplacedBeforeRunning(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.good("exec", "lab", "--", "true")
	w.offline()
	w.expect(w.good("exec", "lab", "--", "echo", "back") == "back\n")
	w.expect(w.trail() == "LOGIN EXEC LOGOUT LOGIN EXEC", w.trail())
}

func TestIdleRelease(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.expect(strings.Contains(w.good("connect", "lab", "--idle", "1"), "空闲 1 秒释放"))
	w.until("空闲释放", func() bool { return w.trail() == "LOGIN LOGOUT" })
	// 命令执行期间持有者到期退出。命令不受影响，结束后仍保持同一次登录。
	w.good("connect", "lab")
	running := async(func() string { return w.good("exec", "lab", "--", "sh", "-c", w.gate("go")+"; echo done") })
	w.until("命令开始", func() bool { return strings.Contains(w.trail(), "EXEC") })
	ok(t, os.Remove(w.holds()[0]))
	w.until("持有者退出", func() bool { return w.holders() == 0 })
	w.flag("go")
	w.expect(running() == "done\n")
	w.expect(w.trail() == "LOGIN LOGOUT LOGIN EXEC", w.trail())
	w.expect(number(w.hold()["idle"]) == 300)
}

// Core 停止后，后台的持有者自行结束，不再调用 hc，否则会把 Core 重新启动。记录留给下次使用者。
func TestStoppedCoreIsNotRestarted(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.good("exec", "lab", "--", "true")
	lock := w.home + "/.local/state/herdr-core/default/core.lock"
	path, err := os.ReadFile(lock)
	ok(t, err)
	ok(t, os.Remove(lock))
	n := len(w.calls("hc"))
	w.until("持有者退出", func() bool { return w.holders() == 0 })
	w.expect(len(w.calls("hc")) == n && w.trail() == "LOGIN EXEC", w.trail())
	w.write(lock, string(path))
	w.good("exec", "lab", "--", "true")
	w.expect(w.trail() == "LOGIN EXEC EXEC", w.trail())
}

// gate 是等待测试放行的 shell 片段。用例已经结束或等得太久时自己退出，不无限循环。
func (w *world) gate(name string) string {
	return "n=0; while [ ! -e '" + w.dir + "/" + name + "' ]; do [ -d '" + w.dir + "' ] && [ $n -lt 1500 ] || exit 75; n=$((n+1)); sleep 0.02; done"
}

func TestConnectExtendsButNeverShortens(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.good("exec", "lab", "--", "true")
	w.expect(strings.Contains(w.good("connect", "lab", "--idle", "600"), "空闲 600 秒"))
	w.expect(strings.Contains(w.good("connect", "lab", "--idle", "10"), "空闲 600 秒"))
	w.expect(number(w.hold()["idle"]) == 600 && strings.Count(w.trail(), "LOGIN") == 1)
	for _, idle := range []string{"0", "901"} {
		w.bad(1, "1–900", "connect", "lab", "--idle", idle)
	}
}

func TestOnceAndPermanentConnectionsLeaveNothing(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.good("exec", "lab", "--once", "--", "true")
	w.expect(w.trail() == "LOGIN EXEC LOGOUT" && w.hold() == nil, w.trail())
	// 常驻连接只借用：不新建、不移除，也不留后台持有者。
	w.machine(machine{Name: "mine", ID: farCore, State: "connected", Target: "lab"})
	w.good("exec", "lab", "--", "true")
	w.expect(w.trail() == "LOGIN EXEC LOGOUT EXEC" && w.hold() == nil, w.trail())
	w.expect(len(w.calls("hc exec --on mine")) == 1)
}

func (w *world) machine(ms ...machine) { w.edit(func(s *state) { s.Machines = ms }) }

// 已有连接与登记不符时停止，不抢占，也不执行。
func TestForeignConnectionsAreNotUsed(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	text := "work"
	base := machine{Name: "mine", ID: farCore, State: "connected", Target: "lab"}
	for name, change := range map[string]func(*machine){
		"身份": func(m *machine) { m.ID = "cccccccccccccccc" }, "目标": func(m *machine) { m.Target = "another" },
		"临时": func(m *machine) { m.Temporary = true }, "会话": func(m *machine) { m.Session = &text },
		"未连上": func(m *machine) { m.State = "connecting" }, "经由": func(m *machine) { m.Via = true },
	} {
		m := base
		change(&m)
		w.machine(m)
		if r := w.hv("exec", "lab", "--", "true"); r.code != 1 || r.err == "" || w.trail() != "" {
			t.Error(name, r, w.trail())
		}
	}
	w.machine()
}

// 登录失败时说明原因，不执行命令，也不改走 SSH。
func TestFailedLogin(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.flag("add-fail")
	w.bad(1, "cannot reach lab: timed out", "exec", "lab", "--", "true")
	w.expect(w.trail() == "LOGIN" && w.calls("ssh") == nil && w.hold() == nil)
}

// 持有者异常不影响命令的结果。
func TestUnusableHoldNeverChangesTheResult(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	holds := w.home + "/.local/state/hv/holds"
	ok(t, os.MkdirAll(holds[:len(holds)-6], 0o700))
	w.write(holds, "")
	w.expect(w.good("exec", "lab", "--", "echo", "done") == "done\n")
	ok(t, os.Remove(holds))
	w.good("exec", "lab", "--", "true")
	// 命令成功后状态目录才变得不可用。
	w.expect(w.good("exec", "lab", "--", "sh", "-c", fmt.Sprintf("echo done; mv '%s' '%s.old'; touch '%s'", holds, holds, holds)) == "done\n")
	w.expect(strings.Count(w.trail(), "EXEC") == 3)
	w.until("释放", func() bool { return strings.HasSuffix(w.trail(), "LOGOUT") })
}

func TestDisconnectWinsOverRunningCommand(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.good("exec", "lab", "--", "true")
	running := async(func() string { return w.good("exec", "lab", "--", "sh", "-c", w.gate("go")+"; echo done") })
	w.until("第二条命令", func() bool { return strings.Count(w.trail(), "EXEC") == 2 })
	w.good("disconnect", "lab")
	w.flag("go")
	w.expect(running() == "done\n")
	w.expect(w.hold() == nil && w.trail() == "LOGIN EXEC EXEC LOGOUT", w.trail())
	w.good("exec", "lab", "--", "true") // 之后的新命令照常持有
	w.expect(w.hold() != nil)
}

func TestDisconnectWhileCommandIsStarting(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.good("exec", "lab", "--", "true")
	w.pause("ls", 2)
	running := async(func() string { return w.good("exec", "lab", "--", "echo", "done") })
	w.held("ls") // 命令已取得连接，仍在核对，尚未执行
	w.good("disconnect", "lab")
	w.expect(w.trail() == "LOGIN EXEC", w.trail())
	w.resume("ls")
	w.expect(running() == "done\n")
	w.expect(w.hold() == nil && w.trail() == "LOGIN EXEC EXEC LOGOUT", w.trail())
}

func TestDisconnectWhileHolderIsStarting(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.pause("ls", 3)
	starting := async(func() string { r := w.hv("connect", "lab"); return fmt.Sprint(r.code, r.err) })
	w.held("ls")
	w.expect(w.trail() == "LOGIN", w.trail())
	w.bad(1, "没有此连接", "disconnect", "lab") // 尚无可释放的连接
	w.resume("ls")
	if got := starting(); !strings.Contains(got, "1") || !strings.Contains(got, "已被释放") {
		t.Fatal(got)
	}
	w.until("释放", func() bool { return w.trail() == "LOGIN LOGOUT" })
	w.expect(w.hold() == nil)
}

// 后台持有者迟迟不答复时，命令只多等一次，最多 5 秒。
func TestSlowHolderDelaysACommandOnce(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.pause("get", 2) // 第 1 次是命令自己的身份核验
	begin := time.Now()
	w.expect(w.good("exec", "lab", "--", "echo", "done") == "done\n")
	if spent := time.Since(begin); !w.has("held-get") || spent < 4*time.Second || spent > 9500*time.Millisecond {
		t.Fatal(spent)
	}
	w.resume("get")
}

// 持有者被强制结束后，下一条命令照常执行，只登录一次，并恢复持有。
func TestKilledHolderIsReplaced(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.good("connect", "lab")
	ok(t, syscall.Kill(number(w.hold()["pid"]), syscall.SIGKILL))
	w.until("持有者退出", func() bool { return w.holders() == 0 })
	w.expect(w.good("exec", "lab", "--", "echo", "ok") == "ok\n")
	w.expect(w.hold() != nil && w.holders() == 1)
}

// 命令被中断时不留下连接，按键中断返回 130，终止信号返回 128+n。
func TestInterruptedCommandReleases(t *testing.T) {
	for sig, code := range map[syscall.Signal]int{syscall.SIGINT: 130, syscall.SIGTERM: 143, syscall.SIGHUP: 129} {
		t.Run(sig.String(), func(t *testing.T) {
			w := newWorld(t)
			w.register("core")
			c := w.command(nil, "exec", "lab", "--once", "--", "sh", "-c", w.gate("go"))
			ok(t, c.Start())
			w.until("命令开始", func() bool { return strings.Contains(w.trail(), "EXEC") })
			ok(t, c.Process.Signal(sig))
			c.Wait()
			w.flag("go")
			w.expect(c.ProcessState.ExitCode() == code, c.ProcessState)
			w.until("释放", func() bool { return w.trail() == "LOGIN EXEC LOGOUT" })
		})
	}
	// hv 被强制结束时来不及清理，由独立的持有进程负责。
	t.Run("killed", func(t *testing.T) {
		w := newWorld(t)
		w.register("core")
		c := w.command(nil, "exec", "lab", "--once", "--", "sh", "-c", w.gate("go"))
		ok(t, c.Start())
		w.until("命令开始", func() bool { return strings.Contains(w.trail(), "EXEC") })
		ok(t, c.Process.Kill())
		c.Wait()
		w.until("释放", func() bool { return w.trail() == "LOGIN EXEC LOGOUT" })
		w.flag("go")
	})
}

// 申请连接期间登记被改动或删除时，释放连接，不执行远端命令。
func TestConfigChangedWhileConnecting(t *testing.T) {
	route := func(host, core string) string {
		return `{"schema":1,"routes":{"lab":{"kind":"core","core_id":"` + core + `","ssh_host":"` + host + `"}}}`
	}
	for name, body := range map[string]string{"删除": `{"schema":1,"routes":{}}`, "换主机": route("second", farCore), "换 Core": route("lab", otherCore)} {
		for _, offline := range []bool{false, true} { // 离线时先释放旧连接，再重新申请
			t.Run(fmt.Sprint(name, offline), func(t *testing.T) {
				w := newWorld(t)
				w.register("core")
				ran := 0
				if offline {
					w.good("exec", "lab", "--", "true")
					w.offline()
					ran = 1
				}
				w.pause("ls", 1)
				r := make(chan result, 1)
				go func() { r <- w.hv("exec", "lab", "--once", "--", "echo", "old") }()
				w.held("ls")
				w.config(body)
				w.resume("ls")
				got := <-r
				w.expect(got.code == 1 && got.out == "" && got.err != "", got)
				w.expect(strings.Count(w.trail(), "EXEC") == ran, w.trail())
				w.until("释放", func() bool { return offline || strings.Count(w.trail(), "LOGIN") == strings.Count(w.trail(), "LOGOUT") })
			})
		}
	}
}

// 键名只按原样匹配，大小写不同的键不能改变访问的对象。
func TestConfigKeysAreExact(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	entry := `"kind":"core","core_id":"` + farCore + `","ssh_host":"lab"`
	w.config(`{"schema":1,"SCHEMA":2,"routes":{"lab":{` + entry + `,"SSH_HOST":"second","CORE_ID":"` + otherCore + `","Kind":"app"}},"Routes":{}}`)
	w.expect(w.good("exec", "lab", "--once", "--", "echo", "ok") == "ok\n")
	w.expect(len(w.calls("hc machine add")) == 1 && !strings.Contains(strings.Join(w.calls("hc"), " "), "second"))
	n := len(w.calls(""))
	for _, key := range []string{"kind", "core_id", "ssh_host"} {
		w.config(`{"schema":1,"routes":{"lab":{` + strings.Replace(entry, key, strings.ToUpper(key), 1) + `}}}`)
		w.bad(1, "配置无效", "exec", "lab", "--", "true")
	}
	w.expect(len(w.calls("")) == n)
}

// 参数原样传给 hc，标准输入只在 -i 时转发。
func TestExecArguments(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	if r := w.feed("payload", nil, "exec", "-i", "lab", "--", "cat"); r.code != 0 || r.out != "payload" {
		t.Fatal(r)
	}
	if r := w.feed("payload", nil, "exec", "lab", "--", "cat"); r.code != 0 || r.out != "" {
		t.Fatal(r)
	}
	value := "空 格'\n$HOME;$(echo no)"
	w.expect(w.good("exec", "--cwd", "/tmp", "lab", "--timeout", "30", "--", "printf", "%s", value) == value)
	name := fmt.Sprint(w.hold()["name"])
	w.expect(len(w.calls("hc exec --on "+name+" --cwd /tmp --timeout 30 -- printf %s ")) == 1)
	var got struct {
		Code  int
		Flags []string
	}
	ok(t, json.Unmarshal([]byte(w.good("exec", "lab", "--json", "--", "true")), &got))
	w.expect(strings.Join(got.Flags, " ") == "--on "+name+" --timeout 60 --json", got.Flags)
	for _, args := range [][]string{{"lab"}, {"lab", "--"}, {"lab", "--", ""}, {"--", "true"}, {"lab", "--timeout", "601", "--", "true"},
		{"lab", "--timeout", "x", "--", "true"}, {"lab", "extra", "--", "true"}, {"lab", "--unknown", "--", "true"}} {
		w.bad(2, ".", append([]string{"exec"}, args...)...)
	}
	w.expect(strings.Contains(w.good("file", "read", "lab", "/etc/hosts"), "FILE /etc/hosts"))
	w.expect(len(w.calls("hc file read --on "+name+" -- /etc/hosts")) == 1)
	w.bad(2, ".", "file", "read", "lab", "/a", "--", "/b")
	w.bad(2, ".", "file", "write", "lab", "/a")
}

// 未登记、没有终端身份或配置不安全时，在调用任何程序之前停止。
func TestCheckBeforeExecution(t *testing.T) {
	w := newWorld(t)
	w.bad(1, "未授信", "exec", "lab", "--", "true")
	w.register("core")
	if r := w.feed("", []string{"HC_TERMINAL_ID="}, "exec", "lab", "--", "true"); r.code != 1 || !strings.Contains(r.err, "终端身份") {
		t.Fatal(r)
	}
	file := w.home + "/.config/outrider/hv.json"
	ok(t, os.Chmod(file, 0o666))
	w.bad(1, "不安全", "exec", "lab", "--", "true")
	ok(t, os.Chmod(file, 0o600))
	ok(t, os.Rename(file, file+".real"))
	ok(t, os.Symlink(file+".real", file))
	w.bad(1, "不安全", "exec", "lab", "--", "true")
	ok(t, os.Remove(file))
	route := `"kind":"core","core_id":"` + farCore + `","ssh_host":"lab"`
	for _, body := range []string{"", "[]", "{}", `{"schema":2,"routes":{}}`, `{"schema":1,"routes":[]}`,
		`{"schema":1,"routes":{"lab":{` + strings.Replace(route, `"lab"`, `"-F"`, 1) + `}}}`,
		`{"schema":1,"routes":{"lab":{` + strings.Replace(route, `"core"`, `"other"`, 1) + `}}}`,
		`{"schema":1,"routes":{"lab":{` + strings.Replace(route, farCore, "short", 1) + `}}}`,
		`{"schema":1,"routes":{"a b":{` + route + `}}}`} {
		w.config(body)
		w.bad(1, "配置无效", "exec", "lab", "--", "true")
	}
	w.expect(w.calls("") == nil)
}

func TestBatch(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	value := "空 格'\n$HOME;$(echo no)"
	batch := func(v any, args ...string) result {
		return w.feed(string(encode(v)), nil, append([]string{"batch", "lab"}, args...)...)
	}
	r := batch([][]string{{"/usr/bin/printf", "%s", value}, {"/bin/sh", "-c", "exit 19"}, {"/usr/bin/printf", "never"}})
	w.expect(r.code == 19 && r.out == value && strings.Contains(r.err, "第 2 项退出 19"), r)
	w.expect(w.trail() == "LOGIN EXEC", w.trail()) // 整批只有一次远端调用
	long := make([][]string, 101)
	for i := range long {
		long[i] = []string{"a"}
	}
	for _, v := range []any{[]string{}, []string{"pwd"}, [][]string{{}}, [][]string{{""}}, [][]string{{"-c"}}, [][]string{{"pwd", "\x00"}}, long,
		[][]int{{1}}, [][]string{make([]string, 129)}, [][]string{{"a", strings.Repeat("x", 65536)}}, facts{}} {
		r := batch(v)
		w.expect(r.code == 1 && strings.Contains(r.err, "1–100"), r, v)
	}
	for _, in := range []string{`[["echo","first"],["echo",null]]`, `[["echo"],null]`, "[[\"echo\",\"\xff\"]]", `[["echo","\ud800"]]`, `[["echo","\udc00"]]`, `[["echo","\ud800\ud800"]]`, `[["echo","\ud800","\udc00"]]`,
		`[["echo","\ud800\n"]]`, `[["echo","first"],["echo","\\ufffd","\ud800"]]`, "[[\"echo\",\"\\\\ufffd\",\"\xff\"]]", `[["echo"]] []`} {
		r := w.feed(in, nil, "batch", "lab")
		w.expect(r.code == 1 && strings.Contains(r.err, "1–100"), r, in)
	}
	w.expect(w.trail() == "LOGIN EXEC", w.trail())
	r = w.feed(`[["/usr/bin/printf","%s|","\ufffd","�","\\ufffd","\\ud800","\ud83d\uDE42","\"\\"]]`, nil, "batch", "lab")
	w.expect(r == result{0, `�|�|\ufffd|\ud800|🙂|"\|`, ""}, r)
	r = batch([][]string{{"echo", "a"}, {"echo", "b"}}, "--once")
	w.expect(r == result{0, "a\nb\n", ""}, r)
}

// 等待输入时 Ctrl+C 立即退出，不需要先结束输入。
func TestBatchInputCanBeInterrupted(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	in, out, err := os.Pipe()
	ok(t, err)
	defer in.Close()
	defer out.Close()
	c := w.command(nil, "batch", "lab")
	c.Stdin = in
	ok(t, c.Start())
	defer time.AfterFunc(20*time.Second, func() { c.Process.Kill() }).Stop()
	out.WriteString("[[")
	w.until("读取输入", func() bool { n, err := unix.IoctlGetInt(int(in.Fd()), unread); return err == nil && n == 0 })
	ok(t, c.Process.Signal(syscall.SIGINT))
	c.Wait()
	w.expect(c.ProcessState.ExitCode() == 130, c.ProcessState)
	p := w.tty(80, 24)
	p.start("dumb", "batch", "lab")
	p.Send("[[")
	p.see("[[")
	p.Send("\x03")
	p.finish(130)
	w.expect(w.calls("") == nil)
}

func TestRunAndFollow(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	var job struct {
		Job, Host, Address string
		CoreID             string `json:"core_id"`
	}
	ok(t, json.Unmarshal([]byte(w.good("run", "lab", "--cwd", "/srv", "--outlive-parent", "--", "sleep", "1")), &job))
	name := fmt.Sprint(w.hold()["name"])
	if !regexp.MustCompile(`^lab/`+farCore+`/t\d+@\d+$`).MatchString(job.Job) || job.Host != "lab" || job.CoreID != farCore || !strings.HasPrefix(job.Address, name+"/") {
		t.Fatal(job)
	}
	w.expect(len(w.calls("hc run --on "+name+" --cwd /srv --bg --json --outlive-parent -- sleep 1")) == 1)
	var got map[string]any
	ok(t, json.Unmarshal([]byte(w.good("get", job.Job)), &got))
	w.expect(len(got) == 7 && got["address"] == job.Address && got["state"] == "live", got)
	w.expect(w.good("read", job.Job) == "OUTPUT of "+job.Address+"\n")
	w.expect(len(w.calls("hc read --lines 0 "+job.Address)) == 1)
	w.expect(strings.Contains(w.good("wait", job.Job), `"waited":true`))
	bare := job.Address[len(name)+1:]
	w.edit(func(s *state) {
		s.Devices["lab"].Terms[bare]["state"] = "finished"
		s.Devices["lab"].Terms[bare]["exit_code"] = 3
	})
	ok(t, json.Unmarshal([]byte(w.good("wait", job.Job)), &got))
	w.expect(len(w.calls("hc wait")) == 1 && number(got["exit_code"]) == 3, got)
	// 身份不符的标识不会转到别的终端。
	calls := len(w.calls("hc read"))
	w.bad(1, "不匹配", "read", "lab/cccccccccccccccc/t1@100")
	w.bad(1, "身份已变化", "read", "lab/"+farCore+"/t1@101")
	w.bad(1, "job 标识", "read", "lab/t1")
	w.expect(len(w.calls("hc read")) == calls)
	// 任务已提交但取不到标识时，只提醒核对，不重发。
	w.flag("run-lost")
	r := w.hv("run", "lab", "--", "true")
	w.expect(r.code == 0 && strings.Contains(r.err, "勿重发") && !strings.Contains(r.out, `"job"`) && len(w.calls("hc run")) == 2, r)
}

func TestDoctor(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	// 本机 Core 没有运行时只列出登记，不调用会启动它的 hc。
	lock := w.home + "/.local/state/herdr-core/default/core.lock"
	path, err := os.ReadFile(lock)
	ok(t, err)
	ok(t, os.Remove(lock))
	out := w.good("doctor")
	w.expect(regexp.MustCompile(`lab  core  未检查\n.*没有运行`).MatchString(out) && w.calls("") == nil, out)
	w.write(lock, string(path))
	w.expect(strings.Contains(w.good("doctor"), "lab  core  未连接"))
	w.good("connect", "lab")
	out = w.good("doctor")
	w.expect(strings.Contains(out, "lab  core  connected") && strings.Contains(out, "就绪") && strings.Contains(out, "受管 "+farCore+" · 在用") &&
		strings.Contains(out, "持有终端 t9 · 临时"), out)
	// 清理没有得到确认时留下提示，disconnect 和 doctor 都会说明。
	w.flag("rm-fail")
	w.bad(1, "清理未确认", "disconnect", "lab")
	w.expect(strings.Contains(w.good("doctor"), "清理未确认"))
	w.bad(1, "清理未确认", "disconnect", "lab")
	w.unflag("rm-fail")
	w.good("connect", "lab")
	w.good("disconnect", "lab")
	w.expect(!strings.Contains(w.good("doctor"), "清理未确认"))
	w.bad(2, ".", "doctor", "extra")
}

// 帮助和版本不连接任何设备，也不要求终端。
func TestHelpAndVersion(t *testing.T) {
	w := newWorld(t)
	w.expect(regexp.MustCompile(`^hv \S+\n$`).MatchString(w.good("--version")))
	var info struct{ Component, Version string }
	ok(t, json.Unmarshal([]byte(w.good("version")), &info))
	w.expect(info.Component == "hv" && info.Version != "", info)
	for _, args := range [][]string{{"--help"}, {"-h"}, {"exec", "--help"}, {"batch", "-h"}, {"run", "-h"}, {"get", "-h"}, {"read", "-h"}, {"wait", "-h"},
		{"file", "-h"}, {"connect", "-h"}, {"disconnect", "-h"}, {"doctor", "-h"}, {"add", "-h"}} {
		w.expect(w.good(args...) != "", args)
	}
	w.bad(2, ".", "--unknown")
	w.expect(w.calls("") == nil)
}
