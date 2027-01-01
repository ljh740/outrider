package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// hr setup 的检查、预览、写入、撤销和中断恢复。
const (
	begin       = "<!-- outrider:start"
	end         = "<!-- outrider:end -->"
	rulesText   = "# 我的规则\n\n- 保持原样"
	settingsOld = `{
    "env": {"TOKEN": "fake-secret"},
    "hooks": {
        "SessionStart": [
            {"matcher": "startup", "hooks": [{"type": "command", "command": "other"}]}
        ],
        "Stop": []
    },
    "last": "fake-secret-2"
}`
)

type setups struct {
	*world
	claude, codex, skill, settings, roles, cards, state string
}

func newSetup(t *testing.T) *setups {
	t.Helper()
	w := newWorld(t)
	s := &setups{w, w.home + "/.claude/CLAUDE.md", w.home + "/.codex/AGENTS.md", w.home + "/.claude/skills/outrider", w.home + "/.claude/settings.json",
		w.registryFile(), w.home + "/.agents/herdr-roles/cards", w.home + "/.local/state/outrider/setup"}
	check(t, os.Remove(w.bin+"/hc")) // 与只装了客户端的新用户一致
	check(t, os.Remove(w.bin+"/herdr-app"))
	check(t, os.Remove(w.repo))
	w.script("claude", "exit 0")
	w.script("codex", "exit 0")
	return s
}

// with 附加环境变量运行 hr setup，要求退出码为 code。
func (s *setups) with(env []string, code int, args ...string) result {
	s.t.Helper()
	r := s.run(s.home, "", env, append([]string{s.bin + "/hr", "setup"}, args...)...)
	if r.code != code {
		s.t.Fatalf("setup %q 退出码 %d，应为 %d：%s", args, r.code, code, r.text())
	}
	return r
}

func (s *setups) setup(args ...string) result { s.t.Helper(); return s.with(nil, 0, args...) }

func (s *setups) fails(why string, args ...string) {
	s.t.Helper()
	contains(s.t, s.with(nil, 1, args...).get("error"), why)
}

func (s *setups) plan(args ...string) result {
	s.t.Helper()
	return s.setup(append([]string{"plan"}, args...)...)
}

// apply 先预览再按预览写入。
func (s *setups) apply(args ...string) result { s.t.Helper(); return s.applyWith(nil, args...) }

func (s *setups) applyWith(env []string, args ...string) result {
	s.t.Helper()
	digest := s.with(env, 0, append([]string{"plan"}, args...)...).get("digest")
	return s.with(env, 0, append(append([]string{"apply"}, args...), "--digest", digest)...)
}

func (s *setups) undo(args ...string) result {
	s.t.Helper()
	all := append([]string{"undo"}, args...)
	return s.setup(append(all, "--digest", s.setup(all...).get("digest"))...)
}

// items 以编号为键列出各项。
func items(r result) map[string]obj {
	out := map[string]obj{}
	all, _ := r.val["items"].([]any)
	for _, v := range all {
		out[v.(obj)["id"].(string)] = v.(obj)
	}
	return out
}

func each(r result, field string) map[string]any {
	out := map[string]any{}
	for id, v := range items(r) {
		out[id] = v[field]
	}
	return out
}

func actions(r result) map[string]any { return each(r, "action") }

func (s *setups) status(id string) string {
	s.t.Helper()
	return items(s.setup("check"))[id]["state"].(string)
}

// is 核对几项的状态，写作 "id=状态"。
func (s *setups) is(want ...string) {
	s.t.Helper()
	got := each(s.setup("check"), "state")
	for _, w := range want {
		id, state, _ := strings.Cut(w, "=")
		if got[id] != state {
			s.t.Fatalf("%s 是 %v，应为 %s", id, got[id], state)
		}
	}
}

func notes(r result) string { return fmt.Sprint(r.val["notes"]) }

func (s *setups) gone(paths ...string) {
	s.t.Helper()
	for _, p := range paths {
		if exists(p) {
			s.t.Fatal("不应存在", p)
		}
	}
}

func remove(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		check(t, os.Remove(p))
	}
}

func link(t *testing.T, target, path string) {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(path), 0o755))
	check(t, os.Symlink(target, path))
}

func TestSetupForABlankUser(t *testing.T) {
	s := newSetup(t)
	before := s.tree()
	same(t, s.setup("check").val["todo"], []string{"skill:claude", "prompt:claude", "skill:codex", "prompt:codex"})
	s.gone(s.home + "/.local") // 检查不写任何文件
	plan := s.plan()
	same(t, s.tree(), before)
	s.gone(s.state)
	for _, f := range plan.val["files"].([]any) {
		same(t, f.(obj)["change"], "create")
		if source, _ := f.(obj)["source"].(string); strings.HasPrefix(source, "/") {
			s.slurp(source) // 预览给出的来源可以打开核对
		}
	}
	contains(t, notes(plan), "新开会话")
	s.fails("文件或选择与预览不一致", "apply", "--digest", strings.Repeat("0", 64))
	same(t, s.tree(), before)
	s.setup("apply", "--digest", plan.get("digest"))
	same(t, s.slurp(s.claude), s.slurp(s.codex))
	if !strings.HasPrefix(s.slurp(s.claude), begin) {
		t.Fatal(s.slurp(s.claude))
	}
	var names []string
	check(t, fs.WalkDir(os.DirFS(s.skill), ".", func(p string, d fs.DirEntry, err error) error {
		if !d.IsDir() {
			names = append(names, p)
		}
		return err
	}))
	same(t, names, []string{".outrider.json", "SKILL.md", "references/approval.md", "references/handoff.md", "references/remote.md", "references/roles.md"})
	same(t, s.setup("check").val["todo"], []string{})
	// 重复执行没有改动，也不产生新的备份。
	done, backups := s.tree(), s.backups()
	same(t, s.setup("apply", "--digest", plan.get("digest")).val["changed"], false)
	same(t, s.plan().val["changed"], false)
	same(t, []any{s.tree(), s.backups()}, []any{done, backups})
	s.undo()
	same(t, s.tree(), before)
	same(t, s.undo().val["changed"], false)
}

func (s *setups) backups() (out []string) {
	all, _ := os.ReadDir(s.state + "/txn")
	for _, e := range all {
		out = append(out, e.Name())
	}
	return out
}

func TestExistingContentIsKeptAndRestored(t *testing.T) {
	s := newSetup(t)
	s.put(s.claude, rulesText)
	s.put(s.settings, settingsOld)
	check(t, os.Chmod(s.settings, 0o640))
	s.put(s.home+"/.codex/hooks.json", "{}")
	s.put(s.home+"/.zshrc", "export TOKEN=fake-secret")
	s.put(s.roles, `{"projects": [], "roles": {"old": {"kind": "claude", "argv": ["claude"]}}}`)
	before := s.tree()
	chosen := []string{"skill", "prompt", "hook", "--role", "dev=claude --model x", "--role", "rev=codex"}
	if runtime.GOOS == "darwin" {
		chosen = append([]string{"zsh"}, chosen...)
	}
	preview := s.plan(chosen...).out
	lacks(t, preview, "fake-secret") // 预览不带出文件里的其他内容
	contains(t, preview, "/hooks")
	s.apply(chosen...)
	if !strings.HasPrefix(s.slurp(s.claude), rulesText+"\n\n"+begin) {
		t.Fatal(s.slurp(s.claude))
	}
	doc, old := s.json(s.settings), obj{}
	check(t, json.Unmarshal([]byte(settingsOld), &old))
	hooks := doc["hooks"].(obj)
	groups := hooks["SessionStart"].([]any)
	same(t, groups[1].(obj)["hooks"].([]any)[0].(obj)["command"], s.bin+"/hr hook claude")
	hooks["SessionStart"] = groups[:1]
	same(t, doc, old)
	same(t, mode(t, s.settings).String(), "-rw-r-----")
	same(t, s.registry(s.roles).argv(), map[string]string{"old": "claude", "dev": "claude --model x", "rev": "codex --no-daemon"})
	same(t, s.plan(chosen...).val["changed"], false)
	s.undo()
	same(t, s.tree(), before)
}

