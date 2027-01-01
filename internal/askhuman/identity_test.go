package askhuman

import (
	"os"
	"strings"
	"testing"
)

// 来源文本写出可读位置、注册名和真实 ID。调用方给的标签不冒充注册名。
func TestSourceShowsLocationAndRegisteredName(t *testing.T) {
	for _, name := range []any{"demo-report", nil} {
		te := hcEnv(t, "claude-code", 4242)
		te.runner.fn = func(Cmd) (Result, error) {
			v := hcTerminalJSON("claude-code", 4242)
			v["name"] = name
			return jsonResult(v), nil
		}
		src := te.Identity("my_label")
		text, agent := FormatSource(src), "Agent：claude / 未命名"
		if name != nil {
			agent = "Agent：claude / demo-report"
		} else if !strings.Contains(string(marshal(src)), `"agent_name":null`) {
			t.Fatal("没有注册名时应明确写出 null")
		}
		for _, want := range []string{"my_label @ h", "位置：Demo / 3", agent, "Herdr ID：sp1/tb1/t1d"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%q 缺少 %q", text, want)
			}
		}
	}
}

// Codex 只向 MCP 传递列出的变量，少了身份或状态目录就无法注册，或读错配置。
func TestCodexEnvironmentListIsComplete(t *testing.T) {
	doc, err := os.ReadFile("../../docs/ask-human.md")
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(doc), "env_vars = [")
	list, _, _ = strings.Cut(list, "]")
	for _, name := range []string{"HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HANDOFF_STATE_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME",
		"ASK_HUMAN_RUNTIME", "ASK_HUMAN_TELEGRAM_CONFIG_DIR", "ASK_HUMAN_API_URL"} {
		if !strings.Contains(list, `"`+name+`"`) {
			t.Error("docs/ask-human.md 的 env_vars 缺少", name)
		}
	}
}

// 没有终端身份时不查询其他会话。查询失败时只保留继承的地址并写明未核实。
func TestUnverifiedIdentityNeverBorrowsAnotherSession(t *testing.T) {
	te := hcEnv(t, "claude-code", 4242)
	delete(te.vars, "HC_TERMINAL_ID")
	if src := te.Identity(""); src.Herdr != nil || src.HerdrLocation != "" || len(te.runner.calls) != 0 {
		t.Fatalf("%+v", src)
	}
	te = hcEnv(t, "claude-code", 4242)
	te.runner.fn = func(Cmd) (Result, error) { return Result{}, errTimeout }
	src := te.Identity("")
	if *src.Herdr != "-/-/t1d" || src.HerdrLocation != "" || !strings.Contains(FormatSource(src), "未核实") {
		t.Fatalf("%+v", src)
	}
}

func hcTerminalJSON(app string, pid int) map[string]any {
	name := app
	if app == "claude-code" {
		name = "claude.exe" // Core 报告的是可执行文件名
	}
	return map[string]any{"address": "t1d", "state": "live", "created_ms": 17, "name": nil,
		"foreground": map[string]any{"pid": pid, "name": name, "argv": []any{name}, "cwd": "/work"},
		"labels":     map[string]any{"herdr.space": "sp1", "herdr.tab": "tb1", "where": "Demo / 3"},
		"status":     map[string]any{"app": app, "state": "idle"}}
}

// hcShellJSON 是客户端刚启动时的响应：状态已更新，前台程序仍是同为祖先的外层 shell。
func hcShellJSON(app string) map[string]any {
	v := hcTerminalJSON(app, 77)
	v["foreground"] = map[string]any{"pid": 77, "name": "zsh", "cwd": "/work",
		"argv": []any{"/bin/zsh", "-lic", `"$@"; exec "$0" -li`, "/bin/zsh", hcKinds[app]}}
	return v
}

