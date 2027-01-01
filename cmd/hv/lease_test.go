package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/testkit"
)

// 连接由独立的 hv _lease 进程持有。这里逐一检查它在中断、崩溃和并发时的收尾，
// 用 handoff routes list 和 recover 核对留下的记录。

// leaseHC 是这组用例的替身，可以停在建立连接的任何一步。状态在 FAKE_HC 目录。
func leaseHC(dir string, args []string) int {
	has := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return 70
	}
	locked := func(f func()) {
		syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		f()
	}
	file := filepath.Join(dir, "machines.json")
	save := func(ms []machine) { b, _ := json.Marshal(ms); os.WriteFile(file, b, 0o600) }
	load := func() (ms []machine) {
		b, _ := os.ReadFile(file)
		json.Unmarshal(b, &ms)
		// 已受理但延迟出现的连接，由测试放行。
		late := filepath.Join(dir, "late")
		if b, err := os.ReadFile(late); err == nil && has("late-go") {
			var m machine
			json.Unmarshal(b, &m)
			ms = append(ms, m)
			os.Remove(late)
			save(ms)
		}
		return
	}
	put := func(v any) int { json.NewEncoder(os.Stdout).Encode(v); return 0 }
	call := strings.Join(args, " ")
	if strings.HasPrefix(call, "machine add") || strings.HasPrefix(call, "machine rm") {
		locked(func() {
			f, _ := os.OpenFile(filepath.Join(dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			fmt.Fprintln(f, call)
			f.Close()
		})
	}
	code := 0
	switch {
	case strings.HasPrefix(call, "get t1"):
		return put(map[string]any{"address": "t1", "state": "live", "created_ms": 1000})
	case strings.HasPrefix(call, "server status"):
		return put(map[string]any{"core": map[string]string{"id": localCore, "name": "local"}})
	case call == "machine ls --json":
		var ms []machine
		locked(func() { ms = load() })
		if has("connecting") {
			for i := range ms {
				ms[i].State, ms[i].ID = "connecting", ""
			}
			if len(ms) > 0 {
				os.WriteFile(filepath.Join(dir, "seen-connecting"), nil, 0o600)
			}
		}
		if has("late") {
			os.WriteFile(filepath.Join(dir, "seen-late"), nil, 0o600)
		}
		// 首次快照之后连接类型被外部改变。
		if has("flip") {
			if has("flipped") {
				for i := range ms {
					ms[i].Temporary = !ms[i].Temporary
				}
			}
			os.WriteFile(filepath.Join(dir, "flipped"), nil, 0o600)
		}
		return put(map[string]any{"machines": append([]machine{}, ms...)})
	case strings.HasPrefix(call, "machine add --temp --name ") && len(args) == 7 && args[5] == "--json":
		if has("add-fail") {
			fmt.Fprintln(os.Stderr, `{"error":{"kind":"unreachable","message":"cannot reach lab-host: timed out"}}`)
			return 1
		}
		if has("add-hold") { // 停在创建途中，由测试放行。测试中途失败时不无限期留下进程
			os.WriteFile(filepath.Join(dir, "adding"), nil, 0o600)
			for end := time.Now().Add(25 * time.Second); !has("add-go"); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(end) {
					return 75
				}
			}
		}
		if has("add-late") {
			b, _ := json.Marshal(machine{Name: args[4], ID: farCore, State: "connected", Temporary: true, Target: args[6]})
			os.WriteFile(filepath.Join(dir, "late"), b, 0o600)
			if has("add-late-fail") {
				return 1
			}
			return put(map[string]any{})
		}
		locked(func() {
			save(append(load(), machine{Name: args[4], ID: farCore, State: "connected", Temporary: true, Target: args[6]}))
		})
		return put(map[string]any{})
	case strings.HasPrefix(call, "machine rm ") && len(args) == 4:
		if has("rm-fail") {
			return 1
		}
		locked(func() {
			ms := load()
			n := slices.DeleteFunc(slices.Clone(ms), func(m machine) bool { return m.Name == args[2] })
			if len(n) == len(ms) {
				code = 1
			}
			save(n)
		})
		return code
	}
	fmt.Fprintln(os.Stderr, "unexpected hc call:", call)
	return 64
}

