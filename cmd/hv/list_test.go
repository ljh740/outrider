package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

type listed struct {
	Host, At  string
	Terminals []struct {
		Address, Space, Tab, Name, Program, Status string
		Cols, Rows                                 int
	}
}

func (w *world) list(args ...string) (addresses string) {
	w.t.Helper()
	var l listed
	ok(w.t, json.Unmarshal([]byte(w.good(append([]string{"-p", "--json"}, args...)...)), &l))
	for _, t := range l.Terminals {
		addresses += t.Address + " "
	}
	return strings.TrimSpace(addresses)
}

func lab(change func(*device)) func(*state) { return func(s *state) { change(s.Devices["lab"]) } }

// 三种访问方式：未登记时经 SSH，登记后经 HC 连接读取 App 或只有 Core 的清单。
func each(t *testing.T, run func(*testing.T, *world, string)) {
	for _, kind := range []string{"ssh", "app"} {
		t.Run(kind, func(t *testing.T) {
			w := newWorld(t)
			if kind != "ssh" {
				w.register(kind)
			}
			run(t, w, kind)
		})
	}
}

// 排除代理、其他机器、没有窗格的终端，不泄露命令参数。
func TestListFilters(t *testing.T) {
	each(t, func(t *testing.T, w *world, kind string) {
		out := w.good("-p", "--json", "lab")
		w.expect(w.list("lab") == "t1 t3 t2" && !strings.Contains(out, "private-arg") && !strings.Contains(out, "/work"), out)
		var l listed
		ok(t, json.Unmarshal([]byte(out), &l))
		first, shell := l.Terminals[0], l.Terminals[2]
		w.expect(l.Host == "lab" && l.At != "" && first.Program == "codex" && first.Status == "idle" && first.Space == "同名" && first.Cols == 80 && shell.Program == "zsh" && shell.Status == "", out)
		// 待处理的排在最前。
		w.edit(lab(func(d *device) { d.Terms["t3"]["status"].(map[string]any)["state"] = "blocked" }))
		w.expect(w.list("lab") == "t3 t1 t2")
		w.expect(w.list("lab/sp2") == "t3" && w.list("-s", "sp1", "lab") == "t1 t2")
		w.edit(lab(func(d *device) {
			d.Terms["t1"]["state"] = "finished"
			delete(d.Terms, "t2")
			d.Spaces[0].Tabs[0].Terminals = append(d.Spaces[0].Tabs[0].Terminals, pane{Terminal: "t3", Pane: "new"})
		}))
		w.expect(w.list("lab") == "") // 已结束、已消失、在多个窗格出现的都不列出
		if kind == "ssh" {
			w.expect(len(w.calls("hc machine")) == 0)
		} else {
			w.expect(w.calls("ssh") == nil && !strings.Contains(w.trail(), "EXEC herdr"), w.trail())
		}
		w.expect(w.hold() == nil)
	})
}

// 标签与 App 布局必须一致，不按名称猜测。
func TestListNeedsMatchingLabels(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ string) {
		for _, labels := range []facts{{"where": "同名 / 1"}, {"herdr.space": "sp1"}, {"herdr.space": "sp2", "herdr.tab": "tb1"}, {"herdr.space": "sp1", "herdr.tab": "tb2"}} {
			w.edit(lab(func(d *device) { d.Terms["t1"]["labels"] = labels }))
			w.expect(w.list("lab") == "t3 t2", labels)
		}
		for name, value := range map[string]any{"created_ms": 0, "foreground": nil} {
			w.edit(lab(func(d *device) { d.Terms["t1"] = terminal("t1", "sp1", "tb1", "codex"); d.Terms["t1"][name] = value }))
			w.expect(w.list("lab") == "t3 t2", name)
		}
	})
}

