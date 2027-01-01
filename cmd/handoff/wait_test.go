package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/hr"
	"github.com/ljh740/outrider/internal/testkit"
	"github.com/ljh740/outrider/internal/testutil"
)

// fakeTerminals 模拟 hc get 和 hc wait。终端状态来自 FAKE_HC/terminals/<地址>.json。
func fakeTerminals(dir string, args []string) (int, bool) {
	switch {
	case args[0] == "get":
		os.WriteFile(filepath.Join(dir, "got-"+args[1]), nil, 0o600)
		b, err := os.ReadFile(filepath.Join(dir, "terminals", args[1]+".json"))
		if err != nil {
			fmt.Println(`{"error":{"kind":"not_found"}}`)
			return 1, true
		}
		os.Stdout.Write(b)
		return 0, true
	case args[0] == "wait":
		limit, _ := strconv.Atoi(args[3])
		reason := "timeout"
		for end := time.Now().Add(time.Duration(limit) * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(dir, "message-"+args[1])); err == nil {
				reason = "message"
				break
			}
		}
		fmt.Printf("{\"ended\":false,\"reason\":%q}\n", reason)
		return 0, true
	}
	return 0, false
}

// fakeClient 充当 agent 客户端：按 stdin 的指令启动命令。与真实客户端一样，每条命令另起会话。
func fakeClient() int {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var c struct {
			Argv []string `json:"argv"`
			Out  string   `json:"out"`
		}
		if json.Unmarshal(in.Bytes(), &c) != nil {
			return 1
		}
		cmd := exec.Command(c.Argv[0], c.Argv[1:]...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		f, err := os.Create(c.Out)
		if err != nil {
			return 1
		}
		cmd.Stdout, cmd.Stderr = f, f
		if err := cmd.Start(); err != nil {
			return 1
		}
		fmt.Println(cmd.Process.Pid)
		go func() { cmd.Wait(); fmt.Fprintf(f, "\nexit=%d\n", cmd.ProcessState.ExitCode()); f.Close() }()
	}
	return 0
}

type agentWorld struct {
	*world
	repo   string
	client *exec.Cmd
	send   *json.Encoder
	pids   *bufio.Scanner
	n      int
}

func newAgentWorld(t *testing.T) *agentWorld {
	w := &agentWorld{world: newWorld(t, buildHandoff(t))}
	w.repo = w.root + "/repo"
	check(t, os.MkdirAll(w.fake+"/terminals", 0o700))
	check(t, exec.Command("git", "init", "-q", w.repo).Run())
	self, err := os.Executable()
	check(t, err)
	check(t, os.Symlink(self, w.root+"/bin/agent-client"))
	w.start()
	w.terminal("t2", map[string]any{"foreground": map[string]any{"pid": 99999999}, "created_ms": 2000})
	if out := w.must("t1", `{"schema":1,"kind":"handoff","title":"`+testutil.Secret+`","request":"`+testutil.Secret+`","recipient":{"terminal":"t2"},"source_kind":"user_direct","task_id":"T1","event_id":"c1"}`, "create", "--input-file", "-"); out["receipt"] == nil {
		t.Fatal(out)
	}
	return w
}

func (w *agentWorld) start() {
	w.t.Helper()
	w.client = exec.Command(w.root + "/bin/agent-client")
	w.client.Env, w.client.Dir = w.env, w.repo
	in, err := w.client.StdinPipe()
	check(w.t, err)
	out, err := w.client.StdoutPipe()
	check(w.t, err)
	check(w.t, w.client.Start())
	w.send, w.pids = json.NewEncoder(in), bufio.NewScanner(out)
	client := w.client
	w.t.Cleanup(func() { in.Close(); client.Process.Kill(); client.Wait() })
	w.terminal("t1", nil)
}

// terminal 写入终端状态。t1 的客户端就是 fakeClient。
func (w *agentWorld) terminal(name string, change map[string]any) {
	w.t.Helper()
	v := map[string]any{"address": name, "state": "live", "created_ms": 1000, "status_ms": time.Now().UnixMilli(), "turn": 7,
		"status": map[string]any{"app": "codex", "state": "working", "msg": testutil.Secret}, "foreground": map[string]any{"pid": w.client.Process.Pid}}
	for k, x := range change {
		v[k] = x
	}
	check(w.t, testkit.Herdr("hc get", v))
	b, _ := json.Marshal(v)
	check(w.t, os.WriteFile(w.fake+"/terminals/."+name, b, 0o600))
	check(w.t, os.Rename(w.fake+"/terminals/."+name, w.fake+"/terminals/"+name+".json"))
}

// spawn 由客户端执行命令，返回进程编号和输出文件。
func (w *agentWorld) spawn(argv ...string) (int, string) {
	w.t.Helper()
	w.n++
	out := fmt.Sprintf("%s/out-%d", w.root, w.n)
	check(w.t, w.send.Encode(map[string]any{"argv": argv, "out": out}))
	if !w.pids.Scan() {
		w.t.Fatal("客户端退出")
	}
	pid, _ := strconv.Atoi(w.pids.Text())
	w.t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL) })
	return pid, out
}

func (w *agentWorld) run(terminal, stdin string, args ...string) (int, map[string]any, string) {
	w.t.Helper()
	c := exec.Command(w.bin, args...)
	c.Dir, c.Stdin = w.repo, strings.NewReader(stdin)
	c.Env = append(slices.Clone(w.env), "HC_TERMINAL_ID="+terminal)
	out, _ := c.Output()
	var v map[string]any
	json.Unmarshal(out, &v)
	return c.ProcessState.ExitCode(), v, string(out)
}

func (w *agentWorld) must(terminal, stdin string, args ...string) map[string]any {
	w.t.Helper()
	code, v, raw := w.run(terminal, stdin, args...)
	if code != 0 {
		w.t.Fatal(args, code, raw)
	}
	return v
}

func (w *agentWorld) output(file, want string) string {
	w.t.Helper()
	var b []byte
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if b, _ = os.ReadFile(file); strings.Contains(string(b), want) {
			return string(b)
		}
	}
	w.t.Fatalf("没有等到 %q：%s", want, b)
	return ""
}

// 真实的等待进程：hr 能认出 Codex 正在等待，有消息或收到终止信号时等待返回，并可续等。
func TestYieldingWait(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t)
	waiting := func(want bool) {
		t.Helper()
		for end := time.Now().Add(15 * time.Second); hr.HoldsWait(w.client.Process.Pid) != want; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("应为 %v", want)
			}
		}
	}
	waiting(false)
	_, out := w.spawn("/bin/sh", "-c", `"$0" wait T1 --yield --max-wait 120; echo "code=$?"`, w.bin)
	waiting(true)
	check(t, os.WriteFile(w.fake+"/message-t1", nil, 0o600))
	text := w.output(out, "exit=")
	if !strings.Contains(text, "code=16") || !strings.Contains(text, `"message_pending": true`) || !strings.Contains(text, `"--yield"`) || strings.Contains(text, testutil.Secret) {
		t.Fatal(text)
	}
	waiting(false)

	// 不加 --yield 时消息不打断等待，终止信号仍正常返回。
	w.unflag("got-t2")
	pid, out := w.spawn(w.bin, "wait", "T1", "--max-wait", "120")
	waiting(true)
	waitFile(t, w.fake+"/got-t2") // 接管信号之后才会查看对方终端
	syscall.Kill(pid, syscall.SIGTERM)
	if text := w.output(out, "exit="); !strings.Contains(text, "exit=16") || strings.Contains(text, "message_pending") {
		t.Fatal(text)
	}
}