type holdWorld struct {
	t               *testing.T
	root, fake, bin string
	env             []string
}

// buildLease 返回 hv，同一目录中还有 handoff。
func buildLease(t *testing.T) string {
	t.Helper()
	dir, err := buildOnce()
	ok(t, err)
	return dir + "/hv"
}

func newHoldWorld(t *testing.T, bin string) *holdWorld {
	t.Helper()
	root, mark := testkit.NewRoot(t)
	w := &holdWorld{t: t, root: root, bin: bin}
	w.fake = w.root + "/fake"
	for _, d := range []string{w.fake, w.root + "/bin", w.root + "/home/.config/outrider"} {
		ok(t, os.MkdirAll(d, 0o700))
	}
	self, err := os.Executable()
	ok(t, err)
	ok(t, os.Symlink(self, w.root+"/bin/hc"))
	w.env = []string{"HOME=" + w.root + "/home", "PATH=" + w.root + "/bin:/usr/bin:/bin", "HC_TERMINAL_ID=t1", "FAKE_HC=" + w.fake,
		mark, "GORACE=atexit_sleep_ms=0"} // 假 hc 也带竞态检测，免去每次退出的一秒停顿
	// 本机 Core 看起来正在运行。
	l, err := net.Listen("unix", w.root+"/s")
	ok(t, err)
	t.Cleanup(func() { l.Close() })
	ok(t, os.MkdirAll(w.root+"/home/.local/state/herdr-core/default", 0o700))
	ok(t, os.WriteFile(w.root+"/home/.local/state/herdr-core/default/core.lock", []byte(w.root+"/s"), 0o600))
	w.config("hv.json", `{"schema":1,"routes":{"lab":{"kind":"core","core_id":"`+farCore+`","ssh_host":"lab-host"}}}`)
	return w
}

func (w *holdWorld) config(name, body string) {
	w.t.Helper()
	ok(w.t, os.WriteFile(w.root+"/home/.config/outrider/"+name, []byte(body), 0o600))
}
func (w *holdWorld) flag(name string) {
	w.t.Helper()
	ok(w.t, os.WriteFile(w.fake+"/"+name, nil, 0o600))
}
func (w *holdWorld) unflag(name string) { w.t.Helper(); ok(w.t, os.Remove(w.fake+"/"+name)) }

func (w *holdWorld) machines(set ...machine) []machine {
	w.t.Helper()
	if set != nil {
		b, _ := json.Marshal(set)
		ok(w.t, os.WriteFile(w.fake+"/machines.json", b, 0o600))
	}
	var ms []machine
	b, _ := os.ReadFile(w.fake + "/machines.json")
	json.Unmarshal(b, &ms)
	return ms
}

func (w *holdWorld) calls() (adds, removes int) {
	b, _ := os.ReadFile(w.fake + "/calls")
	return strings.Count(string(b), "machine add"), strings.Count(string(b), "machine rm")
}

// journals 返回尚未回收的受管记录数。
func (w *holdWorld) journals() int {
	m, _ := filepath.Glob(w.root + "/home/.local/state/outrider/routes/*/*/owned.json")
	return len(m)
}

func (w *holdWorld) clean(adds int) {
	w.t.Helper()
	a, r := w.calls()
	if a != adds || r != adds || len(w.machines()) != 0 || w.journals() != 0 {
		w.t.Fatalf("未完整回收：add=%d rm=%d 连接=%v 记录=%d", a, r, w.machines(), w.journals())
	}
}

// run 运行 hv 的内部子命令。routes 开头的用 handoff 执行。
func (w *holdWorld) run(args ...string) (int, map[string]any, string) {
	w.t.Helper()
	bin := w.bin
	if args[0] == "routes" {
		bin = filepath.Dir(bin) + "/handoff"
	}
	c := exec.Command(bin, args...)
	c.Env, c.Dir = w.env, w.root
	// 保持 stdin 打开。_lease 会把 EOF 当作释放，掩盖真正的拒绝原因。
	stdin, err := c.StdinPipe()
	ok(w.t, err)
	defer stdin.Close()
	var buf bytes.Buffer
	c.Stdout = &buf
	ok(w.t, c.Start())
	timer := time.AfterFunc(20*time.Second, func() { c.Process.Kill() })
	c.Wait()
	timer.Stop()
	out := buf.Bytes()
	var v map[string]any
	json.Unmarshal(out, &v)
	return c.ProcessState.ExitCode(), v, string(out)
}