func (s *setups) json(path string) (v obj) {
	s.t.Helper()
	check(s.t, json.Unmarshal([]byte(s.slurp(path)), &v))
	return v
}

// hooked 写入只有这些 SessionStart 命令的配置。
func (s *setups) hooked(matcher any, commands ...string) {
	var groups []any
	for _, c := range commands {
		g := obj{"hooks": []any{obj{"type": "command", "command": c}}}
		if matcher != nil {
			g["matcher"] = matcher
		}
		groups = append(groups, g)
	}
	s.put(s.settings, string(encode(obj{"hooks": obj{"SessionStart": groups}})))
}

func TestHooksAreRecognised(t *testing.T) {
	s := newSetup(t)
	check(t, os.MkdirAll(s.home+"/my dir", 0o755))
	link(t, s.bin+"/hr", s.home+"/my dir/hr")
	for _, command := range []string{`"$HOME/my dir/hr" hook claude`, "hr hook claude", "env A=1 hr hook claude"} {
		s.hooked(nil, command)
		text := s.slurp(s.settings)
		s.is("hook:claude=current")
		same(t, s.plan("hook:claude").val["changed"], false)
		s.undo("hook")
		same(t, s.slurp(s.settings), text) // 用户自己的 hook 不撤销
	}
	s.hooked("startup|resume", "hr hook claude")
	s.is("hook:claude=current")
	s.hooked(nil, "hr hook claude", "hr hook claude")
	s.is("hook:claude=conflict")
	s.hooked(nil, "/gone/hr hook claude")
	s.is("hook:claude=conflict")
	for _, c := range []struct{ command, matcher, why string }{{"echo hr hook claude", "", "无法确认"}, {"hr hook claude || true", "", "无法确认"}, {"hr hook claude", "resume", "没有覆盖"}} {
		s.hooked(map[string]any{"": nil, "resume": "resume"}[c.matcher], c.command)
		row := items(s.setup("check"))["hook:claude"]
		same(t, []any{c.command, row["state"]}, []any{c.command, "conflict"})
		contains(t, row["detail"].(string), c.why)
	}
	s.hooked(nil, "/x/other-hr hook claude") // 看着像，又不能确认
	s.is("hook:claude=conflict")
	for _, command := range []string{"hr hook codex", "python3 /x/role-hook.py claude", ""} {
		s.hooked(nil, command)
		s.is("hook:claude=missing")
	}
	s.put(s.home+"/.codex/config.toml", "[[hooks.SessionStart]]\nhooks = [{type = \"command\", command = \"hr hook codex\"}]\n")
	s.is("hook:codex=current")
}

func TestMovedProgramUpdatesOurHook(t *testing.T) {
	s := newSetup(t)
	s.apply("hook:claude")
	other := s.home + "/other"
	check(t, os.Mkdir(other, 0o755))
	check(t, os.Rename(s.bin+"/hr", other+"/hr"))
	s.bin = other // 之后运行新位置的程序
	env := []string{"PATH=" + s.root + "/bin:" + other + ":/usr/bin:/bin"}
	same(t, items(s.with(env, 0, "check"))["hook:claude"]["state"], "outdated")
	s.applyWith(env, "hook:claude")
	groups := s.json(s.settings)["hooks"].(obj)["SessionStart"].([]any)
	same(t, []any{len(groups), groups[0].(obj)["hooks"].([]any)[0].(obj)["command"]}, []any{1, other + "/hr hook claude"})
	s.undo()
	s.gone(s.settings)
}

func TestUnreadableConfigBlocksOnlyThatItem(t *testing.T) {
	s := newSetup(t)
	s.put(s.settings, "{\"a\": 1, // 注释\n}")
	same(t, actions(s.plan("prompt:claude", "hook:claude")), obj{"prompt:claude": "install", "hook:claude": "blocked"})
	s.put(s.settings, `{"hooks": []}`)
	same(t, actions(s.plan("hook:claude")), obj{"hook:claude": "blocked"})
}

func TestLinksAreFollowedAndKept(t *testing.T) {
	s := newSetup(t)
	shared := s.put(s.home+"/dotfiles/AGENTS.md", rulesText+"\n")
	link(t, shared, s.claude)
	link(t, shared, s.codex)
	before := s.tree()
	plan := s.plan("prompt")
	files := plan.val["files"].([]any)
	same(t, []any{len(files), files[0].(obj)["path"], files[0].(obj)["real_path"]}, []any{1, s.claude, shared})
	contains(t, files[0].(obj)["link"].(string), "链接保留")
	same(t, actions(plan), obj{"prompt:claude": "install", "prompt:codex": "none"})
	s.apply("prompt")
	same(t, strings.Count(s.slurp(shared), begin), 1)
	s.undo("prompt:codex") // 两个客户端共用同一份，撤销任一个都会移除
	same(t, s.tree(), before)
}

func TestBrokenAndForeignLinksAreRefused(t *testing.T) {
	s := newSetup(t)
	link(t, s.home+"/nowhere", s.claude)
	s.put(s.home+"/source/SKILL.md", "开发中的版本")
	link(t, s.home+"/source", s.skill)
	before := s.tree()
	plan := s.plan("skill:claude", "prompt:claude")
	same(t, actions(plan), obj{"skill:claude": "blocked", "prompt:claude": "blocked"})
	contains(t, items(plan)["prompt:claude"]["detail"].(string), "失效")
	same(t, s.apply("skill:claude", "prompt:claude").val["changed"], false)
	same(t, s.tree(), before)
}

