package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/ledger"
	owner "github.com/ljh740/outrider/internal/project"
)

// 命令入口、注册表位置、角色卡和 SessionStart 提示。

func (w *world) registryFile() string { return w.home + "/.agents/herdr-roles/roles.json" }

func TestVersionAndHelpTouchNothing(t *testing.T) {
	w := newWorld(t)
	before := w.tree()
	if out := w.expect(0, "--version").out; !regexp.MustCompile(`^hr \S+\n$`).MatchString(out) {
		t.Fatal(out)
	}
	for _, args := range [][]string{{"--help"}, {"-h"}, {"ls", "--help"}, {"setup", "--help"}} {
		contains(t, w.expect(0, args...).out, "hr ")
	}
	same(t, w.tree(), before)
	if exists(w.home + "/.local") {
		t.Fatal("写了状态")
	}
}

func TestMissingRegistryNamesThePath(t *testing.T) {
	w := newWorld(t)
	before := w.tree()
	for _, args := range [][]string{{"ls"}, {"writer"}, {"ensure", "writer"}, {"doctor"}} {
		r := w.expect(1, args...)
		contains(t, r.text(), w.registryFile())
		contains(t, r.text(), "hr init")
	}
	custom := w.home + "/elsewhere/roles.json"
	contains(t, w.run(w.home, "", []string{"HERDR_ROLES_REGISTRY=" + custom}, w.bin+"/hr", "ls").err, custom)
	// 空的环境变量等于没有设置。
	contains(t, w.run(w.home, "", []string{"HERDR_ROLES_REGISTRY=", "HERDR_ROLES_STATE_DIR="}, w.bin+"/hr", "ls").err, w.registryFile())
	same(t, w.tree(), before)
}

type registryDoc struct {
	Roles map[string]struct {
		Kind string
		Argv []string
	}
}

func (w *world) registry(file string) (v registryDoc) {
	w.t.Helper()
	check(w.t, json.Unmarshal([]byte(w.slurp(file)), &v))
	return v
}

func (v registryDoc) argv() map[string]string {
	out := map[string]string{}
	for name, r := range v.Roles {
		out[name] = strings.Join(r.Argv, " ")
	}
	return out
}

func TestInitCreatesOnceAndNeverOverwrites(t *testing.T) {
	w := newWorld(t)
	path := w.registryFile()
	w.expect(0, "init")
	same(t, mode(t, path).String(), "-rw-------")
	same(t, w.registry(path).argv(), map[string]string{"lead": "claude", "dev": "claude", "reviewer": "codex --no-daemon", "designer": "claude", "advisor": "claude"})
	w.put(path, `{"roles": {"mine": {}}}`)
	w.expect(1, "init")
	same(t, w.slurp(path), `{"roles": {"mine": {}}}`)
	check(t, os.Remove(path))
	check(t, os.Symlink(w.home+"/nowhere", path))
	w.expect(1, "init")
	if exists(w.home + "/nowhere") {
		t.Fatal("沿失效的链接写了文件")
	}
	if r := w.run(w.home, "", []string{"HERDR_ROLES_REGISTRY=~/other/roles.json"}, w.bin+"/hr", "init"); r.code != 0 || !exists(w.home+"/other/roles.json") {
		t.Fatal(r.text())
	}
}

func TestInitUsesTheOnlyClient(t *testing.T) {
	w := newWorld(t)
	w.script("claude", "")
	out := w.expect(0, "init").out
	same(t, w.registry(w.registryFile()).argv(), map[string]string{"lead": "claude", "dev": "claude", "reviewer": "claude", "designer": "claude", "advisor": "claude"})
	if !regexp.MustCompile("没有检测到 codex.*更换").MatchString(out) {
		t.Fatal(out)
	}
}

