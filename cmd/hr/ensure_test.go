package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 按角色启动与复用。调用者是 t1，新开或复用的会话是 t2。
type roles struct{ *claims }

func newRoles(t *testing.T) roles {
	t.Helper()
	c := roles{newClaims(t)}
	c.registry = obj{"roles": obj{"reviewer": obj{"kind": "codex", "argv": []string{"codex"}}, "writer": obj{"kind": "claude", "argv": []string{"claude", "--model", "writer"}}}}
	c.save()
	c.write("new", obj{"terminal": "t2", "tab": "tab2"})
	c.write("app", obj{"spaces": []any{
		obj{"id": "s1", "name": "project", "folder": "/wrong", "machine": nil, "tabs": []any{obj{"id": "tab1", "name": "main", "terminals": []any{obj{"terminal": "t1"}}}}},
		obj{"id": "s2", "active": true, "tabs": []any{obj{"id": "elsewhere", "name": "reviewer", "terminals": []any{obj{"terminal": "t9"}}}}}}})
	check(t, os.Remove(c.dir+"/t2.json"))
	return c
}

// session 让 t2 成为某个角色正在运行的会话。with 覆盖终端信息。
func (c roles) session(name, kind string, with obj, argv ...string) {
	c.tabs(func(tabs []any) []any { return tabs[:1] })
	c.add("tab2", name, "t2", kind, argv...)
	if with != nil {
		c.change("t2", with)
	}
}

// both 分别预览和执行，要求结论一致，返回结果。只用于不会新开的情形。
func (c roles) both(code int, role string) result {
	c.t.Helper()
	a, b := c.ensure(code, role, "--dry-run"), c.ensure(code, role)
	same(c.t, a.val, b.val)
	return b
}

func TestOptionalClientsMustBeInstalled(t *testing.T) {
	c := newRoles(t)
	c.registry["roles"] = obj{"dsh": obj{"kind": "dsh", "argv": []string{"dsh"}}}
	c.save()
	for range 2 {
		contains(t, c.both(1, "dsh").err, "未安装")
	}
	same(t, c.did("tab.new"), 0)
	c.script("dsh", "")
	r := c.ensure(0, "dsh", "--dry-run")
	same(t, r.val["argv"], []string{"dsh"})
	c.session("dsh", "dsh", nil)
	c.reused("dsh", "t2")
}

func TestClientsAreRecognisedByAppAndProgram(t *testing.T) {
	c := newRoles(t)
	c.registry["roles"] = obj{"agy": obj{"kind": "agy", "argv": []string{"agy"}}, "devin_swe": obj{"kind": "devin", "argv": []string{"devin"}}, "writer": obj{"kind": "claude", "argv": []string{"claude", "--model", "writer"}}}
	c.save()
	c.script("agy", "")
	c.script("devin", "")
	// 包装器 exec 后的程序名与启动命令不同。
	c.session("agy", "agy", obj{"status": obj{"app": "antigravity"}}, "/opt/bin/antigravity")
	c.reused("agy", "t2")
	c.change("t2", obj{"foreground": obj{"argv": []string{"zsh"}}})
	c.both(1, "agy")
	c.session("devin_swe", "devin", nil, "devin", "--resume", "sample")
	c.reused("devin_swe", "t2")
	c.session("writer", "claude", nil, "claude", "--model", "writer", "-m", "other")
	c.both(1, "writer")
}

func TestCreatesBesideTheCaller(t *testing.T) {
	c := newRoles(t)
	same(t, c.ensure(0, "reviewer").pick("status", "created", "terminal"), "starting true t2")
	// 用调用者的 Space 和它当前的目录，不看界面焦点和 Space 的创建目录。
	got := c.text("calls")
	for _, want := range []string{"--space s1", "--folder " + c.repo, "--focus false"} {
		contains(t, got, want)
	}
}