func sha(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

// block 是带标记的文本段，摘要与内容相符。
func block(body string) string { return begin + " sha256=" + sha(body)[:16] + " -->\n" + body + end }

// reblock 把文本中的标记段换成较早版本写入的样子。
func reblock(text string) string {
	a, b := strings.Index(text, begin), strings.Index(text, end)
	return text[:a] + block("# 旧规则\n") + text[b+len(end):]
}

func (s *setups) records(change func(all obj)) {
	s.t.Helper()
	v := s.json(s.state + "/state.json")
	change(v["data"].(obj)["records"].(obj))
	check(s.t, os.WriteFile(s.state+"/state.json", encode(v), 0o600))
}

func rewrite(t *testing.T, path string, change func(string) string) {
	t.Helper()
	check(t, os.WriteFile(path, []byte(change(slurp(t, path))), 0o644))
}

// age 把已安装的内容改成较早版本写入的样子，安装记录也是当时留下的。
func (s *setups) age() {
	s.t.Helper()
	rewrite(s.t, s.claude, reblock)
	rewrite(s.t, s.codex, reblock)
	old := map[string]string{"SKILL.md": "旧技能", "old.md": "已取消的文件"}
	for name, text := range old {
		s.put(s.skill+"/"+name, text)
		s.list(name, text)
	}
	old[".outrider.json"] = s.slurp(s.skill + "/.outrider.json")
	s.records(func(all obj) {
		for _, r := range all {
			r := r.(obj)
			if piece, _ := r["piece"].(string); strings.Contains(piece, begin) {
				r["piece"] = reblock(piece)
			} else if r["dir"] == s.skill {
				for name, text := range old {
					r["files"].(obj)[name] = obj{"new": sha(text), "base": nil}
				}
			}
		}
	})
}

// list 在技能目录的清单中写上一个文件。
func (s *setups) list(name, text string) {
	s.t.Helper()
	v := s.json(s.skill + "/.outrider.json")
	v["files"].(obj)[name] = sha(text)
	s.put(s.skill+"/.outrider.json", string(encode(v)))
}

func TestOutdatedContentIsUpdated(t *testing.T) {
	s := newSetup(t)
	s.put(s.claude, rulesText)
	before := s.tree()
	s.apply()
	fresh := s.tree()
	s.age()
	s.put(s.skill+"/mine.md", "用户自己的文件")
	s.is("skill:claude=outdated", "prompt:claude=outdated", "skill:codex=current")
	contains(t, s.plan().out, "-# 旧规则")
	rows := s.doctorAlone()
	same(t, rows["技能/codex"]["status"], "ok")
	contains(t, rows["技能/claude"]["detail"].(string), "过期")
	s.apply()
	remove(t, s.skill+"/mine.md")
	same(t, s.tree(), fresh)
	s.undo()
	same(t, s.tree(), before)
}

// doctorAlone 在没有 Herdr 的环境中诊断。
func (s *setups) doctorAlone() map[string]obj {
	s.t.Helper()
	if !exists(s.roles) {
		s.put(s.roles, `{"roles": {}}`)
		defer os.Remove(filepath.Dir(s.roles)) // 非空时保留
		defer os.Remove(s.roles)
	}
	return s.doctor(caller{s.world, "", "", s.home})
}

// 目录里的清单可能被改过。检查、更新和撤销都以安装记录为准。
func TestRecordsOutrankTheManifestOnDisk(t *testing.T) {
	s := newSetup(t)
	s.apply()
	s.age()
	mine, manifest := s.skill+"/mine.md", s.skill+"/.outrider.json"
	claim := func(name, text string) { s.put(s.skill+"/"+name, text); s.list(name, text) }
	// 撤销后目录归还用户，恢复的清单不能再用来认领其中的文件。
	claim("mine.md", "用户自己的文件")
	s.apply("skill:claude", "--overwrite", "skill:claude")
	s.undo("skill:claude")
	returned := s.slurp(manifest)
	same(t, s.slurp(mine), "用户自己的文件")
	s.apply("hook:claude")
	s.undo()
	for range 2 { // 普通重装和再次撤销都不动用户的文件和清单
		same(t, []string{s.slurp(mine), s.slurp(manifest)}, []string{"用户自己的文件", returned})
		s.apply("skill:claude")
		s.is("skill:claude=current")
		same(t, s.slurp(mine), "用户自己的文件")
		s.undo()
	}
	same(t, []string{s.slurp(mine), s.slurp(manifest)}, []string{"用户自己的文件", returned})
	remove(t, mine, manifest)

	s.apply()
	s.age()
	claim("mine.md", "用户自己的文件")
	s.is("skill:claude=modified")
	same(t, s.plan("skill:claude").val["changed"], false)
	claim("SKILL.md", "用户改写的版本")
	s.apply("skill:claude", "--overwrite", "skill:claude")
	s.is("skill:claude=current")
	same(t, s.slurp(mine), "用户自己的文件")
	s.gone(s.skill + "/old.md")
	s.undo()
	same(t, []string{s.slurp(s.skill + "/SKILL.md"), s.slurp(mine)}, []string{"用户改写的版本", "用户自己的文件"})
}

func TestLostRecordsDoNotLoseOwnership(t *testing.T) {
	s := newSetup(t)
	s.put(s.claude, rulesText+"\n")
	s.apply()
	s.age()
	check(t, os.Rename(filepath.Dir(s.state), s.home+"/.local/lost"))
	for id, v := range items(s.setup("undo")) {
		t.Log(id)
		contains(t, v["detail"].(string), "没有安装记录")
	}
	s.undo()
	s.gone(s.skill)
	lacks(t, s.slurp(s.claude)+s.slurp(s.codex), begin)
	if !strings.HasPrefix(s.slurp(s.claude), rulesText+"\n") {
		t.Fatal(s.slurp(s.claude))
	}
}

func TestUserChangesAreNotOverwritten(t *testing.T) {
	s := newSetup(t)
	s.apply()
	rewrite(t, s.claude, func(text string) string { return strings.Replace(text, "遇到以下情况", "我改过", 1) })
	s.put(s.skill+"/SKILL.md", "我改过")
	changed := s.tree()
	s.is("prompt:claude=modified", "skill:claude=modified")
	plan := s.plan()
	same(t, plan.val["changed"], false)
	contains(t, items(plan)["prompt:claude"]["detail"].(string), "--overwrite prompt:claude")
	for id, action := range actions(s.undo()) {
		same(t, []any{id, action == "kept"}, []any{id, strings.HasSuffix(id, ":claude")})
	}
	after := s.tree()
	for path, text := range changed {
		if strings.HasPrefix(path, ".claude") {
			same(t, after[path], text)
		}
	}
	s.gone(s.codex)
	// 明确要求时才覆盖，之后撤销会恢复被覆盖的内容。
	s.apply("skill:claude", "prompt:claude", "--overwrite", "skill:claude", "--overwrite", "prompt:claude")
	s.is("prompt:claude=current")
	s.undo()
	same(t, s.slurp(s.skill+"/SKILL.md"), "我改过")
	contains(t, s.slurp(s.claude), "我改过")
	s.fails("只能用于本次选择", "plan", "skill", "--overwrite", "zsh")
}

// 写入后在标记外编辑、在 JSON 中加入其他项，撤销只移除自己的部分。
func TestUndoAfterEditsElsewhere(t *testing.T) {
	s := newSetup(t)
	s.apply("prompt", "hook", "--role", "dev=claude")
	rewrite(t, s.claude, func(text string) string {
		return "开头\n" + strings.Replace(text, begin, "\n"+begin, 1) + "结尾\n"
	})
	other := obj{"hooks": []any{obj{"type": "command", "command": "later"}}}
	doc := s.json(s.settings)
	hooks := doc["hooks"].(obj)
	hooks["SessionStart"] = append(hooks["SessionStart"].([]any), other)
	hooks["Stop"] = []any{other}
	s.put(s.settings, string(encode(doc)))
	reg := s.json(s.roles)
	reg["projects"] = []any{obj{"name": "x"}}
	s.put(s.roles, string(encode(reg)))
	s.undo()
	same(t, s.slurp(s.claude), "开头\n\n结尾\n")
	same(t, s.json(s.settings), obj{"hooks": obj{"SessionStart": []any{other}, "Stop": []any{other}}})
	same(t, s.json(s.roles), obj{"projects": []any{obj{"name": "x"}}})
}

func TestUndoKeepsChangedEntries(t *testing.T) {
	s := newSetup(t)
	s.apply("hook:claude", "--role", "dev=claude")
	rewrite(t, s.settings, func(text string) string { return strings.Replace(text, `"timeout": 10`, `"timeout": 99`, 1) })
	rewrite(t, s.roles, func(text string) string {
		return strings.Replace(text, "\"claude\"\n", "\"claude\", \"--model\", \"y\"\n", 1)
	})
	before := s.tree()
	same(t, actions(s.undo()), obj{"hook:claude": "kept", "role:dev": "kept"})
	same(t, s.tree(), before)
}

// 只清理自己新建的容器，用户有意留下的空配置不算残留。
func TestUndoKeepsEmptySettingsOfTheUser(t *testing.T) {
	s := newSetup(t)
	for _, indent := range []string{"", "  "} {
		s.apply("hook:claude", "--role", "dev=claude", "--role", "rev=codex")
		extra := obj{"permissions": obj{"allow": []any{}}, "enabledPlugins": obj{}, "list": []any{}}
		for _, path := range []string{s.settings, s.roles} {
			doc := s.json(path)
			for k, v := range extra {
				doc[k] = v
			}
			data, err := json.MarshalIndent(doc, "", indent)
			check(t, err)
			s.put(path, string(data))
		}
		s.undo()
		same(t, []any{s.json(s.settings), s.json(s.roles)}, []any{extra, extra})
		remove(t, s.settings, s.roles)
	}
	// 安装前就有的空容器也保留。
	for _, text := range []string{`{"hooks": {"SessionStart": []}}`, `{"hooks": {}}`, "{}"} {
		s.put(s.settings, text)
		s.apply("hook:claude")
		s.undo()
		same(t, s.slurp(s.settings), text)
	}
	remove(t, s.settings)
	// 分两次撤销同一文件中的角色，最后一次才清理容器和文件。
	s.apply("--role", "dev=claude", "--role", "rev=codex")
	s.undo("role:dev")
	same(t, s.registry(s.roles).argv(), map[string]string{"rev": "codex --no-daemon"})
	s.undo("role:rev")
	s.gone(s.roles)
}

func TestUndoReportsWhatIsGoneOrReplaced(t *testing.T) {
	s := newSetup(t)
	s.apply("hook:claude", "prompt", "skill:codex")
	rewrite(t, s.settings, func(text string) string { return strings.Replace(text, "hr hook claude", "something else", 1) })
	other := block("# 另一段自洽的内容\n") + "\n"
	s.put(s.claude, other)
	s.put(s.codex, "")
	s.is("prompt:claude=modified")
	preview := s.setup("undo")
	same(t, actions(preview), obj{"skill:codex": "remove", "hook:claude": "gone", "prompt:claude": "kept", "prompt:codex": "gone"})
	same(t, items(preview)["skill:codex"]["clients"], []string{"codex", "devin"})
	s.undo()
	contains(t, s.slurp(s.settings), "something else")
	same(t, s.slurp(s.claude), other)
}

// 覆盖后再撤销，恢复的文本段即使摘要自洽，也属于用户。
func TestReturnedTextIsNotClaimedAgain(t *testing.T) {
	s := newSetup(t)
	s.apply("prompt:claude")
	mine := block("# 用户保留的一段\n") + "\n"
	s.put(s.claude, mine)
	s.apply("prompt:claude", "--overwrite", "prompt:claude")
	s.undo()
	same(t, s.slurp(s.claude), mine)
	s.is("prompt:claude=modified")
	s.apply("prompt")
	s.undo()
	same(t, s.slurp(s.claude), mine)
}

func TestBadStructuresStillAnswerInJSON(t *testing.T) {
	s := newSetup(t)
	s.apply("hook:claude")
	for _, text := range []string{`{"hooks": ["broken"]}`, `{"hooks": {"SessionStart": {}}}`, `{"hooks": {"SessionStart": ["x"]}}`, `{"hooks": {"SessionStart": [{"hooks": "x"}]}}`, "[]", "{"} {
		s.put(s.settings, text)
		s.is("hook:claude=conflict")
		same(t, actions(s.setup("undo")), obj{"hook:claude": "kept"})
	}
	for _, text := range []string{`{"roles": {"dev": {"kind": "invalid"}}}`, `{"roles": []}`, `{"roles": {"dev": 1}}`, `{"projects": [1]}`} {
		s.put(s.roles, text)
		s.is("roles=conflict")
	}
}

func TestDigestCoversEverythingThatMatters(t *testing.T) {
	s := newSetup(t)
	refused := func(env []string, digest string, args ...string) {
		t.Helper()
		before := s.tree()
		contains(t, s.with(env, 1, append(append([]string{"apply"}, args...), "--digest", digest)...).get("error"), "不一致")
		same(t, s.tree(), before)
	}
	digest := func(args ...string) string { t.Helper(); return s.plan(args...).get("digest") }
	s.put(s.claude, rulesText+"\n")
	s.apply("prompt:claude")
	both := []string{"prompt:claude", "prompt:codex"}
	// 已是最新的所选文件在预览后变化。
	old, text := digest(both...), s.slurp(s.claude)
	s.put(s.claude, "多一行\n"+text)
	refused(nil, old, both...)
	s.put(s.claude, text)
	// 权限和备份位置变化。
	old = digest(both...)
	check(t, os.Chmod(s.claude, 0o600))
	refused(nil, old, both...)
	refused([]string{"XDG_STATE_HOME=" + s.home + "/.local/other"}, digest(both...), both...)
	// 唯一的项目变为不能处理。
	old = digest("prompt:codex")
	s.put(s.codex, begin)
	refused(nil, old, "prompt:codex")
	// 没有改动时也要核对，空摘要不算省略。
	refused(nil, "", "prompt:claude")
	refused(nil, strings.Repeat("0", 64), "prompt:claude")
	s.fails("不一致", "undo", "--digest", "")
	s.with(nil, 2, "apply", "prompt:claude")
}

func TestChangeAfterPreviewStopsEverything(t *testing.T) {
	s := newSetup(t)
	s.put(s.claude, rulesText)
	plan := s.plan().get("digest")
	s.put(s.claude, rulesText+"\n新的一行\n")
	before := s.tree()
	s.fails("不一致", "apply", "--digest", plan)
	s.fails("不一致", "apply", "prompt", "--digest", s.plan().get("digest"))
	same(t, s.tree(), before)
	s.apply()
	undo := s.setup("undo").get("digest")
	rewrite(t, s.claude, func(text string) string { return text + "又一行\n" })
	before = s.tree()
	s.fails("不一致", "undo", "--digest", undo)
	same(t, s.tree(), before)
}

func TestFailureMidwayRestoresEverything(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root 不受目录权限限制")
	}
	s := newSetup(t)
	s.put(s.claude, rulesText)
	check(t, os.Mkdir(filepath.Dir(s.codex), 0o755))
	before := s.tree()
	plan := s.plan().get("digest")
	check(t, os.Chmod(filepath.Dir(s.codex), 0o555))
	r := s.with(nil, 1, "apply", "--digest", plan)
	check(t, os.Chmod(filepath.Dir(s.codex), 0o755))
	contains(t, r.get("error"), "已还原")
	same(t, s.tree(), before)
	same(t, s.setup("check").val["unfinished"], false)
	s.apply()
}

