package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 用户任命。t1 是调用 hr ensure 的一方，t2 是被任命的 Codex 会话，客户端进程就是测试自己。
type claims struct {
	*world
	registry obj
	me, lead caller // 受命的会话和调用者
}

func newClaims(t *testing.T) *claims {
	t.Helper()
	c := &claims{world: newWorld(t)}
	c.git(c.repo)
	c.registry = obj{"roles": obj{"lead": obj{"kind": "claude", "argv": []string{"claude", "--model", "opus"}}, "dev": obj{"kind": "claude", "argv": []string{"claude"}}, "reviewer": obj{"kind": "codex", "argv": []string{"codex"}}},
		"projects": []any{obj{"name": "demo", "root": c.repo, "spaces": []string{"demo"}, "roles": obj{"lead": obj{}, "dev": obj{}}}}}
	c.save()
	c.write("server", obj{"core": obj{"id": "core1"}})
	c.write("new", obj{"terminal": "t90", "tab": "tab90"})
	c.reset()
	c.terminal("t1", "tab1", "claude")
	c.terminal("t2", "tab2", "codex")
	c.me, c.lead = caller{c.world, "t2", session, c.repo}, caller{c.world, "t1", session, c.repo}
	return c
}

func (c *claims) save()            { c.put(c.home+"/.agents/herdr-roles/roles.json", string(encode(c.registry))) }
func (c *claims) project() obj     { return c.registry["projects"].([]any)[0].(obj) }
func (c *claims) mode(name string) { c.put(c.dir+"/mode", name) }

// reset 恢复最初的两个 Tab。
func (c *claims) reset() {
	c.write("app", obj{"spaces": []any{obj{"id": "s1", "name": "demo", "machine": nil, "folder": c.repo, "tabs": []any{
		obj{"id": "tab1", "name": "main", "terminals": []any{obj{"terminal": "t1"}}}, obj{"id": "tab2", "name": "2", "terminals": []any{obj{"terminal": "t2"}}}}}}})
}

var apps = map[string]string{"claude": "claude-code"}

func appOf(kind string) string {
	if a := apps[kind]; a != "" {
		return a
	}
	return kind
}

func (c *claims) terminal(name, tab, kind string, argv ...string) {
	if argv == nil {
		argv = []string{kind}
	}
	var n int
	fmt.Sscanf(name, "t%d", &n)
	c.write(name, obj{"address": name, "state": "live", "created_ms": 1000 + n, "pid": os.Getpid(), "keep": false, "turn": 3,
		"foreground": obj{"pid": os.Getpid(), "cwd": c.repo, "argv": argv}, "labels": obj{"herdr.space": "s1", "herdr.tab": tab},
		"status": obj{"state": "idle", "app": appOf(kind)}})
}

func (c *claims) add(tab, name, terminal, kind string, argv ...string) caller {
	c.tabs(func(tabs []any) []any {
		return append(tabs, obj{"id": tab, "name": name, "terminals": []any{obj{"terminal": terminal}}})
	})
	c.terminal(terminal, tab, kind, argv...)
	return caller{c.world, terminal, session, c.repo}
}

// tab 修改第 n 个 Tab。
func (c *claims) tab(n int, fields obj) {
	c.tabs(func(tabs []any) []any {
		for k, v := range fields {
			tabs[n].(obj)[k] = v
		}
		return tabs
	})
}

func (c *claims) drop() { c.tabs(func(tabs []any) []any { return tabs[:len(tabs)-1] }) }

func (c *claims) name(n int) string {
	return c.read("app")["spaces"].([]any)[0].(obj)["tabs"].([]any)[n].(obj)["name"].(string)
}

func (c *claims) ensure(code int, args ...string) result {
	c.t.Helper()
	return c.lead.expect(code, append([]string{"ensure"}, args...)...)
}

// reused 要求找到这个终端。
func (c *claims) reused(role, terminal string) result {
	c.t.Helper()
	r := c.ensure(0, role)
	same(c.t, r.pick("status", "terminal"), "ready "+terminal)
	return r
}

// unclaimed 要求没有可用的任命：不复用，也不另开。
func (c *claims) unclaimed(why string, more ...string) {
	c.t.Helper()
	r := c.ensure(1, append([]string{"lead"}, more...)...)
	if contains(c.t, r.err, why); r.out != "" {
		c.t.Fatal("失败时不应有结果", r.out)
	}
	same(c.t, c.did("tab.new"), 0)
}

func (c *claims) creates(role string) {
	c.t.Helper()
	same(c.t, c.ensure(0, role, "--dry-run").get("status"), "would_create")
}

// did 是 App 收到某种操作的次数。
func (w *world) did(action string) int {
	return strings.Count("\n"+w.text("calls"), "\ndo "+action+" ")
}

func (c *claims) record(terminal string) string {
	return c.home + "/.local/state/herdr-roles/claims/" + terminal + ".json"
}

// untouched 要求什么都没有改变。
func (c *claims) untouched() {
	c.t.Helper()
	if c.name(1) != "2" || exists(c.record("t2")) {
		c.t.Fatal("不应有改动", c.name(1))
	}
}

// edit 修改登记中的字段。
func (c *claims) edit(fields obj) {
	c.t.Helper()
	var v obj
	check(c.t, json.Unmarshal([]byte(c.slurp(c.record("t2"))), &v))
	for k, x := range fields {
		v[k] = x
	}
	check(c.t, os.WriteFile(c.record("t2"), encode(v), 0o600))
}

// process 启动一个无关的进程，用它的进程号冒充客户端。
func (c *claims) process() int {
	c.t.Helper()
	p := exec.Command("/bin/sleep", "60")
	check(c.t, p.Start())
	c.t.Cleanup(func() { p.Process.Kill(); p.Wait() })
	return p.Process.Pid
}