func TestNewSessionUsesTheWorktree(t *testing.T) {
	c := newRoles(t)
	sub := c.repo + "/sub"
	check(t, os.Mkdir(sub, 0o755))
	c.change("t1", obj{"foreground": obj{"cwd": sub}})
	c.ensure(0, "writer", "--focus")
	contains(t, c.text("calls"), "--folder "+c.repo+" ")
	contains(t, c.text("calls"), "--focus true")
	contains(t, strings.ReplaceAll(c.text("calls"), ", ", ","), `["claude","--model","writer"]`)
}

func TestBusyAndBlockedNeverCreateOrSend(t *testing.T) {
	c := newRoles(t)
	c.session("reviewer", "codex", nil)
	c.reused("reviewer", "t2")
	c.change("t2", obj{"foreground": obj{"pid": c.process()}}) // 测试进程可能正有其他用例的等待命令
	for state, status := range map[string]string{"working": "busy", "blocked": "blocked", "error": "blocked"} {
		c.change("t2", obj{"status": obj{"state": state}})
		same(t, c.both(2, "reviewer").get("status"), status)
	}
	same(t, c.text("calls"), "")
}

func TestMissingIdentityRejectsBeforeCommands(t *testing.T) {
	c := newRoles(t)
	r := c.run(c.repo, "", nil, c.bin+"/hr", "ensure", "reviewer")
	same(t, []any{r.code, c.text("hc"), c.text("calls")}, []any{1, "", ""})
}

func TestAmbiguousTabsAreRefused(t *testing.T) {
	c := newRoles(t)
	c.session("reviewer", "codex", nil)
	c.tabs(func(tabs []any) []any { return append(tabs, tabs[1]) })
	c.both(1, "reviewer")
	c.drop()
	c.tab(1, obj{"terminals": []any{obj{"terminal": "t2"}, obj{"terminal": "t3"}}})
	c.both(1, "reviewer")
}

func TestMismatchedSessionsAreNotReused(t *testing.T) {
	c := newRoles(t)
	c.session("writer", "claude", nil, "claude", "--model", "other")
	c.both(1, "writer")
	c.tab(1, obj{"name": "reviewer"})
	c.both(1, "reviewer")
	c.session("reviewer", "codex", obj{"foreground": obj{"cwd": "/another-worktree"}})
	c.both(1, "reviewer")
	c.session("reviewer", "codex", obj{"state": "finished"})
	c.both(1, "reviewer")
	c.session("reviewer", "codex", nil)
	c.change("t1", obj{"labels": obj{"herdr.space": "wrong"}})
	c.both(1, "reviewer")
}

func (w *world) files(pattern string) []string {
	found, _ := filepath.Glob(w.home + "/.local/state/herdr-roles/" + pattern)
	return found
}

func (c roles) pending() string {
	c.t.Helper()
	found := c.files("*.pending.json")
	if len(found) != 1 {
		c.t.Fatal(found)
	}
	return found[0]
}

func TestDryRunWritesNothing(t *testing.T) {
	c := newRoles(t)
	before := c.home + "/.local"
	c.creates("reviewer")
	if exists(before) || c.did("tab.new") != 0 {
		t.Fatal("预览有副作用")
	}
}

func TestPendingCreationPreventsDuplicates(t *testing.T) {
	c := newRoles(t)
	c.ensure(0, "reviewer")
	c.write("t2", obj{"address": "t2", "state": "live", "labels": obj{}})
	contains(t, c.both(1, "reviewer").err, "不确定")
	same(t, c.did("tab.new"), 1)
	c.session("reviewer", "codex", nil)
	c.reused("reviewer", "t2")
	same(t, c.files("*.pending.json"), []string(nil))
}