type holder struct {
	t     *testing.T
	cmd   *exec.Cmd
	stdin io.WriteCloser
	out   *bufio.Reader
	pipe  *os.File
}

func (w *holdWorld) start() *holder {
	w.t.Helper()
	h := &holder{t: w.t, cmd: exec.Command(w.bin, "_lease", "lab")}
	h.cmd.Env, h.cmd.Dir = w.env, w.root
	r, out, err := os.Pipe()
	ok(w.t, err)
	h.cmd.Stdout, h.pipe, h.out = out, r, bufio.NewReader(r)
	h.stdin, err = h.cmd.StdinPipe()
	ok(w.t, err)
	ok(w.t, h.cmd.Start())
	out.Close()
	w.t.Cleanup(func() { h.cmd.Process.Kill(); h.stdin.Close(); r.Close() })
	return h
}

func (h *holder) ready() map[string]any {
	h.t.Helper()
	line := make(chan string, 1)
	go func() { s, _ := h.out.ReadString('\n'); line <- s }()
	select {
	case s := <-line:
		var v map[string]any
		json.Unmarshal([]byte(s), &v)
		ready, ok := v["ready"].(map[string]any)
		if !ok {
			rest, _ := io.ReadAll(h.out)
			h.t.Fatalf("不是就绪回执：%s%s", s, rest)
		}
		return ready
	case <-time.After(15 * time.Second):
		h.t.Fatal("等待就绪回执超时")
		return nil
	}
}

func (h *holder) wait() int {
	h.t.Helper()
	done := make(chan struct{})
	go func() { h.cmd.Wait(); close(done) }()
	select {
	case <-done:
		return h.cmd.ProcessState.ExitCode()
	case <-time.After(20 * time.Second):
		h.t.Fatal("持有进程没有退出")
		return -1
	}
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatal("没有等到", path)
}

// waitOpen 等到进程打开指定文件。用于确认它已经走到等锁这一步，产品在此之前已接管信号。
func (h *holder) waitOpen(path string) {
	h.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if hasOpen(h.cmd.Process.Pid, path) {
			return
		}
	}
	h.t.Fatal("进程没有打开", path)
}

func hasOpen(pid int, path string) bool {
	if runtime.GOOS == "linux" {
		path, err := filepath.EvalSymlinks(path)
		fds, _ := filepath.Glob(fmt.Sprintf("/proc/%d/fd/*", pid))
		return err == nil && slices.ContainsFunc(fds, func(fd string) bool { to, _ := os.Readlink(fd); return to == path })
	}
	// 由 lsof 按文件筛选。它输出的路径会随语言环境转义，不能拿来比较。
	out, err := exec.Command("/usr/sbin/lsof", "-nP", "-a", "-p", fmt.Sprint(pid), "-Ff", path).Output()
	return err == nil && strings.Contains("\n"+string(out), "\nf")
}

// 没有设置语言环境时，中文路径也要能认出来。
func TestHasOpenWithoutLocale(t *testing.T) {
	for _, name := range []string{"LANG", "LC_CTYPE"} {
		t.Setenv(name, "")
	}
	t.Setenv("LC_ALL", "C")
	path := t.TempDir() + "/中文 路径"
	ok(t, os.WriteFile(path, nil, 0o600))
	if hasOpen(os.Getpid(), path) {
		t.Fatal("还没有打开")
	}
	f, err := os.Open(path)
	ok(t, err)
	defer f.Close()
	if !hasOpen(os.Getpid(), path) {
		t.Fatal("没有认出已打开的文件")
	}
}