var (
	template = obj{"foreground": obj{"argv": []string{"claude", "--model", "opus"}}, "status": obj{"app": "claude-code"}} // 恰好符合 lead 的模板
	changed  = obj{"foreground": obj{"argv": []string{"codex", "--model", "x"}}}                                          // 启动参数不同，任命因此失效
)

func TestClaimIsFoundByBaseAndFullName(t *testing.T) {
	c := newClaims(t)
	same(t, c.me.ok("claim", "lead#helper", "--dry-run").get("status"), "would_claim")
	c.untouched()
	if exists(c.home + "/.local/state") {
		t.Fatal("预览写了状态")
	}
	r := c.me.ok("claim", "lead#helper")
	same(t, r.pick("status", "changed", "client", "launch_model", "previous_name"), "active true codex <nil> 2")
	contains(t, r.get("notice"), "不授予权限")
	same(t, []string{c.name(0), c.name(1)}, []string{"main", "lead#helper"})
	same(t, []string{mode(t, c.record("t2")).String(), mode(t, filepath.Dir(c.record("t2"))).String()}, []string{"-rw-------", "-rwx------"})
	lacks(t, c.slurp(c.record("t2")), session)
	// 模板是 Claude Opus，实际是 Codex：如实报告，不冒充模板。
	for _, name := range []string{"lead", "lead#helper"} {
		for _, more := range [][]string{nil, {"--dry-run"}} {
			r := c.ensure(0, append([]string{name}, more...)...)
			same(t, r.pick("status", "role", "terminal", "client", "launch_model", "claimed"), "ready lead#helper t2 codex <nil> true")
			if want := map[string]any{"lead": "lead"}[name]; r.val["requested"] != want {
				t.Fatal(r.val["requested"])
			}
		}
	}
	same(t, c.did("tab.new"), 0)
	// 重复执行不再改动。
	same(t, c.me.ok("claim", "lead#helper").pick("status", "changed"), "active false")
	same(t, c.did("tab.rename"), 1)
	same(t, c.me.ok("claim").get("status"), "active")
	contains(t, c.lead.ok("ls", "--dry-run").out, "lead#helper:t2（任命，codex）")
	tabs := c.lead.ok("ls", "--dry-run", "--json").val["tabs"].([]any)
	same(t, tabs[1].(obj)["claim"], obj{"terminal": "t2", "valid": true, "client": "codex", "launch_model": nil})
	if _, ok := tabs[0].(obj)["claim"]; ok {
		t.Fatal(tabs[0])
	}
	rows := c.doctor(c.lead)
	same(t, rows["任命/demo/lead#helper"]["status"], "ok")
	contains(t, rows["demo/lead"]["detail"].(string), "ready lead#helper t2")
}

// doctor 返回各项检查结果。有错误时退出码为 1。
func (w *world) doctor(c caller) map[string]obj {
	w.t.Helper()
	r := c.hr("doctor", "--json")
	out, bad := map[string]obj{}, 0
	for _, row := range r.rows {
		if row.(obj)["status"] == "error" {
			bad = 1
		}
		out[row.(obj)["item"].(string)] = row.(obj)
	}
	if len(out) == 0 || r.code != bad {
		w.t.Fatal(r.code, r.text())
	}
	return out
}

// builtin 是程序自带的卡片目录。
func (w *world) builtin() string {
	w.t.Helper()
	r := w.expect(0, "card", "dev")
	return filepath.Dir(r.val["cards"].([]any)[0].(string))
}

// 用户改过的卡优先于内置的，项目自己的卡最优先，共同约定始终一并列出。
func TestClaimListsTheCardsToRead(t *testing.T) {
	c := newClaims(t)
	builtin := c.builtin()
	common := builtin + "/common.md"
	same(t, c.me.ok("claim", "lead#helper", "--dry-run").val["cards"], []string{builtin + "/lead.md", common})
	mine := c.put(c.home+"/.agents/herdr-roles/cards/lead.md", "我的卡")
	r := c.me.ok("claim", "lead#helper")
	same(t, r.val["cards"], []string{mine, common})
	contains(t, r.get("next"), "完整读取")
	theirs := c.put(c.repo+"/roles/lead.md", "项目的卡")
	same(t, c.me.ok("claim").val["cards"], []string{theirs, common, builtin + "/lead.md"})
	// 指向别的角色的卡不采用。
	c.put(c.repo+"/roles/dev.md", "开发的卡")
	check(t, os.Remove(theirs))
	check(t, os.Symlink("dev.md", theirs))
	r = c.me.ok("claim")
	same(t, r.val["cards"], []string{mine, common})
	same(t, len(r.val["ignored"].([]any)), 1)
	check(t, os.Remove(theirs))
	c.put(theirs, "项目的卡")
	// SessionStart 之后读到的是同一份。
	contains(t, c.hook(c.me, "codex", obj{"session_id": session, "source": "resume"}), "完整读取以下规则："+theirs+"、"+common)
}