// 刚新开的会话还没有识别出客户端时不是错误。其他会话或超时后仍按无法核验处理。
func TestNewSessionIsStartingUntilRecognised(t *testing.T) {
	c := newRoles(t)
	same(t, c.ensure(0, "reviewer").get("status"), "starting")
	c.session("reviewer", "codex", nil)
	ready := c.read("t2")
	with := func(fields obj) {
		v := obj{}
		for k, x := range ready {
			v[k] = x
		}
		for k, x := range fields {
			v[k] = x
		}
		c.write("t2", v)
	}
	shell := obj{"argv": []string{"/bin/zsh", "-lic", "x"}, "cwd": c.repo}
	for _, partial := range []obj{{"status": nil}, {"status": obj{"state": "idle"}}, {"foreground": nil}, {"foreground": obj{"argv": []string{}}}, {"status": nil, "foreground": shell}} {
		with(partial)
		same(t, c.both(0, "reviewer").pick("status", "created", "terminal"), "starting false t2")
	}
	contains(t, c.both(0, "reviewer").get("next"), "几秒后")
	check(t, os.Chtimes(c.pending(), time.Now(), time.Now().Add(-11*time.Second))) // 停在信任文件夹的提示上，一直没有状态
	contains(t, c.both(0, "reviewer").get("next"), "到该 Tab 查看")
	check(t, os.Chtimes(c.pending(), time.Now(), time.Now()))
	same(t, c.did("tab.new"), 1)
	// 已经看到明确的矛盾，或记录不可信时，不当作启动中。
	path := c.pending()
	other, good := c.home+"/elsewhere", c.slurp(path)
	check(t, os.Mkdir(other, 0o755))
	swap := func(old, new string) string {
		if strings.Count(good, old) == 0 {
			t.Fatal(old, good)
		}
		return strings.ReplaceAll(good, old, new)
	}
	for _, s := range []struct {
		partial obj
		record  string
	}{{obj{"status": obj{"app": "claude-code"}, "foreground": nil}, good}, {obj{"foreground": obj{"argv": []string{"vim"}}, "status": nil}, good},
		{obj{"foreground": obj{"argv": []string{}, "cwd": other}}, good}, {obj{"foreground": nil}, "[]"}, {obj{"foreground": nil}, "{"},
		{obj{"foreground": nil}, swap(`reviewer`, `dev`)}, {obj{"foreground": nil}, swap(c.repo, other)}} {
		with(s.partial)
		check(t, os.WriteFile(path, []byte(s.record), 0o600))
		c.both(1, "reviewer")
	}
	check(t, os.WriteFile(path, []byte(good), 0o600))
	with(obj{"foreground": nil})
	check(t, os.Chtimes(path, time.Now(), time.Now().Add(-61*time.Second)))
	contains(t, c.both(1, "reviewer").err, "仍在启动")
	c.write("t2", ready)
	c.reused("reviewer", "t2")
	same(t, c.files("*.pending.json"), []string(nil))
	with(obj{"foreground": nil})
	c.both(1, "reviewer")
}

func TestFinishedCreationIsArchivedBeforeRecreation(t *testing.T) {
	c := newRoles(t)
	c.ensure(0, "reviewer")
	c.write("t2", obj{"address": "t2", "state": "finished", "finished_ms": 100, "labels": obj{"herdr.space": "s1", "herdr.tab": "reused"}})
	contains(t, c.both(1, "reviewer").err, "不确定") // 终端已给了别的 Tab，不能确认是同一次创建
	c.change("t2", obj{"labels": obj{"herdr.tab": "tab2"}})
	c.creates("reviewer")
	same(t, len(c.files("*.retired-*.json")), 0)
	same(t, c.ensure(0, "reviewer").val["created"], true)
	same(t, len(c.files("*.retired-*.json")), 1)
}

func TestMissingTerminalKeepsTheRecord(t *testing.T) {
	c := newRoles(t)
	c.ensure(0, "reviewer")
	text := c.both(1, "reviewer").text()
	contains(t, text, "not_found")
	contains(t, text, "禁止重复创建")
	lacks(t, text, "private-details")
	c.pending()
	same(t, c.did("tab.new"), 1)
}

// old 让新开记录看起来早已过期。
func (c roles) old() (path, text string) {
	c.t.Helper()
	c.ensure(0, "reviewer")
	path = c.pending()
	check(c.t, os.Chtimes(path, time.Unix(1, 0), time.Unix(1, 0)))
	return path, c.slurp(path)
}