func TestLeaseHandshakeAndRelease(t *testing.T) {
	t.Parallel()
	bin := buildLease(t)
	for name, release := range map[string]func(*holder){
		"关闭 stdin": func(h *holder) { h.stdin.Close() },
		"写入一个字节":   func(h *holder) { h.stdin.Write([]byte("x")) },
		// 内容不解释、不执行，只当作释放。
		"写入命令":    func(h *holder) { io.WriteString(h.stdin, "touch /nonexistent; rm -rf x\n") },
		"SIGINT":  func(h *holder) { h.cmd.Process.Signal(syscall.SIGINT) },
		"SIGTERM": func(h *holder) { h.cmd.Process.Signal(syscall.SIGTERM) },
		"SIGHUP":  func(h *holder) { h.cmd.Process.Signal(syscall.SIGHUP) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newHoldWorld(t, bin)
			h := w.start()
			v := h.ready()
			ms := w.machines()
			if len(ms) != 1 || len(v) != 5 || v["name"] != ms[0].Name || v["local"] != localCore ||
				v["core_id"] != farCore || v["ssh_host"] != "lab-host" || v["temporary"] != true {
				t.Fatal(v, ms)
			}
			time.Sleep(100 * time.Millisecond)
			if h.cmd.ProcessState != nil || len(w.machines()) != 1 {
				t.Fatal("没有保持持有")
			}
			release(h)
			if code := h.wait(); code != 0 {
				t.Fatal(code)
			}
			if rest, _ := io.ReadAll(h.out); len(rest) != 0 {
				t.Fatalf("就绪后有多余输出 %q", rest)
			}
			w.clean(1)
		})
	}
}

// 调用者在就绪前崩溃：写回执时断管，仍须回收连接。
func TestLeaseSurvivesDeadCaller(t *testing.T) {
	t.Parallel()
	w := newHoldWorld(t, buildLease(t))
	w.flag("add-hold")
	h := w.start()
	waitFile(t, w.fake+"/adding")
	h.pipe.Close()
	h.stdin.Close()
	w.flag("add-go")
	if code := h.wait(); code == 0 {
		t.Fatal("回执没有送达，不应报告成功")
	}
	w.clean(1)
}

func TestLeaseInterruptedBeforeReady(t *testing.T) {
	t.Parallel()
	bin := buildLease(t)
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		t.Run("创建期间 "+sig.String(), func(t *testing.T) {
			t.Parallel()
			w := newHoldWorld(t, bin)
			w.flag("add-hold")
			h := w.start()
			waitFile(t, w.fake+"/adding")
			h.cmd.Process.Signal(sig)
			w.flag("add-go")
			if code := h.wait(); code != 1 {
				t.Fatal(code)
			}
			if out, _ := io.ReadAll(h.out); strings.Contains(string(out), `"ready"`) || !strings.Contains(string(out), "已中断") {
				t.Fatal(string(out))
			}
			w.clean(1)
		})
	}
	// 尚未得到远端身份时无法安全移除：保留记录并提示，身份明确后由 recover 回收。
	t.Run("等待连上期间", func(t *testing.T) {
		t.Parallel()
		w := newHoldWorld(t, bin)
		w.flag("connecting")
		h := w.start()
		waitFile(t, w.fake+"/seen-connecting")
		h.cmd.Process.Signal(syscall.SIGTERM)
		if code := h.wait(); code != 1 {
			t.Fatal(code)
		}
		if out, _ := io.ReadAll(h.out); !strings.Contains(string(out), "连接记录尚未清除") {
			t.Fatal(string(out))
		}
		if a, r := w.calls(); a != 1 || r != 0 || w.journals() != 1 {
			t.Fatal(a, r, w.journals())
		}
		w.unflag("connecting")
		if code, v, out := w.run("routes", "recover", farCore); code != 0 || v["state"] != "removed" {
			t.Fatal(code, out)
		}
		w.clean(1)
	})
}

// 创建途中被强制结束：hc 子进程仍在运行，此时查不到连接不能当作没有创建。
func TestKilledDuringCreationKeepsOwnership(t *testing.T) {
	t.Parallel()
	w := newHoldWorld(t, buildLease(t))
	w.flag("add-hold")
	h := w.start()
	waitFile(t, w.fake+"/adding")
	h.cmd.Process.Kill()
	h.wait()
	if code, v, out := w.run("routes", "recover", farCore); code != 0 || v["state"] != "creating" || w.journals() != 1 {
		t.Fatal(code, out, w.journals())
	}
	if code, _, out := w.run("_lease", "lab"); code != 1 || !strings.Contains(out, "正在建立连接，请稍后重试") {
		t.Fatal(code, out)
	}
	w.flag("add-go")
	for deadline := time.Now().Add(10 * time.Second); len(w.machines()) == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("假 hc 没有完成创建")
		}
	}
	if code, v, out := w.run("routes", "recover", farCore); code != 0 || v["state"] != "removed" {
		t.Fatal(code, out)
	}
	w.clean(1)
}

