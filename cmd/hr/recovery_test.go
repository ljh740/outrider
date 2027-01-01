package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ljh740/outrider/internal/testkit"
)

// 会话恢复。客户端在真实伪终端中启动，由它的 SessionStart hook 登记。
// 恢复时终端的根进程换了，命令由新的根进程直接启动。
type resumes struct {
	*world
	terminal string
	step     []string // 恢复脚本实际执行的命令，不含最后的 startup 或 clear
}

func newResumes(t *testing.T) *resumes {
	t.Helper()
	w := newWorld(t)
	r := &resumes{world: w, terminal: "t1"}
	w.write("server", obj{"core": obj{"id": "c"}})
	w.link("claude", "codex", "root")
	line := regexp.MustCompile(`(?m)^\s+(\S.*) "\$mode"$`).FindStringSubmatch(w.expect(0, "shell-init", "zsh").out)
	if line == nil {
		t.Fatal("恢复脚本中没有命令")
	}
	r.step = strings.Fields(line[1])
	return r
}

// at 让 t1 的根进程是 pid。
func (r *resumes) at(terminal string, pid any, more obj) {
	v := obj{"address": terminal, "state": "live", "created_ms": 123, "pid": pid, "keep": true, "cwd": r.repo, "foreground": obj{"cwd": r.repo}}
	for k, x := range more {
		v[k] = x
	}
	r.write(terminal, v)
}

func (r *resumes) saved(terminal string) string {
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(`["c", "`+terminal+`", 123]`)))
	return r.home + "/.local/state/herdr-roles/resume/" + terminal + "-" + sum[:24] + ".json"
}

// talk 在 Codex 或 Claude 的历史中放一段对话。
func (r *resumes) talk(kind, sid string) {
	r.t.Helper()
	if kind == "claude" {
		r.put(r.home+"/.claude/projects/"+regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(r.repo, "-")+"/"+sid+".jsonl", "{}\n")
		return
	}
	file := r.home + "/.codex/state_5.sqlite"
	r.history(file, "CREATE TABLE IF NOT EXISTS threads(id TEXT,cwd TEXT,rollout_path TEXT,archived INT,source TEXT)", "INSERT INTO threads VALUES(?,?,?,0,'cli')", sid, r.repo, r.put(r.home+"/rollout", "x"))
}

// session 在伪终端中启动客户端，由它的 hook 登记，随后强制结束，就像机器重启。
func (r *resumes) session(terminal, kind, sid string, env []string, argv ...string) {
	r.t.Helper()
	os.Remove(r.dir + "/" + kind + ".s")
	tty := testkit.OpenTTY(r.t, 80, 24, r.repo, append(r.env[:len(r.env):len(r.env)], env...), append([]string{r.bin + "/" + kind}, argv...)...)
	r.until(kind+" 启动", func() bool { return exists(r.dir + "/" + kind + ".s") })
	r.at(terminal, tty.PID, obj{"argv": append([]string{kind}, argv...)})
	a := r.ask(kind, order{Args: []string{r.bin + "/hr", "hook", kind}, Env: append(append(r.env[:len(r.env):len(r.env)], "HC_TERMINAL_ID="+terminal), env...), Dir: r.repo,
		In: string(encode(obj{"hook_event_name": "SessionStart", "session_id": sid, "cwd": r.repo}))})
	// 只有故意给出不可用的路径时才有提示。
	bad := slices.ContainsFunc(env, func(v string) bool { return strings.HasPrefix(v, "CLAUDE_CONFIG_DIR=") })
	if a.Code != 0 || !bad && a.Out != "" || bad && !strings.Contains(a.Out, "CLAUDE_CONFIG_DIR") {
		r.t.Fatal(a)
	}
	if len(env) == 0 && !exists(r.saved(terminal)) {
		found, _ := filepath.Glob(filepath.Dir(r.saved(terminal)) + "/*")
		r.t.Fatal("没有登记 ", a.Err, found)
	}
	tty.Signal(syscall.SIGKILL)
	tty.Finish(128 + 9)
}

// restart 由新的根进程依次执行恢复的各步，返回退出码和输出。启动的客户端立即正常结束。
func (r *resumes) restart(env []string, modes ...string) (code int, text string) {
	r.t.Helper()
	os.Remove(r.dir + "/started")
	r.at(r.terminal, "shell", nil)
	c, out, errs := r.command(r.home, "", append([]string{"HC_TERMINAL_ID=" + r.terminal, "ONCE=1"}, env...), append(append([]string{r.bin + "/root"}, r.step...), append([]string{"--"}, modes...)...)...)
	c.Run()
	return c.ProcessState.ExitCode(), out.String() + errs.String()
}