func TestExpiredCreationIsReplaced(t *testing.T) {
	c := newRoles(t)
	path, text := c.old()
	c.creates("reviewer")
	same(t, c.slurp(path), text)
	same(t, c.ensure(0, "reviewer").val["created"], true)
	archived := c.files("*.retired-*.json")
	same(t, []any{len(archived), c.slurp(archived[0])}, []any{1, text})
}

// stopped 是客户端退出后留在 shell 中的 Tab。
func (c roles) stopped() (path, text string) {
	path, text = c.old()
	c.session("reviewer", "codex", obj{"created_ms": 2, "pid": 22, "status": nil, "argv": []string{"/bin/zsh", "-lic", `"$@"; exec "$0" -li`, "/bin/zsh", "codex"},
		"foreground": obj{"pid": 22, "name": "zsh", "argv": []string{"/bin/zsh", "-li"}, "cwd": c.repo}})
	return path, text
}

func TestStoppedRoleIsArchivedButNotRecreated(t *testing.T) {
	c := newRoles(t)
	path, text := c.stopped()
	c.lead.ok("ls")
	if exists(path) {
		t.Fatal("没有归档")
	}
	archived := c.files("*.retired-*.json")
	same(t, []any{len(archived), c.slurp(archived[0])}, []any{1, text})
	contains(t, c.both(1, "reviewer").err, "角色已停止")
	same(t, c.did("tab.new"), 1)
}

func TestArchivingNeedsExactEvidence(t *testing.T) {
	c := newRoles(t)
	path, _ := c.stopped()
	kept := func(what any) {
		t.Helper()
		c.lead.hr("ls")
		if !exists(path) {
			t.Fatal("不应归档", what)
		}
	}
	good, app := c.read("t2"), c.read("app")
	for _, with := range []obj{{"pid": 33}, {"status": obj{"state": "working"}}, {"argv": []string{"/bin/zsh"}}, {"created_ms": time.Now().UnixMilli()}, {"labels": nil}, {"foreground": obj{"cwd": "/other"}}} {
		c.change("t2", with)
		kept(with)
		c.write("t2", good)
	}
	c.tab(1, obj{"terminals": []any{obj{"terminal": "t2", "status": "working"}}})
	kept("App 显示仍在工作")
	c.write("app", app)
	c.tab(1, obj{"name": "renamed"})
	kept("已改名")
}

func TestSweepPreservesLockedAndVisible(t *testing.T) {
	c := newRoles(t)
	path, _ := c.old()
	kept := func() {
		t.Helper()
		c.lead.ok("ls")
		if !exists(path) {
			t.Fatal("不应归档")
		}
	}
	release := c.held(strings.TrimSuffix(path, ".pending.json") + ".lock")
	kept()
	release()
	for name, terminal := range map[string]string{"reviewer": "t9", "other": "t2"} {
		c.tabs(func(tabs []any) []any {
			return append(tabs, obj{"id": "new", "name": name, "terminals": []any{obj{"terminal": terminal}}})
		})
		kept()
		c.drop()
	}
	// 查询失败时不能当作已经不在。
	for _, kind := range []string{"timeout", "internal"} {
		c.write("t2", obj{"error": obj{"kind": kind}})
		kept()
	}
	c.write("t2", obj{"state": "live", "address": "t2"})
	kept()
	check(t, os.Remove(c.dir+"/t2.json"))
	c.lead.ok("ls", "--dry-run")
	kept2 := exists(path)
	c.lead.ok("ls")
	c.lead.ok("ls")
	same(t, []any{kept2, exists(path), len(c.files("*.retired-*.json")), c.did("tab.new")}, []any{true, false, 1, 1})
}

func TestUncertainCreationIsNotRetried(t *testing.T) {
	c := newRoles(t)
	c.mode("fail-new")
	c.ensure(1, "reviewer")
	c.mode("")
	contains(t, c.ensure(1, "reviewer").err, "不确定")
	same(t, c.did("tab.new"), 1)
}

func TestConcurrentCreationIsExclusive(t *testing.T) {
	c := newRoles(t)
	defer c.held(c.slot("s1", "reviewer") + ".lock")()
	contains(t, c.ensure(1, "reviewer").err, "另一调用")
	same(t, c.did("tab.new"), 0)
}