// hc 已返回但连接稍后才出现：不论返回成功还是失败，都不能提前放弃记录。
func TestLateConnectionKeepsOwnership(t *testing.T) {
	t.Parallel()
	bin := buildLease(t)
	for name, tc := range map[string]struct {
		flags []string
		code  string
	}{
		"返回失败":       {[]string{"add-late", "add-late-fail"}, "没有确认连接已建立"},
		"返回成功后调用者离开": {[]string{"add-late"}, "已中断。连接记录尚未清除"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newHoldWorld(t, bin)
			for _, f := range tc.flags {
				w.flag(f)
			}
			h := w.start()
			waitFile(t, w.fake+"/late")
			if len(tc.flags) == 1 {
				h.stdin.Close()
			}
			out, _ := io.ReadAll(h.out)
			if code := h.wait(); code != 1 || !strings.Contains(string(out), tc.code) {
				t.Fatal(code, string(out))
			}
			if code, v, out := w.run("routes", "recover", farCore); code != 0 || v["state"] != "creating" || w.journals() != 1 {
				t.Fatal(code, out)
			}
			w.flag("late-go")
			if code, v, out := w.run("routes", "recover", farCore); code != 0 || v["state"] != "removed" {
				t.Fatal(code, out)
			}
			w.clean(1)
		})
	}
	// 没有中断时，等到它出现并正常交付。
	w := newHoldWorld(t, bin)
	w.flag("add-late")
	h := w.start()
	waitFile(t, w.fake+"/seen-late") // 至少有一次查询没有看到它
	w.flag("late-go")
	h.ready()
	if m, _ := filepath.Glob(w.root + "/home/.local/state/outrider/routes/*/*/creating"); len(m) != 0 {
		t.Fatal("就绪后仍留有创建标记")
	}
	h.stdin.Close()
	if code := h.wait(); code != 0 {
		t.Fatal(code)
	}
	w.clean(1)
}

// 断网时创建失败会说明原因，网络恢复并过了宽限期后，下次申请直接成功，不必手工 recover。
func TestFailedCreationRecoversByItself(t *testing.T) {
	t.Parallel()
	w := newHoldWorld(t, buildLease(t))
	w.flag("add-fail")
	if code, _, out := w.run("_lease", "lab"); code != 1 || !strings.Contains(out, "一分钟后可以重试") || !strings.Contains(out, "没有确认连接已建立：cannot reach lab-host: timed out。") {
		t.Fatal(code, out)
	}
	w.unflag("add-fail")
	if code, _, out := w.run("_lease", "lab"); code != 1 || !strings.Contains(out, "秒后重试") {
		t.Fatal(code, out)
	}
	marks, _ := filepath.Glob(w.root + "/home/.local/state/outrider/routes/*/*/creating")
	if len(marks) != 1 {
		t.Fatal(marks)
	}
	old := time.Now().Add(-2 * time.Minute)
	ok(t, os.Chtimes(marks[0], old, old))
	h := w.start()
	h.ready()
	h.stdin.Close()
	if code := h.wait(); code != 0 {
		t.Fatal(code)
	}
	if a, r := w.calls(); a != 2 || r != 1 || len(w.machines()) != 0 || w.journals() != 0 { // 第一次没有建成，无需移除
		t.Fatal(a, r, w.machines(), w.journals())
	}
}

// 等待其他进程期间调用者离开，拿到锁后不能再建连接。
func TestCallerLeavingWhileWaitingCreatesNothing(t *testing.T) {
	t.Parallel()
	bin := buildLease(t)
	for name, leave := range map[string]func(*holder){
		"EOF":  func(h *holder) { h.stdin.Close() },
		"一个字节": func(h *holder) { h.stdin.Write([]byte("x")) },
		"双管关闭": func(h *holder) { h.pipe.Close(); h.stdin.Close() },
		"信号":   func(h *holder) { h.cmd.Process.Signal(syscall.SIGTERM) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newHoldWorld(t, bin)
			dir := w.root + "/home/.local/state/outrider/routes/" + localCore + "/" + farCore
			ok(t, os.MkdirAll(dir, 0o700))
			gate, err := os.OpenFile(dir+"/gate", os.O_CREATE|os.O_RDWR, 0o600)
			ok(t, err)
			defer gate.Close()
			ok(t, syscall.Flock(int(gate.Fd()), syscall.LOCK_EX))
			h := w.start()
			h.waitOpen(dir + "/gate")
			leave(h)
			// 门锁一直被占用，也要及时退出。
			if code := h.wait(); code != 1 {
				t.Fatal(code)
			}
			w.clean(0)
		})
	}
}