// 访问其他机器的终端不再列出，避免层层嵌套。
func TestListSkipsBridges(t *testing.T) {
	w := newWorld(t)
	w.register("app")
	for _, c := range []struct {
		name   string
		argv   []string
		bridge bool
	}{
		{"ssh", []string{"unknown"}, true}, {"zsh", []string{"zsh", "-lc", "ssh work"}, true}, {"Python", []string{"python", "./hv"}, true},
		{"hc", []string{"hc"}, true}, {"zsh", []string{"zsh", "-lc", "exec hc attach --observe t1"}, true}, {"zsh", []string{"env", "mosh-client"}, true},
		{"HV", []string{"x"}, true}, {"zsh", []string{}, true}, {"zsh", []string{"zsh", "-c", "a;'hv';b"}, true},
		{"zsh", []string{"/bin/zsh", "-li"}, false}, {"zsh", []string{"vim", "ssh.md", "shv", "hv2"}, false},
	} {
		w.edit(lab(func(d *device) {
			d.Terms["t2"]["foreground"] = facts{"name": c.name, "argv": c.argv, "pid": 25, "cwd": "/"}
		}))
		want := "t1 t3 t2"
		if c.bridge {
			want = "t1 t3"
		}
		w.expect(w.list("lab") == want, c)
	}
}

// 没有 App 的 Core 按目录分组，不写远端标签。
func TestListCoreOnly(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.edit(lab(func(d *device) {
		d.Terms["t2"]["cwd"], d.Terms["t2"]["name"], d.Terms["t8"]["cwd"] = "/srv/web/", "编译", "/"
	}))
	w.flag("app-closed-lab")
	var l listed
	ok(t, json.Unmarshal([]byte(w.good("-p", "--json", "lab")), &l))
	got := map[string]string{}
	for _, r := range l.Terminals {
		got[r.Address] = r.Space + "/" + r.Tab
	}
	w.expect(got["t1"] == "work/t1" && got["t2"] == "web/编译" && got["t8"] == "Core/t8", got)
	w.expect(w.list("lab") == "t1 t3 t7 t2 t8", w.list("lab"))
	w.expect(w.list("lab/web") == "t2" && w.calls("hc label") == nil && w.calls("herdr-app") == nil)
}

// 目标指回本机时，在读取清单之前停止。
func TestListRefusesThisMachine(t *testing.T) {
	w := newWorld(t)
	w.setCore("lab", localCore)
	w.bad(1, "当前 [cC]ore", "-p", "lab")
}

func TestListErrors(t *testing.T) {
	w := newWorld(t)
	w.flag("banner")
	w.bad(1, "清单格式异常", "-p", "lab")
	w.unflag("banner")
	w.flag("app-closed-lab")
	w.bad(1, "App 正在运行.*没有 App 的服务器时，先运行 hv add", "-p", "lab")
	w.unflag("app-closed-lab")
	w.flag("no-core-lab")
	w.bad(1, "终端清单", "-p", "lab")
	w.expect(!strings.Contains(w.hv("-p", "lab").err, "hv add"))
	w.unflag("no-core-lab")
	ok(t, os.Remove(w.dir+"/hosts/lab/.local/bin/hc"))
	w.bad(1, "找不到 hc", "-p", "lab")
	// 远端的错误文字不能带入控制字符。
	w.flag("hosts/lab/fail")
	w.bad(1, `^hv: fake \[2Jconnection refused\n$`, "-p", "lab")
	// 无法确认自己在哪台机器时停止，不在 Herdr 终端中则不要求本机有 Core。
	w.flag("no-core-local")
	count := len(w.calls("ssh"))
	w.bad(1, "无法核验本机 [cC]ore", "-p", "lab")
	w.expect(len(w.calls("ssh")) == count)
	if r := w.feed("", outside, "-p", "lab"); r.code != 1 || !strings.Contains(r.err, "refused") {
		t.Fatal(r)
	}
}

func TestListRegisteredTargetErrors(t *testing.T) {
	w := newWorld(t)
	w.register("app")
	w.flag("app-closed-lab")
	w.bad(1, "App 正在运行\n$", "-p", "lab") // 已经登记，不再提示 hv add
	w.unflag("app-closed-lab")
	w.setCore("lab", otherCore) // 登记的身份与实际不同
	w.bad(1, ".", "-p", "lab")
	w.expect(w.calls("ssh") == nil)
}