// 等待

func TestBackgroundCommandsOfClaude(t *testing.T) {
	t.Run("可用", func(t *testing.T) {
		c := newRoles(t)
		for msg, n := range map[string]int{"1 shell still running": 1, "2 shells still running": 2, "1 monitor still running": 1, "3 monitors still running": 3,
			"1 shell, 2 monitors still running": 3, "12 monitors, 1 shell still running": 13, "2 shells, 1 monitor still running": 3} {
			c.waiting("writer", msg, []any{})
			r := c.both(0, "writer")
			same(t, []any{msg, r.val["status"], r.val["background"], r.val["agent_state"]}, []any{msg, "ready", n, "working"})
		}
	})
	for n, group := range [][]any{
		{nil, "", "Running tests", "1 agent still running", "1 shell, 1 agent still running", "1 agent, 1 shell still running", "1 shell, 1 monitor, 1 agent still running", "1 shell and 1 monitor still running", "shell still running", "0 shells still running"},
		{"-1 shells still running", "1 shell still running.", "1 shell still running\n", " 1 shell still running", "Check: 1 shell still running", "1 shell still running tests", "1 SHELL still running", "1 task still running", "1 shell running", "1 shell, 2 shells still running"},
		{"1 monitor, 1 monitor still running", "1 shells still running", "3 monitor still running", "1 shell, 2 monitor still running", "11 shell still running", "１ shell still running", 1, []string{"1 shell still running"}}} {
		t.Run("仍在忙"+string(rune('1'+n)), func(t *testing.T) {
			c := newRoles(t)
			c.put(c.dir+"/odd", "") // 有的 msg 不是字符串
			for _, msg := range group {
				c.waiting("writer", msg, []any{})
				r := c.both(2, "writer")
				same(t, []any{msg, r.val["status"], r.val["background"]}, []any{msg, "busy", nil})
			}
		})
	}
	t.Run("子 agent", func(t *testing.T) {
		c := newRoles(t)
		// 没有 sub_agents 表示 App 没有给出，无法确认。
		for _, agents := range []any{[]any{obj{"state": "working"}}, []any{obj{"state": "idle"}}, nil} {
			c.waiting("writer", "1 shell still running", agents)
			same(t, c.both(2, "writer").get("status"), "busy")
		}
	})
	t.Run("其他状态", func(t *testing.T) {
		c := newRoles(t)
		for state, want := range map[string]string{"blocked": "blocked", "error": "blocked", "idle": "ready", "done": "ready"} {
			c.waiting("writer", "1 shell still running", []any{})
			c.change("t2", obj{"status": obj{"state": state}})
			r := c.both(map[string]int{"ready": 0, "blocked": 2}[want], "writer")
			same(t, []any{r.val["status"], r.val["background"]}, []any{want, nil})
		}
		for _, with := range []obj{{"foreground": obj{"argv": []string{"claude", "--model", "other"}}}, {"status": obj{"app": "codex"}}, {"foreground": obj{"argv": []string{"zsh"}}}, {"foreground": obj{"cwd": "/another-worktree"}}, {"labels": obj{"herdr.tab": "elsewhere"}}} {
			c.waiting("writer", "1 shell still running", []any{})
			c.change("t2", with)
			c.both(1, "writer")
		}
	})
}

// waiting 让角色显示为忙碌，并带有状态文字。
func (c roles) waiting(role string, msg, agents any) {
	kind, argv := "claude", []string{"claude", "--model", "writer"}
	if role == "reviewer" {
		kind, argv = "codex", nil
	}
	c.session(role, kind, obj{"status": obj{"state": "working", "msg": msg}}, argv...)
	c.tab(1, obj{"terminals": []any{obj{"terminal": "t2", "sub_agents": agents}}})
}