// stop 执行写入，停在写 file 之前，此时前面的文件都已写好，再向它发信号。返回退出码。
func (s *setups) stop(sig syscall.Signal, file string, args ...string) int {
	s.t.Helper()
	program, err := buildPausing()
	check(s.t, err)
	paused := s.root + "/paused"
	c, _, errs := s.command(s.home, "", []string{"OUTRIDER_PAUSE_AT=" + file, "OUTRIDER_PAUSED=" + paused}, append([]string{program, "setup"}, args...)...)
	check(s.t, c.Start())
	done := make(chan struct{})
	go func() { c.Wait(); close(done) }()
	s.until("停在 "+file, func() bool {
		select {
		case <-done:
			s.t.Fatal("没有停下 ", file, c.ProcessState, errs.String())
		default:
		}
		return exists(paused)
	})
	check(s.t, os.Remove(paused))
	c.Process.Signal(sig)
	<-done
	return c.ProcessState.ExitCode()
}

// 在写入的不同阶段真实地强制结束，恢复之后全部还原，可以继续使用。
func TestKilledWriteIsRecovered(t *testing.T) {
	for _, at := range []string{"/.claude/skills/outrider/SKILL.md", "/.claude/skills/outrider/references/roles.md", "/.agents/skills/outrider/SKILL.md", "/.agents/skills/outrider/references/handoff.md", "/.codex/AGENTS.md"} {
		t.Run(filepath.Base(at), func(t *testing.T) {
			s := newSetup(t)
			s.put(s.claude, rulesText)
			before := s.tree()
			for range 2 {
				same(t, s.stop(syscall.SIGKILL, s.home+at, "apply", "--digest", s.plan().get("digest")), -1)
				same(t, exists(s.home+at), false)
				same(t, s.setup("check").val["unfinished"], true)
				contains(t, s.with(nil, 1, "plan").get("error"), "hr setup recover")
				s.with(nil, 1, "undo")
				same(t, s.setup("recover").val["committed"], false)
				same(t, s.tree(), before)
				same(t, s.setup("check").val["unfinished"], false)
			}
			s.apply()
			s.undo()
			same(t, s.tree(), before)
		})
	}
}