// resumed 要求恢复时启动了这样的客户端。
func (r *resumes) resumed(env []string, kind string, argv ...string) {
	r.t.Helper()
	code, _ := r.restart(env, "startup")
	same(r.t, []any{code, r.started()}, []any{0, line(append([]string{kind, r.repo}, argv...)...)})
}

// keeps 要求不启动任何客户端，并原样保留记录。
func (r *resumes) keeps(why string, env ...string) {
	r.t.Helper()
	before := r.slurp(r.saved(r.terminal))
	code, text := r.restart(env, "startup")
	contains(r.t, text, why)
	if code == 0 && why != "" || r.started() != "" {
		r.t.Fatal(code, r.started())
	}
	same(r.t, r.slurp(r.saved(r.terminal)), before)
	r.restart(env, "clear")
	same(r.t, r.slurp(r.saved(r.terminal)), before)
}

// started 是最近一次启动的客户端：名称、目录和参数。
func (w *world) started() string { return strings.TrimSpace(w.text("started")) }

func line(v ...string) string { return strings.TrimSpace(string(encode(v))) }

func (r *resumes) record(terminal string) (v obj) {
	r.t.Helper()
	check(r.t, json.Unmarshal([]byte(r.slurp(r.saved(terminal))), &v))
	return v
}

func (r *resumes) edit(change func(v obj)) {
	r.t.Helper()
	v := r.record(r.terminal)
	change(v)
	check(r.t, os.WriteFile(r.saved(r.terminal), encode(v), 0o600))
}

func TestEachTerminalKeepsItsOwnSession(t *testing.T) {
	r := newResumes(t)
	r.talk("codex", session)
	r.talk("codex", another)
	r.session("t1", "codex", session, nil)
	r.session("t2", "codex", another, nil)
	same(t, []any{r.record("t1")["sid"], r.record("t2")["sid"], mode(t, r.saved("t1")).String()}, []any{session, another, "-rw-------"})
	lacks(t, r.slurp(r.saved("t1")), "token")
	// 同一段对话转移到另一个终端时，只保留最后一次登记。
	r.session("t2", "codex", session, nil)
	if exists(r.saved("t1")) {
		t.Fatal("没有转移")
	}
	r.terminal = "t2"
	r.resumed(nil, "codex", "resume", session)
}

func TestCodexKeepsItsFlagsAcrossRestarts(t *testing.T) {
	r := newResumes(t)
	r.talk("codex", session)
	r.session("t1", "codex", session, nil, "--no-daemon", "-m", "alpha", "-c", `model_reasoning_effort="high"`, "untrusted prompt")
	argv := []string{"--model", "alpha", "-c", `model_reasoning_effort="high"`, "--no-daemon", "resume", session}
	// 旧会话恢复后可能没有新的 SessionStart，因此记录改绑到本次进程，可以一再恢复。
	for range 2 {
		r.resumed(nil, "codex", argv...)
		lacks(t, r.slurp(r.saved("t1")), "untrusted")
	}
	// 客户端正常结束后，由同一个根进程清除记录，不再恢复。
	if code, text := r.restart(nil, "startup", "clear"); code != 0 || exists(r.saved("t1")) {
		t.Fatal(code, text)
	}
	if code, _ := r.restart(nil, "startup"); code != 0 || r.started() != "" {
		t.Fatal("又恢复了一次", r.started())
	}
}

// 登记时终端可能只看到 zsh。启动参数由恢复脚本经环境变量传来，只用于同一种客户端。
func TestFlagsArriveThroughTheEnvironment(t *testing.T) {
	r := newResumes(t)
	r.talk("codex", session)
	r.talk("claude", session)
	env := []string{"HR_RECOVERY_CLI=codex", "HR_RECOVERY_NO_DAEMON=1", "HR_RECOVERY_MODEL=beta", "HR_RECOVERY_EFFORT=low"}
	r.session("t1", "codex", session, env)
	r.resumed(nil, "codex", "--model", "beta", "-c", `model_reasoning_effort="low"`, "--no-daemon", "resume", session)
	r.session("t1", "claude", session, env)
	r.resumed(nil, "claude", "--resume", session)
	r.session("t1", "codex", session, nil, "--", "--no-daemon")
	r.resumed(nil, "codex", "resume", session)
	// 非交互运行不登记。
	r.restart(nil, "startup", "clear")
	r.session("t1", "codex", session, []string{"HR_RECOVERY_NONINTERACTIVE=codex"})
	if exists(r.saved("t1")) {
		t.Fatal("登记了非交互会话")
	}
}