// 正在等待别人的 Codex 可以稍后再试，正在工作的则不行。只认它自己启动的等待命令。
func TestCodexRunningAWait(t *testing.T) {
	c := newRoles(t)
	client := c.start("codex")
	c.link("handoff")
	c.waiting("reviewer", "1 shell still running", []any{})
	point := func(pid any) { c.change("t2", obj{"foreground": obj{"pid": pid}}) }
	busy := func(want string) { t.Helper(); same(t, c.both(2, "reviewer").get("status"), want) }
	point(client.pid)
	busy("busy") // 没有子进程
	for _, argv := range [][]string{{"run", "wait"}, {"show", "wait"}, {"waiting"}} {
		c.send("codex", order{Args: append([]string{c.bin + "/handoff"}, argv...)})
	}
	c.until("命令启动", func() bool { return strings.Count(c.text("slept"), "\n") == 3 })
	busy("busy")
	c.send("codex", order{Args: []string{"/bin/sh", "-c", c.bin + "/handoff wait T1 --yield; true"}})
	c.until("等待命令", func() bool { return strings.Contains(c.text("slept"), "wait T1") })
	r := c.both(2, "reviewer")
	same(t, r.get("status"), "waiting")
	contains(t, r.get("next"), "等待")
	for _, pid := range []any{nil, 0, c.process()} {
		point(pid)
		busy("busy")
	}
	point(client.pid)
	for state, want := range map[string]string{"idle": "ready", "blocked": "blocked"} { // 只看显示为忙碌的会话
		c.change("t2", obj{"status": obj{"state": state}})
		same(t, c.lead.hr("ensure", "reviewer").get("status"), want)
	}
}

// 原地启动

func TestLaunchHere(t *testing.T) {
	c := newRoles(t)
	c.link("claude")
	plan := c.lead.ok("writer", "--dry-run").out
	same(t, plan, "herdr-app do tab.rename --id tab1 --name writer\ncd "+c.repo+" && exec claude --model writer\n")
	c.project1(obj{"name": "x", "root": c.repo, "spaces": []string{"project"}, "roles": obj{"writer": obj{"argv": []string{"claude", "custom"}}}})
	contains(t, c.lead.ok("writer", "--dry-run").out, "exec claude custom")
	c.project1(obj{"name": "x", "root": c.repo, "exclude_roles": []string{"writer"}})
	c.lead.refused("", "writer", "--dry-run")
	delete(c.registry, "projects")
	c.save()
	c.lead.refused("", "unknown")
	same(t, c.text("calls"), "")

	c.change("t1", obj{"foreground": obj{"cwd": "/different"}})
	c.lead.refused("工作目录", "writer")
	c.change("t1", obj{"foreground": obj{"cwd": c.repo}})
	c.tab(0, obj{"terminals": []any{obj{"terminal": "t1"}, obj{"terminal": "t7"}}})
	c.lead.refused("多个", "writer")
	c.tab(0, obj{"terminals": []any{obj{"terminal": "t1"}}})
	c.app1(func(s obj) { s["machine"] = "lab" })
	c.lead.refused("目标机器", "writer")
	c.app1(func(s obj) { s["machine"] = nil })
	same(t, c.did("tab.rename"), 0)

	// 改名后换成客户端，进程号不变，参数和目录原样传入。
	got := c.background(c.lead, "", nil, "writer")
	c.until("客户端启动", func() bool { return c.has("claude.s") })
	same(t, strings.TrimSpace(c.text("started")), strings.TrimSpace(string(encode([]string{"claude", c.repo, "--model", "writer"}))))
	same(t, c.name(0), "writer")
	c.send("claude", order{})
	same(t, got().code, 0)
}

func (c roles) project1(p obj) { c.registry["projects"] = []any{p}; c.save() }

// 客户端没有安装时，不留下已经改名的 Tab。
func TestLaunchHereChecksBeforeRenaming(t *testing.T) {
	c := newRoles(t)
	c.lead.refused("claude", "writer")
	same(t, c.text("calls"), "")
}