// 等待的判断看客户端启动的子进程，因此用独立的客户端进程，不受其他用例影响。
func TestStatesAndWaitingFollowTheRealClient(t *testing.T) {
	c := newClaims(t)
	client := c.start("codex")
	c.change("t2", obj{"pid": client.pid, "foreground": obj{"pid": client.pid}})
	if r := client.do("", c.me.vars(), "claim", "lead#helper"); r.code != 0 {
		t.Fatal(r.text())
	}
	for _, s := range []struct {
		state, status string
		code          int
	}{{"working", "busy", 2}, {"blocked", "blocked", 2}, {"done", "ready", 0}} {
		c.change("t2", obj{"status": obj{"state": s.state}})
		same(t, c.ensure(s.code, "lead").get("status"), s.status)
	}
	// 按实际客户端判断，而不是模板中的 Claude。
	c.tab(1, obj{"terminals": []any{obj{"terminal": "t2", "sub_agents": []any{}}}})
	c.change("t2", obj{"status": obj{"state": "working", "msg": "1 shell still running"}})
	same(t, c.ensure(2, "lead").get("status"), "busy")
	c.send("codex", order{Args: []string{c.bin + "/hc", "wait", "t3"}})
	c.until("等待命令", func() bool { return strings.Contains(c.text("hc"), "wait t3") })
	same(t, c.ensure(2, "lead").pick("status", "role"), "waiting lead#helper")
}

func TestClaimedClaudeWithBackgroundCommands(t *testing.T) {
	c := newClaims(t)
	c.add("tab3", "3", "t3", "claude", "claude", "--model", "other").ok("claim", "reviewer#x") // 模板是 Codex，实际是 Claude
	c.tab(2, obj{"terminals": []any{obj{"terminal": "t3", "sub_agents": []any{}}}})
	c.change("t3", obj{"status": obj{"state": "working", "msg": "2 shells still running"}})
	same(t, c.ensure(0, "reviewer").pick("status", "background", "client", "claimed"), "ready 2 claude true")
	c.change("t3", obj{"foreground": obj{"argv": []string{"claude"}}}) // 任命失效后不因状态文字变成可用
	c.ensure(1, "reviewer")
}

func TestOnlyTheSessionItselfCanClaim(t *testing.T) {
	c := newClaims(t)
	c.change("t2", obj{"foreground": obj{"pid": c.process()}})
	c.me.refused("只能为自己登记", "claim", "lead#helper") // 冒用别的终端编号
	c.change("t2", obj{"foreground": obj{"pid": os.Getpid()}})
	// 会话里嵌套启动的另一个客户端不能代替外层会话。
	c.link("codex")
	r := c.nested(c.me, "", "claim", "lead#helper")
	if contains(t, r.text(), "嵌套启动"); r.code != 1 {
		t.Fatal(r.code)
	}
	for terminal, why := range map[string]string{"": "HC_TERMINAL_ID", "t5": "not_found"} {
		caller{c.world, terminal, session, c.repo}.refused(why, "claim", "lead#helper")
	}
	c.untouched()
}

// nested 由嵌套的 codex 启动 hr。
func (c *claims) nested(who caller, in string, args ...string) result {
	c.t.Helper()
	return c.run(c.repo, in, who.vars(), append([]string{c.bin + "/codex", "run", c.bin + "/hr"}, args...)...)
}

func TestRefusalsChangeNothing(t *testing.T) {
	c := newClaims(t)
	for _, s := range []struct {
		why  string
		args []string
	}{{"角色#任务简称", []string{"lead"}}, {"角色#任务简称", []string{"lead#"}}, {"角色#任务简称", []string{"../x#y"}}, {"角色#任务简称", []string{"lead#a b"}},
		{"未定义角色", []string{"owner#x"}}, {"用法", []string{"lead#a", "lead#b"}}, {"", []string{"lead#a", "--force"}}} {
		c.me.refused(s.why, append([]string{"claim"}, s.args...)...)
	}
	good := c.read("t2")
	for _, s := range []struct {
		why  string
		with obj
	}{{"身份不一致", obj{"labels": obj{"herdr.tab": "elsewhere"}}}, {"客户端", obj{"status": obj{"app": "claude-code"}}},
		{"客户端", obj{"foreground": obj{"argv": []string{"zsh"}}}}, {"不可用", obj{"state": "finished"}}} {
		c.change("t2", s.with)
		c.me.refused(s.why, "claim", "lead#helper")
		c.write("t2", good)
	}
	app := c.read("app")
	for why, edit := range map[string]func(s obj){
		"多个终端": func(s obj) { c.both(s, obj{"terminal": "t8"}) },
		"同名": func(s obj) {
			s["tabs"] = append(s["tabs"].([]any), obj{"id": "x", "name": "lead#helper", "terminals": []any{obj{"terminal": "t8"}}})
		},
		"名称不一致": func(s obj) { s["name"] = "other" },
		"目标机器":  func(s obj) { s["machine"] = "lab" },
	} {
		c.app1(edit)
		c.me.refused(why, "claim", "lead#helper")
		c.write("app", app)
	}
	c.project()["exclude_roles"] = []string{"lead"}
	c.save()
	c.me.refused("未定义角色", "claim", "lead#helper")
	c.untouched()
	same(t, c.did("tab.rename"), 0)
}

// both 给第二个 Tab 再加一个终端。
func (c *claims) both(s obj, pane obj) {
	tab := s["tabs"].([]any)[1].(obj)
	tab["terminals"] = append(tab["terminals"].([]any), pane)
}

func TestRenameFailures(t *testing.T) {
	c := newClaims(t)
	for _, mode := range []string{"fail", "ignore"} {
		c.mode(mode)
		c.me.refused("改名没有生效", "claim", "lead#helper")
		c.untouched()
	}
	// 命令报错但其实已经改名：以回读为准。
	c.mode("late")
	same(t, c.me.ok("claim", "lead#helper").val["changed"], true)
	c.reused("lead", "t2")
}

func TestConflictsDuringRenameAreUndone(t *testing.T) {
	for mode, why := range map[string]string{"duplicate": "同名", "replaced": "客户端已退出", "reborn": "终端已结束或更换"} {
		t.Run(mode, func(t *testing.T) {
			c := newClaims(t)
			c.mode(mode)
			c.me.refused(why, "claim", "lead#helper")
			if c.name(1) != "7" || exists(c.record("t2")) {
				t.Fatal("没有还原", c.name(1))
			}
		})
	}
}