func TestClaudeKeepsItsProfile(t *testing.T) {
	r := newResumes(t)
	r.talk("claude", session)
	profile := r.put(r.home+"/.claude/profiles/example.json", "{}")
	r.session("t1", "claude", session, nil, "--dangerously-skip-permissions", "--model", "writer", "--settings", profile, "untrusted prompt")
	r.resumed(nil, "claude", "--settings", profile, "--model", "writer", "--resume", session)
	// Claude 会重新触发 SessionStart，启动后不留旧记录。
	if exists(r.saved("t1")) {
		t.Fatal("没有清除")
	}
	// 其他位置的配置文件不沿用，也不登记。
	r.link("x")
	other := r.put(r.home+"/other.json", "{}")
	os.Remove(r.dir + "/claude.s")
	tty := testkit.OpenTTY(t, 80, 24, r.repo, r.env, r.bin+"/claude", "--settings", other)
	r.until("启动", func() bool { return exists(r.dir + "/claude.s") })
	r.at("t1", tty.PID, obj{"argv": []string{"claude", "--settings", other}})
	a := r.ask("claude", order{Args: []string{r.bin + "/hr", "hook", "claude"}, Env: append(r.env[:len(r.env):len(r.env)], "HC_TERMINAL_ID=t1"), In: string(encode(obj{"session_id": session, "cwd": r.repo}))})
	if a.Code != 0 || a.Err == "" || exists(r.saved("t1")) {
		t.Fatal(a)
	}
	tty.Signal(syscall.SIGTERM)
	tty.Finish(128 + 15)
}

// 记录只是线索。对话已归档、记录被改过或不是本终端的，都不启动。
func TestSavedTextIsNeverExecuted(t *testing.T) {
	r := newResumes(t)
	r.talk("codex", session)
	r.session("t1", "codex", session, nil)
	good := r.slurp(r.saved("t1"))
	for _, bad := range []obj{{"sid": "--last"}, {"sid": "../fake"}, {"kind": "sh"}, {"flags": obj{"model": "--foo"}}, {"flags": obj{"model": "a b"}}, {"flags": obj{"settings": "/etc/passwd"}},
		{"flags": obj{"effort": "x y"}}, {"cwd": "relative"}, {"cwd": r.home + "/gone"}, {"binding": []any{"other", "t1", 123}}} {
		r.edit(func(v obj) {
			for k, x := range bad {
				v[k] = x
			}
		})
		r.keeps(" ")
		check(t, os.WriteFile(r.saved("t1"), []byte(good), 0o600))
	}
	check(t, os.Chmod(r.saved("t1"), 0o644))
	r.keeps(" ")
	check(t, os.Chmod(r.saved("t1"), 0o600))
	r.history(r.home+"/.codex/state_5.sqlite", "UPDATE threads SET archived=1", "")
	r.keeps(" ")
	r.history(r.home+"/.codex/state_5.sqlite", "UPDATE threads SET archived=0", "")
	r.resumed(nil, "codex", "resume", session)
}