func TestLeaseRechecksConnectionTypeBeforeReady(t *testing.T) {
	t.Parallel()
	bin := buildLease(t)
	refused := func(w *holdWorld) string {
		t.Helper()
		w.flag("flip")
		h := w.start()
		out, _ := io.ReadAll(h.out)
		if code := h.wait(); code == 0 || strings.Contains(string(out), `"ready"`) {
			t.Fatal(code, string(out))
		}
		return string(out)
	}
	w := newHoldWorld(t, bin)
	w.machines(machine{Name: "saved", ID: farCore, State: "connected", Target: "lab-host"})
	refused(w)
	if a, r := w.calls(); a+r != 0 || len(w.machines()) != 1 {
		t.Fatal("改动了外部连接", a, r)
	}
	// 受管临时连接被用户转为常驻：不交付，也不移除。
	w = newHoldWorld(t, bin)
	if out := refused(w); !strings.Contains(out, "连接记录尚未清除") {
		t.Fatal(out)
	}
	if a, r := w.calls(); a != 1 || r != 0 || len(w.machines()) != 1 || w.journals() != 1 {
		t.Fatal(a, r, w.machines())
	}
}

func TestUnusableStateNeverCreatesConnection(t *testing.T) {
	t.Parallel()
	bin := buildLease(t)
	for _, name := range []string{"in-use", "creating", "gate", "owned.json"} {
		w := newHoldWorld(t, bin)
		ok(t, os.MkdirAll(w.root+"/home/.local/state/outrider/routes/"+localCore+"/"+farCore+"/"+name, 0o700))
		h := w.start()
		out, _ := io.ReadAll(h.out)
		if code := h.wait(); code == 0 || !strings.Contains(string(out), "error") {
			t.Fatal(name, code, string(out))
		}
		if a, _ := w.calls(); a != 0 {
			t.Fatal(name, "本地状态不可用时仍建立了连接")
		}
	}
}

func TestLeaseWaitsForTheOriginalConnection(t *testing.T) {
	t.Parallel()
	w := newHoldWorld(t, buildLease(t))
	w.flag("connecting")
	h := w.start()
	waitFile(t, w.fake+"/seen-connecting")
	w.unflag("connecting")
	h.ready()
	h.stdin.Close()
	if code := h.wait(); code != 0 {
		t.Fatal(code)
	}
	w.clean(1)
}

func TestConcurrentHoldersShareAndLastOneReleases(t *testing.T) {
	t.Parallel()
	w := newHoldWorld(t, buildLease(t))
	var holders []*holder
	for range 6 {
		holders = append(holders, w.start())
	}
	name := holders[0].ready()["name"]
	for _, h := range holders[1:] {
		if got := h.ready()["name"]; got != name {
			t.Fatal(name, got)
		}
	}
	if code, v, out := w.run("routes", "recover", farCore); code != 0 || v["state"] != "in_use" {
		t.Fatal(code, out)
	}
	// 一个被强制结束，其余正常释放，最后一个负责移除。
	holders[0].cmd.Process.Kill()
	holders[0].wait()
	for i, h := range holders[1:] {
		if a, r := w.calls(); a != 1 || r != 0 || len(w.machines()) != 1 {
			t.Fatal("提前移除", i, a, r)
		}
		h.stdin.Close()
		if code := h.wait(); code != 0 {
			t.Fatal(i, code)
		}
	}
	w.clean(1)
}