func TestPublicExampleIsValid(t *testing.T) {
	c := newRoles(t)
	data, err := os.ReadFile("../../examples/hr-roles.json")
	check(t, err)
	var v obj
	check(t, json.Unmarshal(data, &v))
	for _, p := range v["projects"].([]any) {
		if p := p.(obj); p["name"] == "demo" {
			p["root"] = c.repo
			c.app1(func(s obj) { s["name"] = p["spaces"].([]any)[0] })
		}
	}
	c.registry = v
	c.save()
	out := c.lead.ok("ls", "--dry-run", "--json").val["roles"].(obj)
	same(t, out["dev"].(obj)["duty"], "实现与自测")
	c.link("claude", "codex", "devin")
	for name := range out {
		same(t, c.ensure(0, name+"#example", "--dry-run").get("status"), "would_create")
	}
}

// 旧版 Codex 不认识 --no-daemon，会立即退出。确认不支持时不启动，不能确认时照常。
func TestOldCodexIsExplainedBeforeStarting(t *testing.T) {
	for body, refused := range map[string]bool{"echo 'Usage: codex'; echo '  -m, --model <MODEL>'": true, "echo '      --no-daemon'": false, "exit 1": false} {
		t.Run(body, func(t *testing.T) {
			c := newRoles(t)
			c.script("codex", body)
			check(t, os.Remove(c.registryFile()))
			c.expect(0, "init")
			argv := "codex --no-daemon"
			if refused {
				argv = "codex"
			}
			same(t, c.registry2(), argv)
			c.claims.registry = obj{"roles": obj{"reviewer": obj{"kind": "codex", "argv": []string{"codex", "--no-daemon"}}}}
			c.save()
			for _, args := range [][]string{{"ensure", "reviewer", "--dry-run"}, {"reviewer", "--dry-run"}} {
				r := c.lead.hr(args...)
				if refused {
					contains(t, r.err, "请更新 Codex")
				} else if r.code != 0 {
					t.Fatal(r.text())
				}
			}
		})
	}
}

func (c roles) registry2() string {
	return c.world.registry(c.registryFile()).argv()["reviewer"]
}

// 角色卡

// asRole 让 t2 是以这个角色名启动的 Claude，返回在其中触发 SessionStart 的函数。
func asRole(t *testing.T, role string) (*claims, func(env ...string) string) {
	c := newClaims(t)
	c.registry = obj{"roles": obj{role: obj{"kind": "claude", "argv": []string{"claude"}}}}
	c.save()
	c.tab(1, obj{"name": role})
	c.terminal("t2", "tab2", "claude")
	return c, func(env ...string) string {
		t.Helper()
		return c.said(c.run(c.repo, "{}", append(c.me.vars(), env...), c.bin+"/hr", "hook", "claude"))
	}
}

// files 取出提示中要求完整读取的文件。
func rules(t *testing.T, text string) []string {
	t.Helper()
	contains(t, text, "完整读取以下规则：")
	_, rest, _ := strings.Cut(text, "完整读取以下规则：")
	rest, _, _ = strings.Cut(rest, "。")
	return strings.Split(rest, "、")
}

func TestHookReadsTheRegistryAndPrefersLocalDocs(t *testing.T) {
	c, hook := asRole(t, "writer")
	text := hook()
	contains(t, text, "当前角色模板 `writer`")
	packaged := filepath.Dir(c.builtin()) + "/skill/references/roles.md"
	contains(t, text, packaged)
	c.slurp(packaged)
	local := c.put(filepath.Dir(c.registryFile())+"/roles.md", "本机说明")
	contains(t, hook(), local)
	moved := c.home + "/custom.json"
	check(t, os.Rename(c.registryFile(), moved))
	contains(t, hook("HERDR_ROLES_REGISTRY="+moved), "当前角色模板 `writer`")
	same(t, hook(), "") // 没有注册表时不说话
}