// 收到终止信号时先还原再退出，不留下没有完成的操作。
func TestSignalledWriteIsRolledBack(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			s := newSetup(t)
			s.put(s.claude, rulesText)
			before := s.tree()
			for range 2 {
				same(t, s.stop(sig, s.codex, "apply", "--digest", s.plan().get("digest")), 128+int(sig))
				same(t, s.setup("check").val["unfinished"], false)
				same(t, s.tree(), before)
			}
			s.apply()
		})
	}
}

// halt 留下写入到一半就被强制结束的状态：改过 CLAUDE.md，还没有写 AGENTS.md。
func (s *setups) halt(args ...string) {
	s.t.Helper()
	old := ""
	if exists(s.claude) {
		old = s.slurp(s.claude)
	}
	digest := s.setup(append([]string{"plan"}, args...)...).get("digest")
	same(s.t, s.stop(syscall.SIGKILL, s.codex, append([]string{"apply", "--digest", digest}, args...)...), -1)
	if s.slurp(s.claude) == old || s.setup("check").val["unfinished"] != true {
		s.t.Fatal("没有停在中途")
	}
}

// finished 留下改动已经全部生效、只差清除标记时就被强制结束的状态。
func (s *setups) finished(args ...string) {
	s.t.Helper()
	r := s.apply(args...)
	s.put(s.state+"/pending.json", s.slurp(r.get("backup")+"/journal.json"))
	same(s.t, s.setup("check").val["unfinished"], true)
}

func TestRecoverKeepsLaterChanges(t *testing.T) {
	s := newSetup(t)
	s.put(s.claude, rulesText)
	s.halt("prompt")
	s.put(s.claude, "中断后我又改了")
	s.fails(s.claude, "recover")
	same(t, s.slurp(s.claude), "中断后我又改了")
	r := s.setup("recover", "--keep-current")
	contains(t, r.out, s.claude)
	same(t, s.slurp(s.claude), "中断后我又改了")
	same(t, s.setup("recover").val["changed"], false)
	s.finished("prompt", "--overwrite", "prompt:claude")
	same(t, s.setup("recover").val["committed"], true)
	s.is("prompt:codex=current")
}

func TestOneWriterAtATime(t *testing.T) {
	s := newSetup(t)
	digest := s.plan().get("digest")
	release := s.held(s.state + "/lock")
	s.with(nil, 1, "apply", "--digest", digest)
	s.with(nil, 1, "recover")
	release()
	s.setup("apply", "--digest", digest)
}

func TestDamagedMarkersAreRefused(t *testing.T) {
	s := newSetup(t)
	s.apply("prompt:claude")
	good := s.slurp(s.claude)
	for _, bad := range []string{good + good, strings.Replace(good, end, "", 1), strings.Replace(good, begin, begin+" x", 1), end + "\n" + strings.Replace(good, end, "", 1)} {
		s.put(s.claude, bad)
		s.is("prompt:claude=conflict")
		same(t, s.plan("prompt:claude").val["changed"], false)
		same(t, actions(s.setup("undo")), obj{"prompt:claude": "kept"})
	}
}

func TestLineEndingsAndEncoding(t *testing.T) {
	s := newSetup(t)
	text := "# 规则\r\n\r\n内容\r\n"
	s.put(s.claude, text)
	s.apply("prompt:claude")
	lacks(t, strings.ReplaceAll(s.slurp(s.claude), "\r\n", ""), "\n")
	s.is("prompt:claude=current")
	s.undo()
	same(t, s.slurp(s.claude), text)
	s.put(s.codex, "\xff\xfe")
	s.is("prompt:codex=conflict")
}

func TestCustomLocations(t *testing.T) {
	s := newSetup(t)
	env := []string{"CLAUDE_CONFIG_DIR=" + s.home + "/c", "CODEX_HOME=" + s.home + "/x"}
	own := s.put(s.home+"/x/AGENTS.override.md", "优先规则\n")
	s.applyWith(env, "prompt", "hook:claude")
	contains(t, s.slurp(own), begin)
	contains(t, s.slurp(s.home+"/c/CLAUDE.md"), begin)
	s.gone(s.home+"/x/AGENTS.md", s.claude)
	// 位置改变后，仍按记录撤销原来的内容。
	s.undo()
	same(t, s.slurp(own), "优先规则\n")
	s.gone(s.home + "/c")
}

func TestSetupRoles(t *testing.T) {
	s := newSetup(t)
	s.apply("--role", "dev=claude")
	same(t, s.plan("--role", "dev=claude").val["changed"], false)
	same(t, actions(s.plan("--role", "dev=codex", "--role", "rev=codex")), obj{"role:dev": "blocked", "role:rev": "install"})
	for _, bad := range []string{"dev", "Dev=claude", "x=unknown", "x='"} {
		s.with(nil, 1, "plan", "--role", bad)
	}
	s.undo("roles")
	s.gone(s.home + "/.agents")
}

