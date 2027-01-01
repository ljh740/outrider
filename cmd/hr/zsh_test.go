package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/ljh740/outrider/internal/testkit"
)

// 恢复脚本在真实 zsh 中的行为。
func newZsh(t *testing.T) (*resumes, string) {
	t.Helper()
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("需要 zsh")
	}
	r := newResumes(t)
	r.put(r.home+"/init.zsh", r.expect(0, "shell-init", "zsh").out)
	return r, zsh
}

func TestShellScriptKeepsTheUsersStartupRunning(t *testing.T) {
	r, zsh := newZsh(t)
	lacks(t, r.slurp(r.home+"/init.zsh"), "@HR@")
	for _, load := range []string{`eval "$(<~/init.zsh)"`, "source ~/init.zsh"} {
		r.put(r.home+"/.zshrc", load+"\nprint -r -- \"AFTER ${precmd_functions}|${preexec_functions}|${OSC7577_TOKEN-unset}\"\n")
		for terminal, hooked := range map[string]bool{"": false, "bad/1": false, "t2": true} {
			env := []string{"OSC7577_TOKEN=" + strings.Repeat("x", 32)}
			if terminal != "" {
				env = append(env, "HC_TERMINAL_ID="+terminal)
			}
			out := r.run(r.home, "", env, zsh, "-d", "-ic", "true")
			contains(t, out.out, "AFTER")
			// 客户端不能再向 Core 自行登记，否则会重复恢复。
			same(t, []any{load, terminal, strings.Contains(out.out, "_herdr_recovery_prompt"), strings.Contains(out.out, "|unset")}, []any{load, terminal, hooked, hooked})
		}
	}
}

func TestShellRemembersFlags(t *testing.T) {
	r, zsh := newZsh(t)
	script := strings.ReplaceAll(r.slurp(r.home+"/init.zsh"), "add-zsh-hook p", ": p")
	var want []string
	for _, c := range []struct{ typed, want string }{
		{"codex --no-daemon -m a", "codex|a||1|"}, {"codex -m a", "codex|a|||"}, {"codex -- --no-daemon", "codex||||"}, {"codex -m --no-daemon", "codex|--no-daemon|||"},
		{"claude --no-daemon", "claude||||"}, {"codex -c model_reasoning_effort=high", "codex||high||"}, {"codex exec hello", "codex||||codex"}, {"claude -p hi", "claude||||claude"}, {"ls -m x", "||||"}} {
		script += "\n_herdr_recovery_flags x x '" + c.typed + "'\n" + `print -r -- "${HR_RECOVERY_CLI-}|${HR_RECOVERY_MODEL-}|${HR_RECOVERY_EFFORT-}|${HR_RECOVERY_NO_DAEMON-}|${HR_RECOVERY_NONINTERACTIVE-}"` +
			"\n_herdr_recovery_prompt\n" + `print -r -- "left=${HR_RECOVERY_CLI-}${HR_RECOVERY_MODEL-}${HR_RECOVERY_NO_DAEMON-}"`
		want = append(want, c.want, "left=")
	}
	same(t, strings.Fields(r.run(r.home, "", []string{"HC_TERMINAL_ID=t1"}, zsh, "-f", "-i", "-c", script).out), want)
}

// 一个终端从输入命令、机器重启、自动继续到正常退出的全过程。
func TestTerminalResumesAfterRestart(t *testing.T) {
	r, zsh := newZsh(t)
	r.talk("codex", session)
	r.put(r.home+"/.zshrc", "PS1='ready> '\nexport SHELL_PID=$$\ncd ~/repo\nsource ~/init.zsh\n")
	r.at("t1", "shell", nil)
	open := func() *testkit.TTY {
		os.Remove(r.dir + "/codex.s")
		os.Remove(r.dir + "/started")
		return testkit.OpenTTY(t, 80, 24, r.home, append(r.env[:len(r.env):len(r.env)], "HC_TERMINAL_ID=t1", "TERM=dumb"), zsh, "-d", "-i")
	}
	prompt := func(tty *testkit.TTY) {
		t.Helper()
		tty.Until("提示符", func() bool { return strings.Contains(tty.Output(), "ready> ") })
	}
	serving := func() { t.Helper(); r.until("客户端启动", func() bool { return exists(r.dir + "/codex.s") }) }

	tty := open()
	prompt(tty)
	tty.Send("codex --no-daemon -m alpha\n")
	serving()
	same(t, r.started(), line("codex", r.repo, "--no-daemon", "-m", "alpha"))
	if a := r.ask("codex", order{Args: []string{r.bin + "/hr", "hook", "codex"}, In: string(encode(obj{"hook_event_name": "SessionStart", "session_id": session, "cwd": r.repo}))}); a.Code != 0 || a.Err != "" {
		t.Fatal(a)
	}
	// 终端被强制结束，再以相同的编号打开。
	tty.Signal(syscall.SIGKILL)
	r.send("codex", order{})
	tty.Finish(128 + 9)
	for range 2 { // 恢复之后再重启一次，仍能继续
		tty = open()
		serving()
		same(t, r.started(), line("codex", r.repo, "--model", "alpha", "--no-daemon", "resume", session))
		tty.Signal(syscall.SIGKILL)
		r.send("codex", order{})
		tty.Finish(128 + 9)
	}
	tty = open()
	serving()
	r.send("codex", order{}) // 用户正常退出
	prompt(tty)
	if exists(r.saved("t1")) {
		t.Fatal("正常退出后仍留有记录")
	}
	tty.Send("exit\n")
	tty.Finish(0)
	tty = open()
	prompt(tty)
	same(t, r.started(), "")
	tty.Send("exit\n")
	tty.Finish(0)
	// 工具已卸载时，已有的启动文件不报错。
	r.put(r.saved("t1"), "{}")
	check(t, os.Remove(r.bin+"/hr"))
	tty = open()
	prompt(tty)
	tty.Send("exit\n")
	out := tty.Finish(0)
	lacks(t, out, "no such file")
	lacks(t, out, "not found")
}
