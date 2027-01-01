package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/ljh740/outrider/internal/testutil"
)

// 真实进程：Codex 共用后台进程执行的命令带着别的会话的终端身份，写入和 --self 查询都应拒绝。
// 父进程已退出的后台 shell 同样不在终端的进程树中，但不能误伤。
func TestCommandsFromSharedCodexProcessAreRefused(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t)
	w.terminal("t1", map[string]any{"pid": w.client.Process.Pid})
	event := w.root + "/event.json"
	check(t, os.WriteFile(event, []byte(`{"schema":1,"kind":"note","event_id":"e1","body":"x"}`), 0o600))
	create := w.root + "/create.json"
	check(t, os.WriteFile(create, []byte(`{"schema":1,"kind":"handoff","title":"x","request":"x","recipient":{"terminal":"t2"},"source_kind":"user_direct","task_id":"T2","event_id":"c2"}`), 0o600))

	real := *w
	self, err := os.Executable()
	check(t, err)
	check(t, os.Symlink(self, w.root+"/bin/codex"))
	shared := exec.Command(w.root+"/bin/codex", "app-server", "--listen", "unix://", "--managed-daemon")
	shared.Env, shared.Dir = w.env, w.repo
	in, err := shared.StdinPipe()
	check(t, err)
	out, err := shared.StdoutPipe()
	check(t, err)
	check(t, shared.Start())
	t.Cleanup(func() { in.Close(); shared.Process.Kill(); shared.Wait() })
	w.send, w.pids = json.NewEncoder(in), bufio.NewScanner(out)

	before := w.must("t1", "", "show", "T1")
	for _, args := range [][]string{
		{"identity"}, {"append", "T1", "--input-file", event}, {"create", "--input-file", create},
		{"inbox", "--self"}, {"outbox", "--self", "--open"}, {"wait", "T1", "--self", "--max-wait", "1"},
	} {
		_, file := w.spawn(append([]string{w.bin}, args...)...)
		text := w.output(file, "exit=")
		if !strings.Contains(text, "exit=6") || !strings.Contains(text, `"identity_mismatch"`) || !strings.Contains(text, "codex --no-daemon") || strings.Contains(text, testutil.Secret) {
			t.Fatal(args, text)
		}
	}
	after := w.must("t1", "", "show", "T1")
	if a, b := jsonText(t, before["task"]), jsonText(t, after["task"]); a != b {
		t.Fatal(a, b)
	}
	if code, _, raw := w.run("t1", "", "show", "T2"); code == 0 {
		t.Fatal(raw)
	}
	// 不涉及本终端身份的用法照常：只读查询、明确写出的未核实身份
	for _, args := range [][]string{{"show", "T1"}, {"identity", "--actor", "script"}, {"identity", "--terminal", "t2"}} {
		if _, file := w.spawn(append([]string{w.bin}, args...)...); !strings.Contains(w.output(file, "exit="), "exit=0") {
			t.Fatal(args)
		}
	}

	// 由终端启动，以及脱离终端的后台 shell
	if _, file := real.spawn(w.bin, "inbox", "--self"); !strings.Contains(real.output(file, "exit="), "exit=0") {
		t.Fatal("正常会话被拒绝")
	}
	_, file := real.spawn("/bin/sh", "-c", `( sleep 1; "$0" append T1 --input-file "$1"; echo "detached=$?" ) & exit 0`, w.bin, event)
	if text := real.output(file, "detached="); !strings.Contains(text, "detached=0") {
		t.Fatal(text)
	}
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	check(t, err)
	return string(b)
}