func TestDefaultRoles(t *testing.T) {
	s := newSetup(t)
	row := items(s.setup("check"))["roles"]
	same(t, row["missing_roles"], obj{"lead": "claude", "dev": "claude", "reviewer": "codex --no-daemon", "designer": "claude", "advisor": "claude"})
	if row["detail"] != nil {
		t.Fatal(row)
	}
	s.apply("role:dev", "role:reviewer")
	same(t, s.registry(s.roles).argv(), map[string]string{"dev": "claude", "reviewer": "codex --no-daemon"})
	s.undo()
	s.apply("roles", "--role", "dev=codex")
	got := s.registry(s.roles).argv()
	same(t, []any{len(got), got["dev"], got["reviewer"]}, []any{5, "codex --no-daemon", "codex --no-daemon"})
	same(t, s.plan("roles").val["changed"], false)
	s.undo()
	// 已有注册表：只提示缺少的，选中才补，已有的不动。
	old := `{"roles": {"dev": {"kind": "claude", "argv": ["claude", "-c"]}, "astra": {"kind": "codex", "argv": ["codex", "-m", "x"]}}}`
	s.put(s.roles, old)
	r := s.setup("check")
	row = items(r)["roles"]
	var missing []string
	for name := range row["missing_roles"].(obj) {
		missing = append(missing, name)
	}
	slices.Sort(missing)
	same(t, []any{row["state"], missing}, []any{"current", []string{"advisor", "designer", "lead", "reviewer"}})
	same(t, r.val["todo"], []string{"skill:claude", "prompt:claude", "skill:codex", "prompt:codex"})
	same(t, actions(s.plan("role:dev")), obj{"role:dev": "blocked"})
	s.apply("roles")
	got = s.registry(s.roles).argv()
	same(t, []any{len(got), got["dev"], got["astra"]}, []any{6, "claude -c", "codex -m x"})
	s.undo()
	same(t, s.slurp(s.roles), old)
}

func TestSingleClientTakesAllRoles(t *testing.T) {
	s := newSetup(t)
	remove(t, s.bin+"/claude")
	if text := notes(s.plan("roles")); !regexp.MustCompile("没有检测到 claude.*codex.*更换").MatchString(text) {
		t.Fatal(text)
	}
	s.apply("roles")
	for name, r := range s.registry(s.roles).Roles {
		same(t, []string{name, r.Kind}, []string{name, "codex"})
	}
}

func (s *setups) source(role string) string {
	s.t.Helper()
	return s.expect(0, "card", role).get("source")
}

func TestCardsAreHandledOneByOne(t *testing.T) {
	s := newSetup(t)
	before := s.tree()
	lacks(t, fmt.Sprint(s.setup("check").val["todo"]), "card:")
	same(t, actions(s.plan("card:dev")), obj{"card:dev": "install", "card:common": "install"}) // 卡片引用共同约定
	s.apply("card")
	same(t, s.listCards(), []string{"README.md", "advisor.md", "common.md", "designer.md", "dev.md", "lead.md", "reviewer.md"})
	// old 把卡改成旧版写入的样子，edit 是用户后来加的内容。
	old := func(name, text, edit string) {
		s.records(func(all obj) { all["card|"+s.cards+"/"+name+".md|"+name].(obj)["new"] = sha(text) })
		s.put(s.cards+"/"+name+".md", text+edit)
	}
	same(t, s.source("dev"), "user")
	s.put(s.cards+"/lead.md", "我改过") // 改过，没有新版
	old("reviewer", "旧版卡", "")       // 没改过，有新版
	old("designer", "旧版卡", "，我改过")   // 改过，也有新版
	rows := items(s.setup("check"))
	for name, want := range map[string][]any{"dev": {"current", false}, "lead": {"modified", false}, "reviewer": {"outdated", false}, "designer": {"modified", true}} {
		same(t, []any{name, rows["card:"+name]["state"], rows["card:"+name]["newer"]}, append([]any{name}, want...))
	}
	contains(t, rows["card:designer"]["detail"].(string), "designer.md")
	// 没改过的旧卡不挡住随程序更新的新卡，改过的始终有效。
	same(t, []string{s.source("lead"), s.source("reviewer"), s.source("designer")}, []string{"user", "builtin", "user"})
	var reported []string
	for item := range s.doctorAlone() {
		if strings.HasPrefix(item, "角色卡/") {
			reported = append(reported, item)
		}
	}
	slices.Sort(reported)
	same(t, reported, []string{"角色卡/designer", "角色卡/reviewer"})
	for id, action := range actions(s.plan("card")) {
		want := map[string]string{"card:lead": "blocked", "card:reviewer": "update", "card:designer": "blocked"}[id]
		if want == "" {
			want = "none"
		}
		same(t, []any{id, action}, []any{id, want})
	}
	s.apply("card")
	same(t, []string{s.source("reviewer"), s.slurp(s.cards + "/lead.md")}, []string{"user", "我改过"})
	s.undo("card")
	same(t, s.listCards(), []string{"designer.md", "lead.md"})
	// 明确覆盖后再撤销，恢复用户的版本。
	s.apply("card:lead", "--overwrite", "card:lead")
	s.undo("card:lead")
	same(t, s.slurp(s.cards+"/lead.md"), "我改过")
	check(t, os.RemoveAll(s.home+"/.agents"))
	same(t, s.tree(), before)
}

func (s *setups) listCards() (out []string) {
	all, _ := os.ReadDir(s.cards)
	for _, e := range all {
		out = append(out, e.Name())
	}
	return out
}

// 两张卡指向同一个文件时，改一张会改到另一张，因此都不处理。
func TestCardsSharingOneFileAreLeftAlone(t *testing.T) {
	s := newSetup(t)
	dev := s.cards + "/dev.md"
	for _, name := range []string{"reviewer", "common"} {
		s.apply("card:dev")
		os.Remove(s.cards + "/" + name + ".md")
		link(t, "dev.md", s.cards+"/"+name+".md")
		before := s.slurp(dev)
		s.is("card:dev=conflict", "card:"+name+"=conflict")
		same(t, s.undo("card:" + name).val["files"], []any{})
		s.apply("card:dev", "card:"+name)
		s.undo("card:dev")
		same(t, s.slurp(dev), before)
		remove(t, s.cards+"/"+name+".md")
		s.undo("card")
	}
	// 单张卡链接到别处可以正常更新和撤销。
	builtin := s.builtin()
	mine := s.put(s.home+"/dotfiles/dev.md", s.slurp(builtin+"/dev.md"))
	link(t, mine, dev)
	s.is("card:dev=current")
	s.put(mine, "我的卡")
	s.apply("card:dev", "--overwrite", "card:dev")
	s.undo("card")
	if target, err := os.Readlink(dev); err != nil || target != mine || s.slurp(mine) != "我的卡" {
		t.Fatal(target, err)
	}
}

// 安装后改了链接：撤销的是当时写入的文件，它现在属于另一张卡。
func TestRelinkedCardIsProtected(t *testing.T) {
	for _, whole := range []bool{true, false} {
		t.Run(fmt.Sprint(whole), func(t *testing.T) {
			s := newSetup(t)
			a, b := s.home+"/a", s.home+"/b"
			s.put(a+"/dev.md", "原来的内容")
			check(t, os.Mkdir(b, 0o755))
			if whole {
				link(t, a, s.cards)
			} else {
				link(t, a+"/dev.md", s.cards+"/dev.md")
			}
			s.apply("card:dev", "--overwrite", "card:dev")
			written := s.slurp(a + "/dev.md")
			if whole {
				remove(t, s.cards)
				link(t, b, s.cards)
				link(t, a+"/dev.md", b+"/reviewer.md")
			} else {
				remove(t, s.cards+"/dev.md")
				link(t, s.put(b+"/dev.md", "别的"), s.cards+"/dev.md")
				link(t, a+"/dev.md", s.cards+"/reviewer.md")
			}
			for range 2 { // 保留记录，再次撤销结果相同
				same(t, actions(s.undo("card:dev"))["card:dev"], "kept")
				same(t, s.slurp(a+"/dev.md"), written)
				r := s.expect(0, "card", "reviewer") // 被保护的开发卡不能当作复核卡来读
				contains(t, s.slurp(cardsIn(r)[0]), "# reviewer")
				same(t, []any{r.get("source"), len(r.val["ignored"].([]any))}, []any{"builtin", 1})
			}
			remove(t, s.cards+"/reviewer.md")
			s.undo("card")
			same(t, s.slurp(a+"/dev.md"), "原来的内容")
		})
	}
}