func TestCallerIsFoundByLayoutWhenLabelsAreMissing(t *testing.T) {
	c := newRoles(t)
	c.project1(obj{"name": "x", "root": c.repo, "spaces": []string{"project"}})
	c.change("t1", obj{"labels": nil})
	c.change("t1", obj{"labels": obj{"where": "project / main"}})
	contains(t, c.lead.ok("writer", "--dry-run").out, "--id tab1")
	c.change("t1", obj{"labels": obj{"where": "other / main"}})
	c.lead.refused("", "writer", "--dry-run")
}

func TestProjectOverrides(t *testing.T) {
	c := newRoles(t)
	c.project1(obj{"name": "x", "root": c.repo, "roles": obj{"reviewer": obj{"argv": []string{"codex", "--model", "test"}, "duty": "挑错"}}, "exclude_roles": []string{"writer"}})
	r := c.lead.ok("ls", "--dry-run", "--json")
	same(t, r.val["roles"], obj{"reviewer": obj{"kind": "codex", "argv": []string{"codex", "--model", "test"}, "duty": "挑错"}})
	same(t, c.ensure(0, "reviewer", "--dry-run").val["argv"], []string{"codex", "--model", "test"})
	c.ensure(1, "writer#review")
	// 按名称或目录名查看其他项目。
	c.app1(func(s obj) { s["name"] = "x" })
	c.project1(obj{"name": "x", "root": c.repo, "spaces": []string{"x"}})
	for _, key := range []string{"x", "repo", c.repo} {
		contains(t, c.hr("ls", "-p", key).out, "writer")
	}
	c.expect(1, "ls", "-p", "missing")
}

// 恢复的 Codex 会话从历史中得到启动参数，与模板比较。
func TestResumedCodexIsCheckedAgainstHistory(t *testing.T) {
	c := newRoles(t)
	c.registry["roles"] = obj{"reviewer": obj{"kind": "codex", "argv": []string{"codex", "--model", "example-model", "-c", `model_reasoning_effort="medium"`}, "check_resume": true}}
	c.save()
	id := "abcdef12-3456-7890-1234-123456789abc"
	c.session("reviewer", "codex", nil, "codex", "resume", id)
	c.both(1, "reviewer")
	c.history(c.home+"/.codex/state_5.sqlite", "CREATE TABLE threads(id,model,reasoning_effort,cwd,archived)", "INSERT INTO threads VALUES(?,?,?,?,0)", id, "example-model", "medium", c.repo)
	for _, argv := range [][]string{{"codex", "resume", id}, {"codex", "--no-daemon", "resume", id}, {"codex", "resume", "--no-daemon", id}} {
		c.change("t2", obj{"foreground": obj{"argv": argv}})
		c.reused("reviewer", "t2")
	}
	c.change("t2", obj{"foreground": obj{"argv": []string{"codex", "resume", id, "-m", "different"}}})
	c.both(1, "reviewer")
	c.history(c.home+"/.codex/state_5.sqlite", "UPDATE threads SET cwd='/other'", "")
	c.change("t2", obj{"foreground": obj{"argv": []string{"codex", "resume", id}}})
	c.both(1, "reviewer")
}

// 目录同步

// synced 是布局文档中可以同步的情形：t1 在首个 Tab，Space 记录的目录已经过时。
func newSync(t *testing.T) roles {
	c := newRoles(t)
	c.app1(func(s obj) {
		s["folder"] = "/old"
		s["tabs"] = append(s["tabs"].([]any), obj{"id": "b", "name": "b", "terminals": []any{obj{"terminal": "t8"}}})
	})
	c.write("doc", obj{"version": 9, "value": obj{"extra": true, "big": json.Number("12345678901234567890"), "spaces": []any{
		obj{"id": "s1", "folder": "/old", "tabs": []any{obj{"id": "tab1", "root": obj{"children": []any{obj{"content": obj{"terminal": "t1"}}}}}, obj{"id": "b"}}},
		obj{"id": "other", "folder": "/keep"}}}})
	return c
}

func (c roles) sets() int { return strings.Count(c.text("doc"), "doc.set") }