func TestHookPointsToTheCardAndCommon(t *testing.T) {
	c, hook := asRole(t, "dev")
	cards := c.builtin()
	text := hook()
	same(t, rules(t, text), []string{cards + "/dev.md", cards + "/common.md"})
	contains(t, text, "再读 "+filepath.Dir(cards)+"/skill/references/roles.md")
	mine := c.put(filepath.Dir(c.registryFile())+"/cards/dev.md", "我的卡")
	same(t, rules(t, hook()), []string{mine, cards + "/common.md"})
	project := c.put(c.repo+"/roles/dev.md", "项目的卡")
	local := c.put(filepath.Dir(c.registryFile())+"/roles.md", "本机说明")
	same(t, rules(t, hook()), []string{project, cards + "/common.md", cards + "/dev.md", local})
}

// 给出的路径都能直接读取。内容被改或丢失时，下次使用前重新写好。
func TestBuiltinFilesAreReadableAndRepaired(t *testing.T) {
	w := newWorld(t)
	dir := w.builtin()
	contains(t, dir, w.home+"/.local/share/outrider/")
	good := w.slurp(dir + "/dev.md")
	for _, break_ := range []func() error{
		func() error { return os.WriteFile(dir+"/dev.md", []byte("改坏"), 0o644) },
		func() error { return os.Remove(dir + "/dev.md") },
		func() error {
			os.Remove(dir + "/dev.md")
			return os.Symlink(w.put(w.home+"/theirs.md", "别处"), dir+"/dev.md")
		},
	} {
		check(t, break_())
		same(t, w.slurp(w.expect(0, "card", "dev").val["cards"].([]any)[0].(string)), good)
	}
	same(t, w.slurp(w.home+"/theirs.md"), "别处")
	// 位置可以改变，写不进去时说明原因，不给出不存在的路径。
	r := w.run(w.home, "", []string{"XDG_DATA_HOME=" + w.home + "/data"}, w.bin+"/hr", "card", "dev")
	contains(t, r.val["cards"].([]any)[0].(string), w.home+"/data/outrider/")
	w.put(w.home+"/file", "")
	if r := w.run(w.home, "", []string{"XDG_DATA_HOME=" + w.home + "/file"}, w.bin+"/hr", "card", "dev"); r.code != 1 || r.out != "" || r.err == "" {
		t.Fatal(r)
	}
}

func cardsIn(r result) []string {
	var out []string
	all, _ := r.val["cards"].([]any)
	for _, c := range all {
		out = append(out, c.(string))
	}
	return out
}

// card 在仓库目录中查询。
func (c *claims) card(dir, role string) result {
	c.t.Helper()
	r := c.run(dir, "", nil, c.bin+"/hr", "card", role)
	if r.code != 0 {
		c.t.Fatal(r.text())
	}
	return r
}

func TestCardCommand(t *testing.T) {
	c := newClaims(t)
	cards := c.builtin()
	r := c.card(c.home, "reviewer#login")
	same(t, []any{r.val["source"], r.val["cards"]}, []any{"builtin", []string{cards + "/reviewer.md", cards + "/common.md"}})
	for _, args := range [][]string{{"card"}, {"card", "astra"}, {"card", "common"}, {"card", "../roles"}, {"card", "README"}} {
		c.expect(1, args...)
	}
	// 没有同名内置卡的自定义角色，只列项目卡和共同约定。在子目录中也能找到仓库根目录的卡。
	mine := c.put(c.repo+"/roles/astra.md", "项目角色")
	c.put(c.repo+"/sub/x", "")
	r = c.card(c.repo+"/sub", "astra")
	same(t, []any{r.val["source"], r.val["cards"]}, []any{"project", []string{mine, cards + "/common.md"}})
}

// 本仓库的项目卡优先，同名的内置卡和共同约定一起列出，hook 也一样。
func TestThisRepositorySupplementsTheBuiltinCards(t *testing.T) {
	c, hook := asRole(t, "dev")
	cards := c.builtin()
	check(t, os.CopyFS(c.repo+"/roles", os.DirFS("../../roles")))
	for _, role := range []string{"lead", "dev", "reviewer", "designer", "advisor"} {
		r := c.card(c.repo, role)
		same(t, []any{r.val["source"], r.val["cards"]}, []any{"project", []string{c.repo + "/roles/" + role + ".md", cards + "/common.md", cards + "/" + role + ".md"}})
		contains(t, r.get("next"), "以排在前面的为准")
	}
	text := hook()
	same(t, rules(t, text), []string{c.repo + "/roles/dev.md", cards + "/common.md", cards + "/dev.md"})
	contains(t, text, "以排在前面的为准")
}