func TestHCForegroundMustBeTheClient(t *testing.T) {
	for _, c := range []struct {
		app, name string
		argv      []any
		ok        bool
	}{
		{"claude-code", "claude", []any{"claude"}, true},
		{"claude-code", "claude.exe", []any{"claude", "--model", "opus"}, true},
		{"claude-code", "2.1.0", []any{"/opt/claude/claude"}, true}, // 原生安装的文件名是版本号
		{"codex", "codex", []any{"codex"}, true},
		{"codex", "node", []any{"node", "/usr/local/bin/codex"}, true}, // npm 安装由 node 启动
		{"devin", "devin", []any{"devin"}, true},
		{"claude-code", "zsh", []any{"-zsh"}, false},
		{"codex", "zsh", []any{"/bin/zsh", "-lic", "codex"}, false},
		{"claude-code", "zsh", []any{"/bin/zsh", "/opt/tools/claude"}, false}, // 包装脚本，真正的客户端是它的子进程
		{"claude-code", "sh", []any{"/bin/sh", "/opt/tools/claude"}, false},
		{"codex", "node", []any{"node", "/opt/tools/other"}, false},
		{"codex", "claude.exe", []any{"claude"}, false},
		{"codex", "", nil, false},
	} {
		te := hcEnv(t, c.app, 4242)
		te.runner.fn = func(Cmd) (Result, error) {
			v := hcTerminalJSON(c.app, 4242)
			v["foreground"] = map[string]any{"pid": 4242, "name": c.name, "argv": c.argv, "cwd": "/work"}
			return jsonResult(v), nil
		}
		if snap, err := te.agentSnapshot(); (err == nil) != c.ok {
			t.Errorf("%s %s %v: %+v %v", c.app, c.name, c.argv, snap, err)
		}
	}
}

func hcEnv(t *testing.T, app string, pid int) *testEnv {
	te := newTestEnv(t, nil)
	sock := te.dir + "/hc.sock"
	writeFile(t, sock, "")
	te.vars["HC_TERMINAL_ID"] = "t1d"
	te.vars["HC_TERMINAL_SOCKET"] = sock
	te.runner.fn = func(c Cmd) (Result, error) {
		if c.Name == "hc" && c.Args[0] == "get" {
			return jsonResult(hcTerminalJSON(app, pid)), nil
		}
		return Result{}, errNotFound
	}
	return te
}

func TestHCSnapshotSupportsDevinAndVerifiesCaller(t *testing.T) {
	te := hcEnv(t, "devin", 4242)
	snap, err := te.agentSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != "devin" || snap.Pane != "t1d" || snap.WorkspaceID != "sp1" || snap.TabID != "tb1" || snap.Workspace != "Demo" || snap.Tab != "3" || snap.Session != "hc-t1d-17-4242" {
		t.Fatalf("%+v", snap)
	}
	if !agentNameRe.MatchString(snap.Name) || len(snap.Server) != 64 {
		t.Fatalf("name %q server %q", snap.Name, snap.Server)
	}
	te = hcEnv(t, "devin", 9) // 前台进程不是调用方祖先
	if _, err := te.agentSnapshot(); err == nil {
		t.Fatal("foreign foreground accepted")
	}
	if src := te.Identity(""); !strings.Contains(src.HerdrWarning, "未核实") {
		t.Fatal("identity must warn")
	}
}

func TestHCMapsClaudeCodeAndRejectsUnknownApp(t *testing.T) {
	if snap, err := hcEnv(t, "claude-code", 4242).agentSnapshot(); err != nil || snap.Kind != "claude" {
		t.Fatal(snap, err)
	}
	if _, err := hcEnv(t, "vim", 4242).agentSnapshot(); err == nil {
		t.Fatal("unknown app accepted")
	}
	te := hcEnv(t, "codex", 4242)
	te.vars["HC_TERMINAL_SOCKET"] = ""
	if _, err := te.agentSnapshot(); err == nil {
		t.Fatal("missing socket accepted")
	}
}