func TestResumeWaitsForAUsableClient(t *testing.T) {
	r := newResumes(t)
	r.talk("codex", session)
	r.talk("claude", session)
	r.session("t1", "codex", session, nil, "--no-daemon")
	// 降级后的 Codex 不认识 --no-daemon：不启动、不去掉参数。再升级后正常恢复。
	r.put(r.dir+"/old-codex", "")
	r.keeps("不支持 --no-daemon")
	check(t, os.Remove(r.dir+"/old-codex"))
	r.resumed(nil, "codex", "--no-daemon", "resume", session)
	for _, kind := range []string{"codex", "claude"} {
		r.session("t1", kind, session, nil)
		real := r.bin + "/" + kind
		check(t, os.Remove(real))
		r.keeps("PATH 中没有 " + kind)
		// 有执行权限但解释器不存在，真实 exec 会失败，记录还原。
		check(t, os.WriteFile(real, []byte("#!/missing/interpreter\n"), 0o755))
		r.keeps(" ")
		check(t, os.Remove(real))
		// 不在 PATH 中时，用注册表指定的客户端。写法不对时不猜测。
		usual := r.home + "/.local/bin/" + kind
		check(t, os.MkdirAll(r.home+"/.local/bin", 0o755))
		self, err := os.Executable()
		check(t, err)
		check(t, os.Symlink(self, usual))
		r.keeps("PATH 中没有 " + kind)
		for _, bad := range []string{`{"clients": {"` + kind + `": "~/missing"}}`, `{"clients": {"` + kind + `": "` + kind + `"}}`, `{"clients": []}`, "{", "[]"} {
			r.put(r.registryFile(), bad)
			r.keeps(" ")
		}
		r.put(r.registryFile(), `{"clients": {"`+kind+`": "~/.local/bin/`+kind+`"}}`)
		how := map[string]string{"codex": "resume", "claude": "--resume"}[kind]
		r.resumed(nil, kind, how, session)
		check(t, os.Remove(r.registryFile()))
		r.link(kind)
	}
}

func TestOnlyTheRootShellResumes(t *testing.T) {
	r := newResumes(t)
	r.talk("codex", session)
	r.session("t1", "codex", session, nil)
	// 子 shell 和旁路执行不拥有原终端。
	r.at("t1", os.Getpid()+100000, nil)
	before := r.slurp(r.saved("t1"))
	c, out, errs := r.command(r.home, "", []string{"HC_TERMINAL_ID=t1", "ONCE=1"}, append(append([]string{}, r.step...), "startup")...)
	if err := c.Run(); err != nil || r.slurp(r.saved("t1")) != before {
		t.Fatal(err, out, errs)
	}
	// 原来的客户端还在运行时不再启动一份。
	live := r.start("codex")
	r.edit(func(v obj) { v["pid"] = live.pid })
	r.keeps("仍在运行")
	// 机器重启后进程号可能重复，按启动编号区分。
	r.edit(func(v obj) { v["boot"] = "before" })
	r.resumed(nil, "codex", "resume", session)
	// 停用之后不恢复。
	r.session("t1", "codex", session, nil)
	r.put(r.home+"/.local/state/herdr-roles/resume/disabled", "")
	r.keeps("")
}

func TestForgetAndStatus(t *testing.T) {
	r := newResumes(t)
	r.talk("codex", session)
	r.talk("codex", another)
	r.session("t1", "codex", session, nil)
	r.session("t2", "codex", another, nil)
	r.write("t3", obj{"address": "t3", "created_ms": 5, "keep": false, "status": obj{"app": "demo", "state": "idle"}})
	status := func() (out []string) {
		t.Helper()
		// 调用者的 PATH 可能与终端不同，不因此误报。
		res := r.run(r.home, "", []string{"PATH=" + r.bin + "/hc-only:/usr/bin:/bin"}, r.bin+"/hr", "recovery", "--json")
		for _, row := range res.rows {
			out = append(out, pick(row.(obj), "terminal", "status", "agent", "session"))
		}
		if res.code != 0 {
			t.Fatal(res.text())
		}
		return out
	}
	check(t, os.MkdirAll(r.home+"/.local/bin", 0o755))
	self, err := os.Executable()
	check(t, err)
	check(t, os.Symlink(self, r.home+"/.local/bin/hc"))
	same(t, status(), []string{"t1 已登记 codex " + session[:8], "t2 已登记 codex " + another[:8], "t3 未启用 keep  "})
	contains(t, r.expect(0, "recovery").out, "已登记")
	r.expect(2, "recovery", "--wrong")
	if res := r.run(r.home, "", []string{"HC_TERMINAL_ID=t1"}, r.bin+"/hr", "recovery", "--forget"); res.code != 0 {
		t.Fatal(res.text())
	}
	same(t, []any{exists(r.saved("t1")), exists(r.saved("t2")), exists(r.home + "/.codex/state_5.sqlite")}, []any{false, true, true})
}

// 与恢复无关的位置不可用时，仍登记新的对话，否则以后会恢复到旧对话。
func TestUnusableLocationStillRecordsTheSession(t *testing.T) {
	r := newResumes(t)
	r.session("t1", "codex", session, nil)
	r.session("t1", "codex", another, []string{"CLAUDE_CONFIG_DIR=" + r.home + "/none/.."})
	same(t, r.record("t1")["sid"], another)
}