func TestSnapshot(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ string) {
		var got map[string]any
		ok(t, json.Unmarshal([]byte(w.good("-p", "--json", "lab/sp1/t1")), &got))
		w.expect(len(got) == 13 && got["address"] == "t1" && got["host"] == "lab" && got["complete"] == true && strings.HasPrefix(got["text"].(string), "SNAPSHOT "), got)
		out := w.good("-p", "lab/sp1/t1")
		w.expect(strings.Contains(out, "lab / 同名 / 1 / t1\n快照 · ") && strings.Contains(out, "80×24 · idle") && strings.Contains(out, "END"), out)
		w.bad(1, "未唯一匹配", "-p", "lab/sp1/1")
		w.bad(1, "重名", "-p", "lab/同名")
		w.edit(lab(func(d *device) { d.Spaces[0].Tabs[0].Name = "ok\x1b[2J\nend\u202e" }))
		out = w.good("-p", "lab")
		w.expect(strings.Contains(out, "t1 idle 同名 / ok [2J end codex\n"), out)
		w.expect(!slices.ContainsFunc(w.events(), func(e event) bool { return e.Prog == "hc" && e.Args[0] == "attach" }))
	})
}

func TestUsage(t *testing.T) {
	w := newWorld(t)
	for _, line := range []string{"--json lab", "-p", "-p -m lab", "a/b/c/d", "lab//x", "-s x lab/y", "lab -m", "-n lab", "-n lab/a", "lab/a/b", "lab -s a",
		"lab", "", "list x", "sync", "unmount", "recover", "-o list", "a_b!", "-p -Flab", "-p user@lab", "--idle -1 lab", "--idle x lab", "lab x y", "-m lab/a/b"} {
		w.bad(2, ".", strings.Fields(line)...)
	}
	w.expect(w.calls("") == nil)
}

// 每次连接都独立，不共用、不转发、不改动 SSH 配置中的其他行为。
func TestSSHOptions(t *testing.T) {
	w := newWorld(t)
	w.list("lab")
	p := w.tty(90, 25)
	p.start("dumb", "lab/sp2/t3")
	p.see("ATTACHED t3")
	p.Send("~.")
	p.finish(0)
	config := w.home + "/other"
	w.write(config, "Host lab\n HostName hv.invalid\n ControlMaster auto\n ControlPersist 600\n ControlPath ~/test-%h\n ForwardAgent yes\n ForwardX11 yes\n"+
		" LocalForward 8080 localhost:8080\n RemoteCommand custom-command\n")
	modes := []string{}
	for _, e := range w.events() {
		if e.Prog != "ssh" {
			continue
		}
		n := len(e.Args)
		w.expect(e.Args[n-3] == "--" && e.Args[n-2] == "lab" && e.Args[slices.Index(e.Args, "-S")+1] == "none", e.Args)
		for _, o := range []string{"ControlPersist=no", "ControlMaster=no", "ClearAllForwardings=yes", "UpdateHostKeys=no", "BatchMode=yes", "StrictHostKeyChecking=yes", "ForwardAgent=no", "PermitLocalCommand=no"} {
			w.expect(slices.Contains(e.Args, o), e.Args, o)
		}
		modes = append(modes, e.Args[0])
		// -G 只解析参数，不连接。
		out, err := exec.Command("/usr/bin/ssh", append([]string{"-G", "-F", config}, e.Args...)...).Output()
		if err != nil {
			t.Skip("没有可用的 ssh")
		}
		real := map[string]string{}
		for line := range strings.Lines(string(out)) {
			k, v, _ := strings.Cut(strings.TrimSpace(line), " ")
			real[k] = v
		}
		want := map[string]string{"-T": "false", "-tt": "force"}[e.Args[0]]
		w.expect(real["hostname"] == "hv.invalid" && (real["controlmaster"] == "no" || real["controlmaster"] == "false") && real["controlpersist"] == "no" && real["forwardagent"] == "no" &&
			real["forwardx11"] == "no" && real["requesttty"] == want && real["controlpath"] == "" && real["localforward"] == "" && real["remotecommand"] == "", real)
	}
	w.expect(slices.Contains(modes, "-T") && modes[len(modes)-1] == "-tt", modes)
}