// 读到别的角色的卡会做错事，改用下一张正确的，并说明原因。
func TestCardsPointingAtAnotherCardAreNotRead(t *testing.T) {
	c, hook := asRole(t, "reviewer")
	builtin := c.builtin()
	local, project := filepath.Dir(c.registryFile())+"/cards", c.repo+"/roles"
	for _, place := range []string{local, project} {
		c.put(place+"/dev.md", "# dev")
		for _, name := range []string{"reviewer", "common", "astra"} {
			check(t, os.Symlink("dev.md", place+"/"+name+".md"))
		}
		r := c.card(c.repo, "reviewer")
		same(t, []any{r.val["source"], r.val["cards"], len(r.val["ignored"].([]any))}, []any{"builtin", []string{builtin + "/reviewer.md", builtin + "/common.md"}, 2})
		text := hook()
		same(t, rules(t, text), []string{builtin + "/reviewer.md", builtin + "/common.md"})
		contains(t, text, "没有采用 "+place+"/reviewer.md")
		// 卡本身没有问题，或用户有意让自定义角色沿用某张卡时，照常采用。
		same(t, cardsIn(c.card(c.repo, "dev"))[0], place+"/dev.md")
		same(t, cardsIn(c.card(c.repo, "astra"))[0], place+"/astra.md")
		check(t, os.RemoveAll(place))
	}
	// 跨目录、改名后的文件，以及内容就是别的卡，同样识别。
	shared := c.home + "/shared.md"
	check(t, os.MkdirAll(project, 0o755))
	for target, text := range map[string]string{local + "/dev.md": "# 我的 dev", c.home + "/old/dev.md": "# dev", shared: c.slurp(builtin + "/dev.md"), builtin + "/dev.md": ""} {
		if text != "" {
			c.put(target, text)
		}
		for _, place := range []string{local, project} {
			check(t, os.MkdirAll(place, 0o755))
			check(t, os.Symlink(target, place+"/reviewer.md"))
			r := c.card(c.repo, "reviewer")
			same(t, []any{target, r.val["source"], cardsIn(r)[0], len(r.val["ignored"].([]any))}, []any{target, "builtin", builtin + "/reviewer.md", 1})
			check(t, os.Remove(place+"/reviewer.md"))
		}
	}
	c.put(shared, "两张卡共用的自定义内容")
	os.Remove(local + "/dev.md")
	check(t, os.Symlink(shared, local+"/dev.md"))
	check(t, os.Symlink(shared, project+"/reviewer.md"))
	same(t, c.card(c.repo, "reviewer").get("source"), "builtin")
	// 正常地把自己的卡放在别处。
	check(t, os.Remove(local+"/dev.md"))
	same(t, c.card(c.repo, "reviewer").get("source"), "project")
}

// 项目已有可用的卡时，用不到的本机卡读不了也不影响。没有其他卡时不冒充内置卡。
func TestUnreadableLocalCardDoesNotBlockTheProjectCard(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root 不受文件权限限制")
	}
	c := newClaims(t)
	builtin := c.builtin()
	local, project := filepath.Dir(c.registryFile())+"/cards", c.repo+"/roles"
	check(t, os.MkdirAll(local, 0o755))
	for _, name := range []string{"reviewer", "common"} {
		custom := c.put(c.home+"/my-"+name+".md", "# 自己的 "+name)
		check(t, os.Chmod(custom, 0))
		check(t, os.Symlink(custom, local+"/"+name+".md"))
		c.put(project+"/"+name+".md", "# 项目的 "+name)
	}
	r := c.card(c.repo, "reviewer")
	same(t, []any{r.val["source"], r.val["cards"], r.val["ignored"]}, []any{"project", []string{project + "/reviewer.md", project + "/common.md", builtin + "/reviewer.md", builtin + "/common.md"}, nil})
	// 排在前面又不能用的卡照常说明原因。
	check(t, os.Remove(project+"/reviewer.md"))
	check(t, os.Symlink(builtin+"/dev.md", project+"/reviewer.md"))
	r = c.card(c.repo, "reviewer")
	same(t, []any{r.val["source"], cardsIn(r)[0], len(r.val["ignored"].([]any))}, []any{"user", local + "/reviewer.md", 1})
}