func TestFolderIsSynchronised(t *testing.T) {
	c := newSync(t)
	same(t, c.lead.ok("ls").err, "")
	doc := c.read("doc")
	same(t, []any{doc["version"], doc["value"].(obj)["spaces"].([]any)[0].(obj)["folder"], doc["value"].(obj)["spaces"].([]any)[1].(obj)["folder"], doc["value"].(obj)["extra"]}, []any{10, c.repo, "/keep", true})
	contains(t, c.text("doc"), "12345678901234567890") // 不认识的数字原样写回
	contains(t, c.text("doc"), `"version":9`)
	saved := c.files("folders/*.json")
	var v obj
	check(t, json.Unmarshal([]byte(c.slurp(saved[0])), &v))
	same(t, []any{len(saved), v["before"], v["after"], mode(t, saved[0]).String()}, []any{1, "/old", c.repo, "-rw-------"})
	c.lead.ok("ls")
	same(t, c.sets(), 1)
}

func TestFolderIsLeftAloneWhenNotOurs(t *testing.T) {
	c := newSync(t)
	app := c.read("app")
	for what, edit := range map[string]func(s obj){
		"不在首个 Tab": func(s obj) { tabs := s["tabs"].([]any); tabs[0], tabs[1] = tabs[1], tabs[0] },
		"远程 Space": func(s obj) { s["machine"] = "other" },
		"多个终端": func(s obj) {
			s["tabs"].([]any)[0].(obj)["terminals"] = []any{obj{"terminal": "t1"}, obj{"terminal": "t2"}}
		},
		"已经一致": func(s obj) { s["folder"] = c.repo },
	} {
		c.app1(edit)
		c.lead.hr("ls")
		if c.text("doc") != "" {
			t.Fatal(what, c.text("doc"))
		}
		c.write("app", app)
	}
	c.change("t1", obj{"foreground": obj{"cwd": nil}})
	c.lead.hr("ls")
	// 预览、指定项目和不认识的角色都不同步。
	c.change("t1", obj{"foreground": obj{"cwd": c.repo}})
	for _, args := range [][]string{{"ls", "--dry-run", "--json"}, {"ensure", "writer", "--dry-run"}, {"writer", "--dry-run"}, {"ls", "-p", "x"}, {"unknown"}} {
		c.lead.hr(args...)
	}
	same(t, c.text("doc"), "")
}

func TestFolderSyncStopsWhenAnythingMoved(t *testing.T) {
	for what, set := range map[string]func(c roles){
		"终端换代": func(c roles) { c.put(c.dir+"/swap", "") },
		"布局不同": func(c roles) {
			doc := c.read("doc")
			s := doc["value"].(obj)["spaces"].([]any)[0].(obj)
			s["tabs"] = []any{s["tabs"].([]any)[1], s["tabs"].([]any)[0]}
			c.write("doc", doc)
		},
		"写入冲突":  func(c roles) { c.put(c.dir+"/doc-reply", `{"id":1,"error":{"message":"conflict"}}`) },
		"版本不连续": func(c roles) { c.put(c.dir+"/doc-reply", `{"id":1,"result":{"version":99}}`) },
	} {
		t.Run(what, func(t *testing.T) {
			c := newSync(t)
			set(c)
			r := c.lead.ok("ls") // 只提醒，不影响后续操作
			if r.err == "" || c.sets() != map[string]int{"写入冲突": 1, "版本不连续": 1}[what] {
				t.Fatal(r.err, c.text("doc"))
			}
		})
	}
}

// 字段名区分大小写，启动、列出和设置读到的是同一份角色。
func TestRegistryFieldsAreCaseSensitive(t *testing.T) {
	c := newRoles(t)
	c.session("writer", "codex", nil, "codex")
	c.both(1, "writer")
	// 大小写不同的字段排在后面，宽松的解析会以它为准。
	c.put(c.registryFile(), `{"roles": {"writer": {"kind": "claude", "argv": ["claude", "--model", "writer"], "Kind": "codex", "Argv": ["codex"]}},
		"Roles": {"writer": {"kind": "codex", "argv": ["codex"]}}}`)
	c.both(1, "writer")
	contains(t, fmt.Sprint(c.lead.ok("ls", "--dry-run", "--json").val["roles"]), "--model")
}