// PATH 中没有、由注册表的 clients 指定的客户端，角色中写入实际可用的路径。
func TestClientKnownOnlyToTheRegistry(t *testing.T) {
	s := newSetup(t)
	remove(t, s.bin+"/codex")
	program := s.put(s.home+"/my apps/codex", "#!/bin/sh\necho 'daemon_auto_start  stable  true'\n")
	check(t, os.Chmod(program, 0o755))
	s.put(s.roles, string(encode(obj{"clients": obj{"codex": program}, "roles": obj{}})))
	same(t, s.warning()["fix"], "'"+program+"' features disable daemon_auto_start")
	s.apply("role:reviewer", "--role", "dev=codex -m x")
	got := s.registry(s.roles).Roles
	same(t, []any{got["reviewer"].Argv, got["dev"].Argv}, []any{[]string{program}, []string{program, "-m", "x"}})
	s.is("roles=current")
}

// warning 返回唯一的一条提醒，没有时为空。
func (s *setups) warning() obj {
	s.t.Helper()
	all := s.setup("check").val["warnings"].([]any)
	if len(all) > 1 {
		s.t.Fatal(all)
	}
	if len(all) == 0 {
		return nil
	}
	return all[0].(obj)
}

func TestSelection(t *testing.T) {
	s := newSetup(t)
	s.fails("没有可设置的项目", "plan", "nope")
	remove(t, s.bin+"/claude", s.bin+"/codex")
	same(t, s.setup("check").val["todo"], []string{})
	s.fails("没有检测到", "plan")
	same(t, actions(s.plan("prompt:agy")), obj{"prompt:agy": "install"})
	for _, args := range [][]string{{"wrong"}, {"plan", "--wrong"}, {"check", "x"}, {"apply", "--digest"}} {
		s.with(nil, 2, args...)
	}
	// 管道中运行时只输出检查结果，并给出用法。
	r := s.setup()
	same(t, r.val, s.setup("check").val)
	contains(t, r.err, "用法：hr setup check|plan|apply|undo|recover")
}

func TestSetupZsh(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("会话恢复只支持 macOS")
	}
	s := newSetup(t)
	rc := s.put(s.home+"/.zshrc", "eval \"$(hr shell-init zsh)\"\n")
	s.is("zsh=current")
	s.undo()
	same(t, s.slurp(rc), "eval \"$(hr shell-init zsh)\"\n")
	s.put(rc, "# source recovery.zsh\n")
	plan := s.plan("zsh")
	same(t, actions(plan), obj{"zsh": "install"})
	contains(t, notes(plan), "claude、codex 没有启用 hook")
	lacks(t, notes(s.plan("zsh", "hook")), "没有启用 hook")
}

const shared = `echo "daemon_auto_start   stable   true"`

func TestCodexDaemonIsReported(t *testing.T) {
	s := newSetup(t)
	s.script("codex", `touch "$CODEX_HOME/used"; `+shared)
	before := s.tree()
	same(t, pick(s.warning(), "id", "fix"), "codex-daemon codex features disable daemon_auto_start")
	same(t, s.tree(), before)
	contains(t, notes(s.plan("role:reviewer")), "daemon_auto_start")
	lacks(t, notes(s.plan("role:dev")), "daemon_auto_start")
	config := s.put(s.home+"/.codex/config.toml", "[features]\ndaemon_auto_start = false\n")
	same(t, s.warning(), obj(nil))
	remove(t, config)
	s.script("codex", "exit 1") // 没能检测出来，不能当作已关闭
	same(t, pick(s.warning(), "id", "check", "fix"), "codex-daemon-unknown codex features list <nil>")
	contains(t, notes(s.plan("role:reviewer")), "请先核对")
	s.script("codex", `echo "daemon_auto_start   stable   false"`)
	same(t, s.warning(), obj(nil))
}

const solo = `case "$1" in --help) echo "      --no-daemon";; *) ` + shared + `;; esac`

// 有 --no-daemon 时它是首选，全局关闭是另一种办法。已有角色不改写，只列出来。
func TestCodexWithTheFlag(t *testing.T) {
	s := newSetup(t)
	s.script("codex", solo)
	w := s.warning()
	same(t, []any{w["fix"], w["instead"].(obj)["fix"], w["roles"]}, []any{"codex --no-daemon", "codex features disable daemon_auto_start", nil})
	contains(t, notes(s.plan("role:reviewer")), "启动时使用：codex --no-daemon")
	bare, good := obj{"kind": "codex", "argv": []string{"codex"}}, obj{"kind": "codex", "argv": []string{"codex", "--no-daemon"}}
	text := `{"roles": {"reviewer": ` + line2(bare) + `, "old": ` + line2(bare) + `, "good": ` + line2(good) + `}}`
	s.put(s.roles, text)
	contains(t, s.warning()["roles"].(string), "已有的角色 reviewer、old 没有带")
	for _, args := range [][]string{{"role:reviewer"}, {"--role", "reviewer=codex"}, {"--role", "reviewer=codex --no-daemon"}} {
		same(t, actions(s.plan(args...)), obj{"role:reviewer": "none"})
	}
	s.apply("--role", "x=codex -m y")
	same(t, s.registry(s.roles).argv()["x"], "codex --no-daemon -m y")
	s.undo()
	same(t, s.slurp(s.roles), text)
}

func line2(v any) string { return strings.TrimSpace(string(encode(v))) }

// 项目中覆盖掉参数的角色也要列出。写错的条目不影响其他检查。
func TestWarningCoversProjectsAndBrokenRoles(t *testing.T) {
	s := newSetup(t)
	s.script("codex", solo)
	s.put(s.roles, `{"roles": {"reviewer": {"kind": "codex", "argv": ["codex", "--no-daemon"]}, "old": {"kind": "codex", "argv": ["codex"]}}, "projects": [
		{"name": "demo", "roles": {"reviewer": {"argv": ["codex"]}}}, {"name": "short", "roles": {"reviewer": {"kind": "codex", "argv": ["codex"]}}},
		{"name": "same", "roles": {"reviewer": {"duty": "x"}, "old": {"kind": "codex", "argv": ["codex"]}}}, {"name": "none", "exclude_roles": ["old"]}]}`)
	contains(t, s.warning()["roles"].(string), "角色 old、reviewer（项目 demo）、reviewer（项目 short） 没有带")
	for _, roles := range []string{`{"bad": {"kind": "codex", "argv": 1}}`, `{"bad": {"kind": "codex"}}`, `{"bad": 1}`, `{"bad": "codex"}`, "[]", `{"bad": {"kind": "codex", "argv": [1]}}`, `{"bad": {"kind": "codex", "argv": ["codex", 1]}}`, `{"bad": {"kind": "codex", "argv": ["other"]}}`} {
		for n, text := range []string{`{"roles": ` + roles + `}`, `{"roles": {}, "projects": [{"name": "p", "roles": ` + roles + `}]}`, `{"roles": ` + roles + `, "projects": 1}`} {
			s.put(s.roles, text)
			w := s.warning() // 不返回内部错误，写错的角色不另外提示加参数
			same(t, []any{text, w["id"], w["roles"]}, []any{text, "codex-daemon", nil})
			if n == 0 && roles != "[]" {
				s.is("roles=conflict")
			}
		}
	}
}