func TestHookIsSilentOutsideHerdr(t *testing.T) {
	c, _ := asRole(t, "writer")
	same(t, c.run(c.repo, "{}", nil, c.bin+"/hr", "hook", "claude").text(), "")
	for _, args := range [][]string{{"hook"}, {"hook", "other"}, {"hook", "claude", "x"}, {"shell-init"}, {"shell-init", "fish"}, {"init", "x"}} {
		c.expect(1, args...)
	}
}

// 启动早期 App 还没有识别出客户端，只说明暂未核实。明确不符时才要求不认领。
func TestHookWeighsTheActualClient(t *testing.T) {
	c := newRoles(t)
	c.session("reviewer", "codex", nil)
	who := caller{c.world, "t2", session, c.repo}
	hook := func() string { t.Helper(); return c.hook(who, "codex", obj{}) }
	contains(t, hook(), "当前角色模板 `reviewer`")
	c.change("t2", obj{"status": nil, "foreground": obj{"argv": []string{"zsh"}}})
	contains(t, hook(), "暂未核实")
	lacks(t, hook(), "不要认领")
	c.change("t2", obj{"foreground": obj{"argv": []string{"codex.exe"}}})
	lacks(t, hook(), "暂未核实")
	c.change("t2", obj{"status": obj{"app": "claude-code"}})
	contains(t, hook(), "不要认领")
	c.change("t2", obj{"labels": obj{"herdr.tab": "elsewhere"}})
	contains(t, hook(), "身份不一致")
}

func TestDoctorTreatsOtherToolsAsOptional(t *testing.T) {
	c, _ := asRole(t, "writer")
	rows := c.doctor(c.me)
	for _, name := range []string{"ask-human", "handoff"} {
		same(t, rows[name]["status"], "warn")
	}
}

func TestDoctorReadsTheLedger(t *testing.T) {
	c, _ := asRole(t, "writer")
	c.link("handoff") // 只看是否安装，不应启动它
	root := c.home + "/.local/state/herdr-handoff"
	lacks(t, string(encode(c.doctor(c.me))), "handoff")
	store := &ledger.Store{Root: root}
	project := owner.Project{ID: "p0123456789abcdefabcd", Name: "sample", GitCommonDir: c.repo + "/.git"}
	_, err := store.Register(t.Context(), project)
	check(t, err)
	same(t, c.doctor(c.me)["handoff/sample"]["status"], "ok")
	l, err := store.OpenLedger(t.Context(), project.ID, false)
	check(t, err)
	who := identity.Actor{ID: "manual:me", Kind: "manual"}
	_, err = l.Create(t.Context(), who, who, ledger.CreateInput{Schema: 1, EventID: "e1", TaskID: "T1", Kind: "handoff", Title: "x", Request: "y", SourceKind: "user_direct", Recipient: ledger.RecipientInput{ID: who.ID}})
	check(t, err)
	check(t, l.Close())
	row := c.doctor(c.me)["handoff/sample"]
	same(t, []any{row["status"], row["detail"]}, []any{"warn", "返回 1 条未结事项"})
	same(t, c.text("slept"), "")
	check(t, os.WriteFile(root+"/registry.sqlite", []byte("坏了"), 0o600))
	same(t, c.doctor(c.me)["handoff"]["status"], "error")
}