func TestInterruptedClaimIsNotValidAndCanBeRetried(t *testing.T) {
	c := newClaims(t)
	c.mode("crash")
	same(t, c.me.hr("claim", "lead#helper").code, -1)
	same(t, c.name(1), "lead#helper")
	c.unclaimed("没有完成")
	c.me.expect(2, "claim")
	c.mode("ok")
	same(t, c.me.ok("claim", "lead#helper").pick("status", "previous_name"), "active 2")
	c.reused("lead", "t2")
	// 中断后也可以直接撤销。
	c.me.ok("claim", "--revoke")
	c.mode("crash")
	c.me.hr("claim", "lead#helper")
	c.mode("ok")
	c.revoked("revoked", "7")
}

// revoked 撤销任命，并核对结果和还原后的名称。
func (c *claims) revoked(status, name string) {
	c.t.Helper()
	r := c.me.ok("claim", "--revoke")
	if same(c.t, r.get("status"), status); c.name(1) != name || exists(c.record("t2")) {
		c.t.Fatal(c.name(1), r.text())
	}
}

// held 占住一个锁文件，返回放开它的函数。
func (w *world) held(file string) func() {
	w.t.Helper()
	check(w.t, os.MkdirAll(filepath.Dir(file), 0o700))
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	check(w.t, err)
	check(w.t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	return func() { f.Close() }
}

// slot 是某个角色在 Space 中的状态文件，不含扩展名。
func (w *world) slot(space, role string) string {
	return fmt.Sprintf("%s/.local/state/herdr-roles/%x", w.home, sha256.Sum256([]byte(space+"\x00"+role)))
}

func TestClaimsAndCreationExcludeEachOther(t *testing.T) {
	c := newClaims(t)
	for _, name := range []string{"lead", "lead#helper"} {
		release := c.held(c.slot("s1", name) + ".lock")
		c.me.refused("另一调用", "claim", "lead#helper")
		release()
	}
	c.untouched()
}

// 多实例与旧标签

func TestSecondClaimAndOtherRoles(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	c.me.refused("--revoke", "claim", "dev#x")
	c.me.refused("--revoke", "claim", "lead#other")
	same(t, c.name(1), "lead#helper")
	c.revoked("revoked", "7") // 编号名称还原为未命名
	c.revoked("none", "7")
	c.me.ok("claim", "dev#x")
	c.reused("dev", "t2")
}

func candidates(r result, keys ...string) (out []string) {
	all, _ := r.val["candidates"].([]any)
	for _, v := range all {
		out = append(out, pick(v.(obj), keys...))
	}
	return out
}

func TestSeveralInstancesAreAmbiguous(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	second := c.add("tab3", "3", "t3", "claude")
	second.ok("claim", "lead#second")
	r := c.ensure(2, "lead")
	same(t, r.get("status"), "ambiguous")
	same(t, candidates(r, "role", "terminal", "client"), []string{"lead#helper t2 codex", "lead#second t3 claude"})
	same(t, c.ensure(2, "lead", "--focus").get("status"), "ambiguous")
	c.reused("lead#second", "t3")
	c.lead.refused("多个可用会话", "lead", "--dry-run")
	// 模板启动的 lead 与任命的 lead 并存，同样需要指定。
	second.ok("claim", "--revoke")
	c.add("tab4", "lead", "t4", "claude", "claude", "--model", "opus")
	same(t, candidates(c.ensure(2, "lead"), "terminal"), []string{"t4", "t2"})
	// 同名 Tab 不可用时，唯一有效的任命仍可使用。
	c.change("t4", obj{"foreground": obj{"argv": []string{"claude", "--model", "other"}}})
	same(t, c.reused("lead", "t2").val["ignored"], []string{"lead"})
	same(t, c.did("tab.new"), 0)
}

func TestNamesWithoutAClaimNeedTheTemplate(t *testing.T) {
	c := newClaims(t)
	c.add("tab3", "lead#old", "t3", "codex") // 手工改名的 Codex
	c.unclaimed("不是预期 agent")
	contains(t, c.ensure(1, "lead#old").err, "不是预期 agent")
	c.change("t3", obj{"status": obj{"app": "claude-code"}, "foreground": obj{"argv": []string{"claude", "--model", "other"}}})
	c.unclaimed("启动参数不符")
	// 按模板启动的实例沿用原规则。
	c.change("t3", template)
	r := c.reused("lead", "t3")
	same(t, r.pick("requested", "claimed"), "lead <nil>")
	// 有效任命与来历不明的同名标签并存：只用前者，并指出后者。
	c.change("t3", obj{"foreground": obj{"argv": []string{"claude"}}})
	c.me.ok("claim", "lead#helper")
	same(t, c.reused("lead", "t2").val["ignored"], []string{"lead#old"})
}

func TestSeveralUnusableNamesStillBlockCreation(t *testing.T) {
	c := newClaims(t)
	c.add("tab3", "lead#a", "t3", "codex")
	c.add("tab4", "lead#b", "t4", "codex")
	c.unclaimed("lead#a")
	c.unclaimed("lead#b")
}

func TestPendingCreationSurvivesAClaim(t *testing.T) {
	c := newClaims(t)
	same(t, c.ensure(0, "lead").get("status"), "starting")
	c.me.ok("claim", "lead#helper")
	c.reused("lead", "t2")
	c.me.ok("claim", "--revoke")
	contains(t, c.ensure(1, "lead").err, "禁止重复创建")
	same(t, c.did("tab.new"), 1)
}

func TestStaleNameStaysStaleWhenANewClaimFails(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	c.change("t2", template) // 新会话恰好符合模板
	c.mode("fail")
	later := c.me.as(another)
	later.refused("改名没有生效", "claim", "dev#x")
	c.unclaimed("任命已失效")
	// 改名命令执行前被中断，名称仍是旧的，登记已是新的。
	c.mode("killed")
	same(t, later.hr("claim", "dev#x").code, -1)
	same(t, c.name(1), "lead#helper")
	c.unclaimed("已被新的任命取代")
	c.mode("ok")
	same(t, later.ok("claim", "dev#x").get("previous_name"), "2")
	c.revoked("revoked", "7")
}

func TestRemoteTabsAreRefused(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	c.app1(func(s obj) { s["machine"] = "lab" })
	c.me.refused("目标机器", "claim", "--revoke")
	same(t, c.name(1), "lead#helper")
}

func TestExistingTemplateBehaviourIsKept(t *testing.T) {
	c := newClaims(t)
	c.add("tab3", "dev", "t3", "claude")
	c.add("tab4", "dev#crop", "t4", "claude")
	r := c.reused("dev", "t3")
	same(t, r.val, obj{"status": "ready", "created": false, "role": "dev", "space": "s1", "tab": "tab3", "terminal": "t3", "created_ms": 1003, "agent_state": "idle", "folder": c.repo})
	c.reused("dev#crop", "t4")
	c.creates("dev#new")
	same(t, c.ensure(0, "reviewer").get("status"), "starting")
	// 其他 worktree 中的并行实例不影响在本目录新建。
	c.add("tab5", "lead#crop", "t5", "claude", "claude", "--model", "opus")
	c.change("t5", obj{"foreground": obj{"cwd": c.git(c.home + "/worktree")}})
	c.creates("lead")
}

// 失效

func TestClaimEndsWithItsProcessAndPlace(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	good, app, saved := c.read("t2"), c.read("app"), c.slurp(c.record("t2"))
	c.reused("lead", "t2")
	for what, with := range map[string]obj{
		"换了客户端进程":  {"foreground": obj{"pid": c.process()}},
		"换成模板客户端":  template,
		"启动参数不同":   changed,
		"退回 shell": {"foreground": obj{"argv": []string{"/bin/zsh", "-li"}}, "status": obj{"app": nil}},
	} {
		t.Log(what)
		c.change("t2", with)
		c.unclaimed("任命已失效")
		contains(t, c.ensure(1, "lead#helper").err, "任命已失效")
		contains(t, c.lead.ok("ls", "--dry-run").out, "lead#helper:t2（任命已失效）")
		c.write("t2", good)
	}
	// PID 被重新使用：编号相同，启动时间不同。
	c.edit(obj{"client_started": "Thu Jan 1 00:00:00 1970"})
	c.unclaimed("进程已更换")
	check(t, os.WriteFile(c.record("t2"), []byte(saved), 0o600))
	c.write("server", obj{"core": obj{"id": "core2"}})
	c.unclaimed("core 已更换")
	c.write("server", obj{"core": obj{"id": "core1"}})
	// 终端地址被重新使用时，旧登记与它无关，按模板核验。
	c.change("t2", obj{"created_ms": 5})
	c.unclaimed("不是预期 agent")
	c.write("t2", good)
	// 用户改名后不再是该角色。
	c.tab(1, obj{"name": "notes"})
	c.creates("lead")
	c.write("app", app)
	c.tab(1, obj{"name": "lead#moved"})
	c.unclaimed("")
}

func TestSuccessorCanCleanUpOrBeAppointed(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	later := c.me.as(another)
	c.change("t2", changed) // 同一终端里重启后的会话，启动参数已不同
	same(t, later.hr("claim").get("status"), "invalid")
	same(t, later.ok("claim", "lead#helper").pick("changed", "previous_name", "launch_model"), "true 2 x")
	c.change("t2", obj{"foreground": obj{"argv": []string{"codex"}}})
	c.revoked("revoked", "7")
	c.creates("lead")
}

func TestRevokeRestoresTheName(t *testing.T) {
	c := newClaims(t)
	c.tab(1, obj{"name": "notes"})
	c.me.ok("claim", "lead#helper")
	c.revoked("revoked", "notes")
	// 改名失败时任命已经失效，名称可稍后重试。
	c.me.ok("claim", "lead#helper")
	c.mode("ignore")
	c.me.refused("名称未能还原", "claim", "--revoke")
	c.unclaimed("任命已结束")
	c.mode("ok")
	c.revoked("revoked", "notes")
	// 原名称已被占用时不制造重名。
	c.me.ok("claim", "lead#helper")
	c.add("tab3", "notes", "t3", "claude")
	c.revoked("revoked", "7")
	// 用户已改过名称时不再改动。
	c.me.ok("claim", "lead#helper")
	c.tab(1, obj{"name": "mine"})
	c.revoked("revoked", "mine")
	// 别的终端不能撤销。
	c.me.ok("claim", "lead#helper")
	same(t, c.lead.ok("claim", "--revoke").get("status"), "none")
	c.reused("lead", "t2")
}

func TestUntrustedRecords(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	path := c.record("t2")
	text := c.slurp(path)
	back := func() { check(t, os.WriteFile(path, []byte(text), 0o600)) }
	for _, bad := range []string{"{", "[]"} {
		check(t, os.WriteFile(path, []byte(bad), 0o600))
		c.unclaimed("不可信")
	}
	for _, bad := range []obj{{"client_pid": "1"}, {"terminal": "t1"}} {
		back()
		c.edit(bad)
		c.unclaimed("不可信")
	}
	back()
	check(t, os.Chmod(path, 0o644))
	c.unclaimed("不可信")
	check(t, os.Chmod(path, 0o600))
	check(t, os.Rename(path, c.root+"/copy"))
	check(t, os.Symlink(c.root+"/copy", path))
	c.unclaimed("不可读")
	check(t, os.Rename(c.root+"/copy", path))
	check(t, os.Chmod(filepath.Dir(path), 0o755))
	c.unclaimed("私有目录")
	check(t, os.Chmod(filepath.Dir(path), 0o700))
	// 复制到别的终端不生效。
	c.add("tab3", "lead#copy", "t3", "codex")
	c.edit(obj{"terminal": "t3", "created_ms": 1003, "target": "lead#copy"})
	check(t, os.Rename(path, c.record("t3")))
	contains(t, c.ensure(1, "lead#copy").err, "位置已改变")
}

// 会话钩子

// hook 触发一次 SessionStart，返回给客户端的说明。
func (c *claims) hook(who caller, kind string, payload obj) string {
	c.t.Helper()
	payload["hook_event_name"] = "SessionStart"
	return c.said(c.run(c.repo, string(encode(payload)), who.vars(), c.bin+"/hr", "hook", kind))
}

func (w *world) said(r result) string {
	w.t.Helper()
	if r.code != 0 {
		w.t.Fatal(r.code, r.text())
	}
	out, _ := r.val["hookSpecificOutput"].(obj)
	s, _ := out["additionalContext"].(string)
	return s
}

func (c *claims) starts(session, source string) string {
	c.t.Helper()
	return c.hook(c.me.as(session), "codex", obj{"session_id": session, "source": source})
}

// 与任命无关的位置不可用时，换了对话仍要让旧任命失效，也要改为登记新对话。子 agent 不影响它。
func TestUnusableLocationStillEndsTheClaim(t *testing.T) {
	c := newClaims(t)
	child := c.home + "/scratch/child"
	check(t, os.MkdirAll(child, 0o755))
	c.me.ok("claim", "lead#helper")
	hook := func(session string, more obj) string {
		payload := obj{"hook_event_name": "SessionStart", "session_id": session, "source": "clear"}
		for k, v := range more {
			payload[k] = v
		}
		return c.said(c.run(c.repo, string(encode(payload)), append(c.me.as(session).vars(), "CLAUDE_CONFIG_DIR="+child+"/.."), c.bin+"/hr", "hook", "codex"))
	}
	check(t, os.Remove(child))
	same(t, hook(another, obj{"agent_id": "a"}), "")
	contains(t, hook(session, nil), "CLAUDE_CONFIG_DIR") // 同一对话
	same(t, c.ensure(0, "lead", "--dry-run").val["claimed"], true)
	contains(t, hook(another, nil), "不要认领")
	check(t, os.Mkdir(child, 0o755))
	c.unclaimed("对话已更换")
}

func TestHookFollowsTheConversation(t *testing.T) {
	c := newClaims(t)
	same(t, c.starts(session, "startup"), "")
	c.me.ok("claim", "lead#helper")
	for _, source := range []string{"compact", "resume"} {
		text := c.starts(session, source)
		contains(t, text, "用户在本会话中直接任命")
		lacks(t, text, "不要认领")
		lacks(t, text, "opus")
	}
	// 嵌套客户端既不能得到角色，也不能结束外层任命。
	c.link("codex")
	in := string(encode(obj{"hook_event_name": "SessionStart", "session_id": another, "source": "startup"}))
	contains(t, c.said(c.nested(c.me, in, "hook", "codex")), "嵌套")
	contains(t, c.said(c.nested(c.me, in, "hook", "claude")), "不要认领")
	c.hook(c.me.as(another), "codex", obj{"session_id": another, "agent_id": "sub"})
	c.reused("lead", "t2")
	// 同一进程开始新对话，任命结束。回到原对话也不会恢复。
	contains(t, c.starts(another, "clear"), "没有继承该角色")
	c.unclaimed("对话已更换")
	contains(t, c.starts(session, "resume"), "没有继承该角色")
	c.me.ok("claim", "lead#helper")
	contains(t, c.starts(session, "compact"), "直接任命")
}

func TestSubagentsGetNoRole(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	for _, more := range []obj{{"agent_id": "sub"}, {"agent_type": "subagent"}} {
		more["session_id"], more["source"] = another, "startup"
		same(t, c.hook(c.me, "codex", more), "")
	}
	// 以自定义 agent 启动的主会话不是子 agent。
	contains(t, c.hook(c.me, "codex", obj{"session_id": session, "source": "compact", "agent_type": "custom"}), "直接任命")
	c.reused("lead", "t2")
}

func TestSessionIDFields(t *testing.T) {
	for _, field := range []string{"session_id", "sessionId", "thread_id"} {
		t.Run(field, func(t *testing.T) {
			c := newClaims(t)
			for _, s := range []struct{ source, session, want string }{{"compact", session, "直接任命"}, {"resume", session, "直接任命"}, {"startup", another, "对话已更换"}, {"clear", another, "对话已更换"}} {
				c.starts(session, "startup") // 从原对话开始
				c.me.ok("claim", "lead#helper")
				contains(t, c.hook(c.me, "codex", obj{field: s.session, "source": s.source}), s.want)
				c.me.as(s.session).ok("claim", "--revoke")
			}
			// 没有对话编号时，只有压缩上下文视为同一对话。
			c.starts(session, "startup")
			c.me.ok("claim", "lead#helper")
			contains(t, c.hook(c.me, "codex", obj{"source": "compact"}), "直接任命")
			contains(t, c.hook(c.me, "codex", obj{"source": "startup"}), "对话已更换")
		})
	}
}

func TestReturningToTheOldConversationDoesNotRestore(t *testing.T) {
	c := newClaims(t)
	// 启用 hook 后，首次触发可能仍在原对话，也可能已是新对话。
	for first, source := range map[string]string{session: "compact", another: "startup"} {
		c.me.ok("claim", "lead#helper")
		c.starts(first, source)
		c.starts(another, "clear")
		c.unclaimed("对话已更换")
		lacks(t, c.starts(session, "resume"), "直接任命")
		c.unclaimed("对话已更换")
		c.me.ok("claim", "--revoke")
	}
}

// 看不出对话是否更换时，新对话仍可清理旧任命，或接受新的任命。
func TestNewConversationWithoutTheHook(t *testing.T) {
	c := newClaims(t)
	later := c.me.as(another)
	c.me.ok("claim", "lead#helper")
	same(t, later.hr("claim").get("reason"), "对话已更换")
	same(t, later.ok("claim", "--revoke").get("status"), "revoked")
	later.ok("claim", "lead#helper")
	same(t, c.me.ok("claim", "dev#x").val["changed"], true)
	c.reused("dev", "t2")
}

func TestUnverifiableHookEndsTheClaim(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	c.edit(obj{"client_pid": c.process()}) // hook 不是由受命的进程启动
	contains(t, c.starts(session, "compact"), "没有继承该角色")
	c.edit(obj{"client_pid": os.Getpid()})
	c.unclaimed("无法核实当前对话")
	contains(t, c.starts(session, "compact"), "没有继承该角色") // 之后核实成功也不恢复
	c.me.ok("claim", "lead#helper")
	c.reused("lead", "t2")
}

// 并发

// background 在后台运行 hr，返回等待它结束的函数。
func (c *claims) background(who caller, in string, env []string, args ...string) func() result {
	c.t.Helper()
	p, out, errs := c.command(c.repo, in, append(who.vars(), env...), append([]string{c.bin + "/hr"}, args...)...)
	check(c.t, p.Start())
	done := make(chan struct{})
	go func() { p.Wait(); close(done) }()
	c.t.Cleanup(func() { p.Process.Kill(); <-done })
	return func() result {
		<-done
		return parse(result{code: p.ProcessState.ExitCode(), out: out.String(), err: errs.String()})
	}
}

func (c *claims) paused() { c.t.Helper(); c.until("停住", func() bool { return c.has("paused") }) }

func (c *claims) release() { c.put(c.dir+"/release", "") }

func TestOneTerminalHandlesOneClaimAtATime(t *testing.T) {
	c := newClaims(t)
	c.mode("pause")
	first := c.background(c.me, "", nil, "claim", "lead#x")
	c.paused()
	c.me.refused("另一调用", "claim", "dev#y")
	c.me.refused("另一调用", "claim", "--revoke")
	c.release()
	if r := first(); r.code != 0 {
		t.Fatal(r.text())
	}
	same(t, c.name(1), "lead#x")
	c.reused("lead", "t2")
}

func TestNewConversationWaitsForARunningClaim(t *testing.T) {
	c := newClaims(t)
	c.mode("pause")
	first := c.background(c.me, "", nil, "claim", "lead#x")
	c.paused()
	hook := c.background(c.me, string(encode(obj{"session_id": another, "source": "clear"})), nil, "hook", "codex")
	over := make(chan result, 1)
	go func() { over <- hook() }()
	select { // hook 应当一直等任命完成
	case r := <-over:
		t.Fatal("没有等待", r)
	case <-time.After(500 * time.Millisecond):
	}
	c.release()
	same(t, first().code, 0)
	contains(t, c.said(<-over), "没有继承该角色")
	c.unclaimed("对话已更换")
}

func TestClaimsDoNotChangeWhileAHookReadsThem(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#x")
	hook := c.background(c.me, string(encode(obj{"session_id": session, "source": "compact"})), []string{"PAUSE=1"}, "hook", "codex")
	c.paused()
	c.me.refused("另一调用", "claim", "--revoke")
	c.me.refused("另一调用", "claim", "lead#x")
	c.release()
	contains(t, c.said(hook()), "直接任命")
	c.revoked("revoked", "7")
}

// 位置与目录

func TestClaimStaysWithItsRepository(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	other := c.git(c.home + "/other")
	move := func(dir string, names ...string) {
		for _, n := range names {
			c.change(n, obj{"foreground": obj{"cwd": dir}})
		}
	}
	move(other, "t2")
	c.unclaimed("不是任命时的仓库")
	contains(t, c.starts(session, "compact"), "没有继承")
	move(other, "t1") // 双方一起移动也不行
	c.unclaimed("不是任命时的仓库", "--dry-run")
	move(c.repo, "t1", "t2")
	c.reused("lead", "t2")
	// 项目后来排除了这个角色。
	c.project()["exclude_roles"] = []string{"lead"}
	c.save()
	contains(t, c.me.hr("claim").text(), "没有这个角色")
	same(t, c.listed(), false)
	c.ensure(1, "lead")
}

// listed 是 hr ls 中第二个 Tab 的任命是否有效。
func (c *claims) listed() any {
	c.t.Helper()
	return c.lead.ok("ls", "--dry-run", "--json").val["tabs"].([]any)[1].(obj)["claim"].(obj)["valid"]
}

func TestAllViewsAgree(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	good := c.read("t2")
	for _, with := range []obj{{"state": "finished"}, {"labels": obj{"herdr.tab": "elsewhere"}}, {"address": "t3"}, {"foreground": obj{"cwd": c.root}}} {
		t.Log(with)
		c.change("t2", with)
		c.ensure(1, "lead")
		same(t, c.listed(), false)
		rows := c.doctor(c.lead)
		same(t, []any{rows["demo/lead"]["status"], rows["任命/demo/lead#helper"]["status"]}, []string{"error", "warn"})
		c.write("t2", good)
	}
}

func TestRevokeLeavesOtherPanesAlone(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	app := c.read("app")
	c.app1(func(s obj) { c.both(s, obj{"terminal": "t8"}) })
	before := c.did("tab.rename")
	c.me.refused("多个终端，未改名", "claim", "--revoke")
	same(t, []any{c.name(1), c.did("tab.rename")}, []any{"lead#helper", before})
	c.write("app", app)
	c.unclaimed("任命已结束")
	c.revoked("revoked", "7")
}

// 中断与新建入口

func TestUnfinishedClaimBlocksCreation(t *testing.T) {
	c := newClaims(t)
	c.mode("killed")
	same(t, c.me.hr("claim", "lead#helper").code, -1)
	same(t, c.name(1), "2")
	c.unclaimed("没有完成")
	contains(t, c.ensure(1, "lead#helper").err, "没有完成")
	c.creates("dev")
	// 受命进程已退出时，这次任命不可能再完成，不再阻止新建。
	gone := exec.Command("/usr/bin/true")
	check(t, gone.Run())
	c.edit(obj{"client_pid": gone.Process.Pid})
	c.creates("lead")
	c.edit(obj{"client_pid": os.Getpid()})
	c.revoked("revoked", "2")
	c.creates("lead")
}

func TestRevokingAnUnfinishedReclaimClearsTheStaleName(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	c.change("t2", template)
	c.mode("killed")
	same(t, c.me.hr("claim", "dev#x").code, -1)
	c.mode("ignore")
	c.me.refused("未能还原", "claim", "--revoke")
	c.unclaimed("已失效")
	c.mode("ok")
	c.revoked("revoked", "7")
	c.creates("lead")
}

// 新开和原地启动遵守同样的规则。
func TestEveryEntryUsesTheSameRules(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	good := c.read("t2")
	c.change("t2", changed)
	c.lead.refused("已失效", "ensure", "lead")
	c.lead.refused("已失效", "lead", "--dry-run")
	c.write("t2", good)
	c.add("tab3", "lead#old", "t3", "codex") // 有效与来历不明并存
	contains(t, c.lead.ok("lead", "--dry-run").out, "tab.select --id tab2")
	c.me.ok("claim", "--revoke")
	c.lead.refused("不是预期 agent", "lead", "--dry-run")
	c.lead.refused("不是预期 agent", "ensure", "lead")
	same(t, c.did("tab.new"), 0)
	// 在失效标签自己的 Tab 里，用户仍可原地启动模板。
	contains(t, caller{c.world, "t3", session, c.repo}.ok("lead", "--dry-run").out, "tab.rename --id tab3 --name lead")
	// 没有冲突时照常新建。
	c.drop()
	same(t, c.ensure(0, "lead").get("status"), "starting")
	same(t, c.did("tab.new"), 1)
}

func TestSwitchingFollowsTheSameRules(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	c.add("tab3", "lead", "t3", "claude", "claude", "--model", "opus")
	same(t, c.ensure(2, "lead").get("status"), "ambiguous")
	c.lead.refused("多个可用会话", "lead", "--dry-run")
	contains(t, c.lead.ok("lead#helper", "--dry-run").out, "tab.select --id tab2")
	c.starts(another, "clear")
	c.ensure(1, "lead#helper")
	c.lead.refused("已失效", "lead#helper", "--dry-run")
	contains(t, c.lead.ok("lead", "--dry-run").out, "tab.select --id tab3")
	// 实际切换时先选 Space 再选 Tab，不改名也不新建。
	before := c.did("tab.rename")
	c.lead.ok("lead")
	if got := c.text("calls"); !strings.HasSuffix(got, "do space.select --id s1\ndo tab.select --id tab3\n") || c.did("tab.rename") != before || c.did("tab.new") != 0 {
		t.Fatal(got)
	}
	same(t, c.ensure(0, "lead", "--focus").pick("status", "terminal"), "ready t3")
	// 没有任命的同名 Tab 已退出时，仍可切过去查看。
	c.change("t3", obj{"foreground": obj{"argv": []string{"zsh"}}, "status": obj{"app": nil}})
	c.me.ok("claim", "--revoke")
	contains(t, c.lead.ok("lead", "--dry-run").out, "tab.select --id tab3")
}

func TestLeftoverRecordsDoNotChangeTemplateRules(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	c.add("tab3", "lead", "t3", "claude", "claude", "--model", "opus")
	// 终端换代后地址相同，新客户端按模板启动。
	c.change("t2", template)
	c.change("t2", obj{"created_ms": 7})
	if r := c.reused("lead", "t3"); r.val["ignored"] != nil {
		t.Fatal(r.out)
	}
	c.reused("lead#helper", "t2")
	// 登记与现在的名称无关时也不影响。
	c.change("t2", obj{"created_ms": 1002})
	c.tab(1, obj{"name": "lead#other"})
	c.reused("lead", "t3")
}

func TestMalformedInstanceNames(t *testing.T) {
	c := newClaims(t)
	for _, name := range []string{"lead#", "lead#a#b", "lead#a b", "lead#助手"} {
		c.reset()
		c.add("tab3", name, "t3", "claude", "claude", "--model", "opus")
		c.unclaimed("不是有效的实例名称")
	}
}

func TestRestartedClientDoesNotInherit(t *testing.T) {
	c := newClaims(t)
	c.me.ok("claim", "lead#helper")
	c.change("t2", template) // 即使恰好与模板一致
	text := c.hook(c.me, "claude", obj{"session_id": session, "source": "startup"})
	contains(t, text, "没有继承该角色")
	lacks(t, text, "当前角色模板")
}