func TestComponents(t *testing.T) {
	s := newSetup(t)
	s.script("handoff", `echo '{"version": "1", "capabilities": ["ledger.v1"]}'`)
	rows := map[string]obj{}
	for _, v := range s.setup("check").val["components"].([]any) {
		rows[v.(obj)["name"].(string)] = v.(obj)
	}
	same(t, []any{rows["handoff"]["state"], rows["hv"]["state"]}, []any{"outdated", "missing"})
	contains(t, rows["handoff"]["detail"].(string), "task.wait")
	same(t, rows["herdr-mods"] == nil, true)
}

// 版本与 hr 不同的命令仍可使用，但要明确提醒一起更新。
func TestMixedVersionsAreReported(t *testing.T) {
	s := newSetup(t)
	own, _ := json.Marshal(obj{"version": s.setup("check").val["version"], "capabilities": []string{"task.wait"}})
	s.script("handoff", "echo '"+string(own)+"'")
	s.script("hv", `echo '{"version": "0.0.1"}'`)
	s.script("herdr-mods", `echo '{"version": "0.0.2"}'`)
	s.script("ask-human", "exit 1")
	got := map[string]string{}
	for _, v := range s.setup("check").val["components"].([]any) {
		c := v.(obj)
		detail, _ := c["detail"].(string)
		got[c["name"].(string)] = c["state"].(string) + " " + detail
	}
	same(t, []string{got["handoff"], got["herdr-prefs"]}, []string{"current ", ""})
	contains(t, got["hv"], "current 版本是 0.0.1，hr 是 ")
	contains(t, got["herdr-mods"], "请一起更新")
	contains(t, got["ask-human"], "无法读取版本")
}

func TestDoctorReportsRules(t *testing.T) {
	s := newSetup(t)
	rows := s.doctorAlone()
	same(t, []any{rows["技能/claude"]["status"], rows["全局规则/codex"]["status"], rows["技能/agy"]}, []any{"warn", "warn", nil})
	contains(t, rows["技能/claude"]["detail"].(string), "hr setup plan")
}

// 写出内置说明时不经过软链接，不碰链接指向的用户文件。
func TestBuiltinGuidesNeverFollowLinks(t *testing.T) {
	s := newSetup(t)
	s.expect(0, "card", "dev")
	dirs, _ := filepath.Glob(s.home + "/.local/share/outrider/guides-*")
	same(t, len(dirs), 1)
	dir := dirs[0]
	for _, inner := range []string{"", "/cards", "/skill/references"} {
		mine := s.home + "/mine"
		own := s.put(mine+"/dev.md", "私人内容")
		check(t, os.Rename(dir+inner, s.home+"/aside"))
		link(t, mine, dir+inner)
		before := s.tree()
		s.fails("软链接", "plan", "card:dev")
		contains(t, s.expect(1, "card", "dev").err, "软链接")
		same(t, s.tree(), before)
		same(t, s.slurp(own), "私人内容")
		check(t, os.Remove(dir+inner))
		check(t, os.Rename(s.home+"/aside", dir+inner))
	}
	// 文件本身是链接时换成普通文件，不写入它指向的文件。
	own, card := s.put(s.home+"/mine/dev.md", "私人内容"), dir+"/cards/dev.md"
	want := s.slurp(card)
	check(t, os.Remove(card))
	link(t, own, card)
	s.plan("card:dev")
	same(t, []any{s.slurp(own), s.slurp(card), mode(t, card).IsRegular()}, []any{"私人内容", want, true})
}

// 环境变量中的 link/.. 是链接所指目录的上一级，与客户端自己打开时一致。
func TestCustomLocationsBehindLinks(t *testing.T) {
	s := newSetup(t)
	check(t, os.MkdirAll(s.home+"/target/child", 0o755))
	link(t, s.home+"/target/child", s.home+"/link")
	up := s.home + "/link/.."
	env := []string{"CLAUDE_CONFIG_DIR=" + up, "CODEX_HOME=" + up, "ZDOTDIR=" + up}
	names := []string{"prompt:claude", "skill:claude", "prompt:codex", "hook:codex"}
	if runtime.GOOS == "darwin" {
		names = append(names, "zsh")
	}
	for _, name := range []string{"CLAUDE.md", "AGENTS.md", ".zshrc"} {
		s.put(s.home+"/"+name, "# 别处\n")
		s.put(s.home+"/target/"+name, "# 原有\n")
	}
	before := s.tree()
	s.applyWith(env, names...)
	for path, text := range s.tree() {
		if strings.Contains(path, "target/") || strings.Contains(path, ".local/") {
			continue
		}
		same(t, []any{path, text}, []any{path, before[path]})
	}
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		contains(t, s.slurp(s.home+"/target/"+name), begin)
	}
	for id, state := range each(s.with(env, 0, "check"), "state") {
		if slices.Contains(names, id) {
			same(t, []any{id, state}, []any{id, "current"})
		}
	}
}

// .. 之前不是可用的目录时，系统打不开这个路径。所有命令都在写入之前拒绝。
func TestUnusableLocationsAreRefused(t *testing.T) {
	s := newSetup(t)
	link(t, s.home+"/missing/child", s.home+"/dead")
	link(t, s.put(s.home+"/target/file", "文件"), s.home+"/file")
	s.put(s.home+"/target/CLAUDE.md", "# 原有\n")
	before := s.tree()
	for _, name := range []string{"XDG_STATE_HOME", "XDG_DATA_HOME", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "ZDOTDIR", "HERDR_ROLES_REGISTRY", "HERDR_ROLES_STATE_DIR"} {
		for _, bad := range []string{"/dead/..", "/file/..", "/none/../x"} {
			env := []string{name + "=" + s.home + bad}
			for _, args := range [][]string{{"check"}, {"plan", "prompt:claude"}, {"apply", "--role", "writer=claude", "--digest", "x"}, {"undo"}, {"recover"}} {
				contains(t, s.with(env, 1, args...).get("error"), name)
			}
			for _, args := range [][]string{{"init"}, {"card", "dev"}, {"doctor"}} {
				r := s.run(s.home, "", env, append([]string{s.bin + "/hr"}, args...)...)
				same(t, r.code, 1)
				contains(t, r.err, name)
			}
			r := s.run(s.home, "{}", append(env, "HC_TERMINAL_ID=t1"), s.bin+"/hr", "hook", "claude")
			same(t, r.code, 0) // 不让客户端启动失败
			contains(t, r.out, name)
			same(t, s.tree(), before)
		}
	}
	same(t, s.expect(0, "--version").code, 0)
	s.put(s.registryFile(), `{"roles": {}, "projects": [{"root": "~/dead/.."}]}`)
	contains(t, s.expect(1, "ls").err, "不是可用的目录")
}

// 脚本漏传摘要时不能当作已经完成。
func TestEmptyDigestIsRefused(t *testing.T) {
	s := newSetup(t)
	s.put(s.registryFile(), `{"roles": {"dev": {"kind": "claude", "argv": ["claude"]}}}`)
	before := s.tree()
	for _, empty := range [][]string{{"--digest="}, {"--digest", ""}} {
		s.with(nil, 1, append([]string{"undo"}, empty...)...)
		s.with(nil, 1, append([]string{"apply", "--role", "dev=claude"}, empty...)...)
	}
	same(t, s.tree(), before)
}