func TestKilledHolderIsRecoverable(t *testing.T) {
	t.Parallel()
	w := newHoldWorld(t, buildLease(t))
	h := w.start()
	h.ready()
	h.cmd.Process.Kill()
	h.wait()
	if len(w.machines()) != 1 || w.journals() != 1 {
		t.Fatal("强制结束后应留下可核对的记录")
	}
	if code, v, out := w.run("routes", "list"); code != 0 || !slices.Contains(v["managed_core_ids"].([]any), any(farCore)) {
		t.Fatal(code, out)
	}
	// 下一位使用者接续原连接，不另建。
	next := w.start()
	next.ready()
	next.stdin.Close()
	if code := next.wait(); code != 0 {
		t.Fatal(code)
	}
	w.clean(1)
}

func TestCleanupFailureIsReportedOnce(t *testing.T) {
	t.Parallel()
	w := newHoldWorld(t, buildLease(t))
	w.flag("rm-fail")
	h := w.start()
	h.ready()
	h.stdin.Close()
	if code := h.wait(); code != 4 {
		t.Fatal(code)
	}
	if out, _ := io.ReadAll(h.out); !strings.Contains(string(out), farCore+"，勿重放原操作") {
		t.Fatal(string(out))
	}
	if a, r := w.calls(); a != 1 || r != 1 || w.journals() != 1 {
		t.Fatal(a, r, w.journals())
	}
	w.unflag("rm-fail")
	if code, v, out := w.run("routes", "recover", farCore); code != 0 || v["state"] != "removed" {
		t.Fatal(code, out)
	}
}

func TestLeaseBorrowsOnlyTheExactPermanentEntry(t *testing.T) {
	t.Parallel()
	bin := buildLease(t)
	session := "other"
	saved := machine{Name: "saved", ID: farCore, State: "connected", Target: "lab-host"}
	w := newHoldWorld(t, bin)
	w.machines(saved)
	h := w.start()
	if v := h.ready(); v["name"] != "saved" || v["temporary"] != false {
		t.Fatal(v)
	}
	h.stdin.Close()
	if code := h.wait(); code != 0 {
		t.Fatal(code)
	}
	if a, r := w.calls(); a != 0 || r != 0 || len(w.machines()) != 1 {
		t.Fatal("改动了借用的连接", a, r)
	}
	for name, change := range map[string]func(*machine){
		"外部临时连接":    func(m *machine) { m.Temporary = true },
		"别的 SSH 目标": func(m *machine) { m.Target = "alias" },
		"转发连接":      func(m *machine) { m.Via = true },
		"非默认会话":     func(m *machine) { m.Session = &session },
		"离线":        func(m *machine) { m.State = "offline" },
		"同目标不同身份":   func(m *machine) { m.ID = "cccccccccccccccc" },
	} {
		m := saved
		change(&m)
		w.machines(m)
		code, v, out := w.run("_lease", "lab")
		if a, r := w.calls(); code == 0 || v["error"] == nil || strings.Contains(out, "interrupted") || a != 0 || r != 0 {
			t.Fatal(name, code, out, a, r)
		}
	}
}

// 示例配置可以直接使用。
func TestLeaseWithExampleConfig(t *testing.T) {
	t.Parallel()
	w := newHoldWorld(t, buildLease(t))
	example, err := os.ReadFile("../../examples/hv.json")
	ok(t, err)
	w.config("hv.json", string(example))
	h := w.start()
	h.ready()
	h.stdin.Close()
	if code := h.wait(); code != 0 {
		t.Fatal(code)
	}
	w.clean(1)
}

// 台账路由的授权不能用于操作主机，登记指向本机时也不建立连接。
func TestLeaseNeedsItsOwnAuthorization(t *testing.T) {
	t.Parallel()
	w := newHoldWorld(t, buildLease(t))
	w.config("routes.json", `{"schema":1,"routes":{"ledger-only":{"core_id":"`+farCore+`","ssh_host":"lab-host","projects":["p1"]}}}`)
	w.config("hv.json", `{"schema":1,"routes":{"lab":{"kind":"core","core_id":"`+localCore+`","ssh_host":"lab-host"}}}`)
	for _, name := range []string{"ledger-only", "lab"} {
		if code, v, out := w.run("_lease", name); code != 1 || v["error"] == nil {
			t.Fatal(name, code, out)
		}
	}
	w.clean(0)
	if _, err := os.Stat(w.root + "/home/.local/state/outrider"); !os.IsNotExist(err) {
		t.Fatal("写入了状态目录")
	}
}
