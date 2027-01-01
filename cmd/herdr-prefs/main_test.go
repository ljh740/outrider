package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ljh740/outrider/internal/testkit"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m, "prefs")) }

var program = sync.OnceValues(func() (string, error) { return testkit.Build("herdr-prefs", ".", testkit.RaceOn) })

type obj = map[string]any

var ansi = slices.Repeat([]any{"#000000"}, 16)

func paint(more obj) obj {
	out := obj{"background": "#101010", "foreground": "#eeeeee", "selection": "#333333", "ansi": ansi}
	maps.Copy(out, more)
	return out
}

func plus(base obj, more obj) obj {
	out := maps.Clone(base)
	maps.Copy(out, more)
	return out
}

func pick(all any, names ...string) obj {
	out := obj{}
	for _, n := range names {
		out[n] = all.(obj)[n]
	}
	return out
}

// 含有 private- 的内容都不能离开本机。
var (
	settings = obj{
		"zoom": 1.1, "font": "霞鹜文楷 Mono", "theme": obj{"light": "paper", "dark": "night"}, "colors": obj{"accent": "#ff8800", "api_key": "private-color", "border": "private-value"},
		"layouts": obj{"main": obj{"compact": true, "ssh_host": "private-host"}, "private-layout": obj{"session_id": "private-session"}}, "sounds": obj{"enabled": false, "done": "/private-sound/ding.mp3"},
		"core": "/opt/private-core", "worktrees": obj{"directory": "~/private-work"}, "telemetry": "private-telemetry", "future_option": "private-future",
	}
	keys = obj{
		"global": obj{"ctrl-shift-t": "tab.new", "alt-1": "space.select:1", "ctrl-shift-r": obj{"command": "layout.resize", "args": obj{"id": "sidebar", "px": 240}},
			"alt-2": "personal-agents.select-2", "alt-m": "mod.open:machine-panel", "alt-x": obj{"command": "tab.new", "args": obj{"argv": []any{"private-argv"}}},
			"alt-y": "space.new:private-space"},
		"terminal": obj{"ctrl-left": "send:\x1bb", "alt-p": "send:private-password\r", "ctrl-1": "terminal"},
	}
)

type world struct {
	*testkit.Sandbox
	app, repo string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	t.Parallel()
	s := testkit.NewSandbox(t)
	w := &world{s, s.Root + "/app", s.Root + "/repo"}
	s.Env = append(s.Env, "HERDR_APP_HOME="+w.app, "XDG_STATE_HOME="+s.Root+"/state")
	w.write(w.app, "settings.json", settings)
	w.write(w.app, "keys.json", keys)
	w.write(w.app, "themes/night.json", paint(nil))
	w.write(w.app, "layouts/work.json", obj{"id": "root", "machine_id": "private-machine", "env": obj{"PIN": "private-pin"}, "hosts": []any{"private-host"}})
	w.write(w.app, "shared.json", obj{"private": "private-shared"})
	return w
}

func (w *world) write(dir, rel string, v any) {
	w.Helper()
	text, ok := v.(string)
	if !ok {
		data, err := json.Marshal(v)
		w.OK(err)
		text = string(data)
	}
	w.Put(dir+"/"+rel, text)
}

func (w *world) read(dir, rel string) (v obj) {
	w.Helper()
	w.OK(json.Unmarshal([]byte(w.Get(dir+"/"+rel)), &v))
	return v
}

// same 按 JSON 的值比较。
func (w *world) same(got, want any) {
	w.Helper()
	a, err := json.Marshal(got)
	w.OK(err)
	b, err := json.Marshal(want)
	w.OK(err)
	var x, y any
	w.OK(json.Unmarshal(a, &x))
	w.OK(json.Unmarshal(b, &y))
	if !reflect.DeepEqual(x, y) {
		w.Fatalf("得到 %s\n应为 %s", a, b)
	}
}

func (w *world) has(text string, want ...string) {
	w.Helper()
	for _, s := range want {
		if !strings.Contains(text, s) {
			w.Fatalf("%s\n应含有 %s", text, s)
		}
	}
}

func (w *world) lacks(text string, bad ...string) {
	w.Helper()
	for _, s := range bad {
		if strings.Contains(text, s) {
			w.Fatalf("%s\n不应含有 %s", text, s)
		}
	}
}

func (w *world) run(args ...string) testkit.Result {
	w.Helper()
	file, err := program()
	w.OK(err)
	return w.Run(nil, append([]string{file}, args...)...)
}

func (w *world) ok(args ...string) string {
	w.Helper()
	r := w.run(args...)
	if r.Code != 0 || r.Err != "" {
		w.Fatal(args, r)
	}
	return r.Out
}

// refuse 要求拒绝，说明中含有 why，并且两个目录都没有变化。返回全部输出。
func (w *world) refuse(why string, args ...string) string {
	w.Helper()
	app, repo := w.Files(w.app), w.Files(w.repo)
	r := w.run(args...)
	if r.Code != 1 || !strings.Contains(r.Err, why) || !strings.HasPrefix(r.Err, "herdr-prefs：") {
		w.Fatal(args, r, " 应说明 ", why)
	}
	w.same([]any{w.Files(w.app), w.Files(w.repo)}, []any{app, repo})
	return r.Out + r.Err
}

func TestExportOnlyKnownValues(t *testing.T) {
	w := newWorld(t)
	original := w.Files(w.app)
	text := w.ok("export", "--to", w.repo, "--theme", "night")
	w.has(text, "预览")
	w.same(w.Files(w.repo), obj{})
	text += w.ok("export", "--to", w.repo, "--theme", "night", "--apply")
	files := w.Files(w.repo)
	w.same(slices.Sorted(maps.Keys(files)), []string{"keys.json", "settings.json", "themes/night.json"})
	w.lacks(text+strings.Join(slices.Collect(maps.Values(files)), ""), "private-")
	w.same(w.read(w.repo, "settings.json"), plus(pick(settings, "zoom", "font", "theme"), obj{"colors": obj{"accent": "#ff8800"}, "sounds": obj{"enabled": false}}))
	w.same(w.read(w.repo, "keys.json"), obj{
		"global":   pick(keys["global"], "ctrl-shift-t", "alt-1", "ctrl-shift-r", "alt-2", "alt-m"),
		"terminal": pick(keys["terminal"], "ctrl-left", "ctrl-1")})
	w.has(text, "settings.json core", "settings.json sounds done", "settings.json future_option", "keys.json terminal alt-p", "keys.json global alt-x")
	w.same(w.Files(w.app), original)
	w.has(w.ok("export", "--to", w.repo, "--theme", "night", "--apply"), "没有需要改动")

	// 目标已有不同内容时不覆盖，--replace 后可以撤销。
	w.write(w.repo, "settings.json", obj{"zoom": 2})
	w.refuse("已存在", "export", "--to", w.repo, "--apply")
	w.ok("export", "--to", w.repo, "--replace", "--apply")
	w.ok("rollback", "--to", w.repo, "--apply")
	w.same(w.read(w.repo, "settings.json"), obj{"zoom": 2})
	w.refuse("重叠", "export", "--to", w.app+"/out", "--apply")
	w.refuse("重叠", "export", "--to", w.Root, "--apply")
	if _, err := os.Stat(w.Root + "/APP"); err == nil { // 不区分大小写的文件系统
		for _, alias := range []string{"APP", "APP/out", "App/new/deep"} {
			w.refuse("重叠", "export", "--to", w.Root+"/"+alias, "--replace", "--apply")
		}
	}
}

func TestPrivateThemesAreRefused(t *testing.T) {
	w := newWorld(t)
	for _, v := range []obj{paint(obj{"note": "private-x"}), paint(obj{"background": "private-x"}), paint(obj{"ansi": []any{"#000000"}}), paint(obj{"colors": obj{"accent": "/private-x"}}), {"background": "#101010"}} {
		w.write(w.app, "themes/bad.json", v)
		w.lacks(w.refuse("颜色以外", "export", "--to", w.repo, "--theme", "bad"), "private-x")
	}
	w.refuse("无效", "export", "--to", w.repo, "--theme", "../settings")
	w.refuse("找不到", "export", "--to", w.repo, "--theme", "missing")
}

func TestImportMergesAndKeepsLocalChanges(t *testing.T) {
	w := newWorld(t)
	base, laptop := w.repo+"/common", w.repo+"/hosts/laptop"
	w.write(base, "settings.json", obj{"zoom": 1.1, "font_size": 14, "colors": obj{"canvas": "#222222"}, "sounds": obj{"enabled": false}})
	w.write(base, "keys.json", obj{"global": obj{"alt-9": "space.next"}})
	w.write(base, "themes/day.json", paint(nil))
	w.write(laptop, "settings.json", obj{"font_size": 16})
	both := []string{"import", "--from", base, "--from", laptop}
	apply := append(slices.Clone(both), "--apply")
	original := w.Files(w.app)
	w.has(w.ok(both...), "settings.json font_size = 16", "预览")
	w.same(w.Files(w.app), original)
	w.ok(apply...)
	got := w.read(w.app, "settings.json")
	w.same(got, plus(settings, obj{"font_size": 16, "colors": plus(settings["colors"].(obj), obj{"canvas": "#222222"})}))
	w.same(w.read(w.app, "keys.json"), plus(keys, obj{"global": plus(keys["global"].(obj), obj{"alt-9": "space.next"})}))
	w.has(w.ok(apply...), "没有需要改动")

	// 本机未改过的项随仓库更新。
	w.write(laptop, "settings.json", obj{"font_size": 17})
	w.ok(apply...)
	w.same(w.read(w.app, "settings.json")["font_size"], 17)
	// 本机改过的项不覆盖，也不影响同一文件的其他内容。
	w.write(w.app, "settings.json", plus(got, obj{"font_size": 20, "zoom": 2}))
	w.write(laptop, "settings.json", obj{"font_size": 18})
	text := w.refuse("不同的设置", apply...)
	w.has(text, "settings.json zoom", "settings.json font_size")
	w.lacks(text, "canvas")
	w.ok(append(slices.Clone(apply), "--replace")...)
	w.same(w.read(w.app, "settings.json")["font_size"], 18)
	w.ok("rollback", "--apply")
	w.same(w.read(w.app, "settings.json")["font_size"], 20)
	// 用户删除过的项视为改动。
	delete(got, "font_size")
	w.write(w.app, "settings.json", got)
	w.refuse("font_size", "import", "--from", laptop, "--apply")
}

// 只改导入的项，其余内容逐字节保留。
func TestImportKeepsTheRestOfTheFile(t *testing.T) {
	w := newWorld(t)
	const text = "{\n\t\"zoom\": 1.10,   \"future\": [1e3, \"\\ud83d\"],\n\t\"colors\": {\"accent\": \"#ff8800\"}\n}"
	w.write(w.app, "settings.json", text)
	w.write(w.repo, "settings.json", obj{"zoom": 1.2, "colors": obj{"canvas": "#222222"}})
	w.ok("import", "--from", w.repo, "--replace", "--apply")
	w.same(w.Get(w.app+"/settings.json"), "{\n\t\"zoom\": 1.2,   \"future\": [1e3, \"\\ud83d\"],\n\t\"colors\": {\"accent\": \"#ff8800\",\n\t\t\"canvas\": \"#222222\"}\n}")
	w.ok("rollback", "--apply")
	w.same(w.Get(w.app+"/settings.json"), text)
	w.write(w.app, "settings.json", `{"zoom": 1.2, "zoom": 1, "colors": {}}`)
	w.refuse("", "import", "--from", w.repo, "--replace", "--apply") // 无法确定改哪一个
}

func TestLayoutsAreIgnored(t *testing.T) {
	w := newWorld(t)
	w.write(w.repo, "settings.json", obj{"zoom": 1.1})
	w.write(w.repo, "layouts/work.json", obj{"id": "private-x"})
	before := w.Files(w.app)
	text := w.ok("import", "--from", w.repo, "--apply")
	w.has(text, "layouts 不会导入")
	w.lacks(text, "private-x")
	w.same(w.Files(w.app), before)
}

func TestRollbacksReturnToTheOriginal(t *testing.T) {
	w := newWorld(t)
	original := w.Files(w.app)
	for _, size := range []int{15, 16} {
		w.write(w.repo, "settings.json", obj{"font_size": size})
		w.ok("import", "--from", w.repo, "--apply")
	}
	w.has(w.ok("rollback"), "撤销：导入偏好", "预览")
	w.ok("rollback", "--apply")
	w.same(w.read(w.app, "settings.json")["font_size"], 15)
	w.ok("rollback", "--apply")
	w.same(w.Files(w.app), original)
	w.refuse("没有可以撤销", "rollback", "--apply")
}

func TestImportRejectsActiveOrUnknownContent(t *testing.T) {
	w := newWorld(t)
	key := func(action any) obj { return obj{"global": obj{"a": action}} }
	call := func(name string, args any) obj { return key(obj{"command": name, "args": args}) }
	for _, c := range []struct {
		rel string
		v   any
	}{
		{"settings.json", obj{"zoom": 1.2, "core": "/tmp/private-x"}}, {"settings.json", obj{"zoom": 1.2, "sounds": obj{"done": "private-x"}}}, {"settings.json", obj{"zoom": 99}},
		{"settings.json", obj{"zoom": true}}, {"settings.json", obj{"zoom": "1"}}, {"settings.json", obj{"layouts": obj{"main": obj{"token": "private-x"}}}}, {"settings.json", obj{"font": "../private-x"}},
		{"settings.json", obj{"font": "a\n"}}, {"settings.json", obj{"theme": obj{}}}, {"settings.json", obj{"theme": obj{"other": "a"}}}, {"settings.json", obj{"option_as_alt": "up"}},
		{"settings.json", obj{"colors": "#ffffff"}}, {"settings.json", obj{"layouts": obj{"main": "private-x"}}}, {"settings.json", obj{"layouts": obj{"main": obj{"compact": true}}}},
		{"settings.json", obj{"colors": obj{"api_key": "private-x"}}}, {"settings.json", obj{"colors": obj{"api_key": "#ffffff"}}}, {"settings.json", obj{"colors": obj{"accent": "private-x"}}},
		{"keys.json", call("layout.show", obj{"id": "private-x"})}, {"keys.json", key("app.settings:private-x")},
		{"keys.json", key("send:private-x")}, {"keys.json", key("send:\x1bb\n")}, {"keys.json", key("terminal.open:private-x")},
		{"keys.json", call("pane.split", obj{"direction": "right", "argv": []any{"private-x"}})}, {"keys.json", call("pane.split", []any{})}, {"keys.json", call("pane.split", nil)},
		{"keys.json", call("terminal.send_key", obj{"keys": "private-x"})}, {"keys.json", key("tab.new:private-x")}, {"keys.json", key("space.select:100")}, {"keys.json", key("space.select:１")},
		{"keys.json", key("machine-panel.x:private-x")}, {"keys.json", obj{"other": obj{"a": "tab.new"}}}, {"keys.json", key([]any{"tab.new"})}, {"keys.json", key(obj{"command": "tab.new", "x": 1})},
		{"keys.json", key("app.unknown")}, {"keys.json", key("send:\x1b]0;private-x\x07")}, {"keys.json", obj{"global": obj{"": "tab.new"}}},
	} {
		w.OK(os.RemoveAll(w.repo))
		w.write(w.repo, c.rel, c.v)
		w.lacks(w.refuse("不能导入", "import", "--from", w.repo, "--replace", "--apply"), "private-x")
	}
	w.write(w.repo, "keys.json", "{")
	w.refuse("JSON", "import", "--from", w.repo, "--apply")
	w.write(w.repo, "keys.json", obj{"global": []any{}})
	w.refuse("应为对象", "import", "--from", w.repo, "--apply")
	w.OK(os.Mkdir(w.Root+"/empty", 0o755))
	w.refuse("没有可导入", "import", "--from", w.Root+"/empty", "--apply")
	w.refuse("找不到目录", "import", "--from", w.Root+"/none", "--apply")
	w.write(w.Root+"/odd", "themes/.hidden.json", paint(nil))
	w.refuse("无效", "import", "--from", w.Root+"/odd", "--apply")
}

// 每条规则都有一个会放行的值，并且导入后原样写入。
func TestImportAcceptsKnownContent(t *testing.T) {
	w := newWorld(t)
	w.OK(os.Remove(w.app + "/settings.json"))
	w.OK(os.Remove(w.app + "/keys.json"))
	colors := obj{}
	for _, n := range strings.Fields("background canvas chrome surface popover raised hover selected border input foreground muted dim accent accent_foreground solid solid_foreground selection working blocked done idle unknown") {
		colors[n] = "#11223344"
	}
	for i := range 16 {
		colors[fmt.Sprint("ansi", i)] = "accent"
	}
	all := obj{"zoom": 0.5, "font": "a", "ui_font": "霞鹜 x.+-_1", "font_size": 100, "font_weight": 100, "font_weight_bold": 900, "font_ligatures": true, "terminal_line_height": 2,
		"terminal_cell_width": 0.8, "terminal_scroll_speed": 0.1, "terminal_rtl": false, "minimum_contrast": 0, "pane_scrollbars": true, "copy_on_select": true,
		"option_as_alt": "both", "appearance": "dark", "theme": "night", "colors": colors, "sounds": obj{"enabled": true}}
	global := obj{}
	for i, action := range []any{"terminal", "app.show_all", "tab.select:99", "tab.move:3", obj{"command": "tab.move", "args": obj{"by": -99}}, "pane.go:left", obj{"command": "pane.resize", "args": obj{"direction": "up", "px": -10000}},
		"terminal.adjust_selection:page_up", "terminal.scroll:-20", obj{"command": "terminal.scroll", "args": obj{"to": "top", "pages": 1.5}}, "layout.switch:主 1", "app.theme:night", "layout.toggle:tabs",
		obj{"command": "layout.resize", "args": obj{"id": "main", "weight": 2}}, "app.settings:keyboard", "my-panel.select-1", obj{"command": "my-panel.x"}, nil,
		"send:\x1b[1;5C", "send:\x1b\x7f", "send:\x03", "send:\x7f", "send:\x1bOP", "send:\x1b\\"} {
		global[fmt.Sprint("ctrl-", i)] = action
	}
	keys := obj{"global": global, "terminal": obj{"!": "tab.new"}, "layout:主": obj{"a": "tab.new"}, "mod:my-panel": obj{"a": "my-panel.x"}}
	w.write(w.repo, "settings.json", all)
	w.write(w.repo, "keys.json", keys)
	w.ok("import", "--from", w.repo, "--apply")
	w.same(w.read(w.app, "settings.json"), all)
	w.same(w.read(w.app, "keys.json"), keys)
}

func TestLinksAndOddLocalFiles(t *testing.T) {
	w := newWorld(t)
	w.write(w.repo, "settings.json", obj{"colors": obj{"accent": "#111111"}})
	w.write(w.app, "settings.json", obj{"colors": "odd"})
	w.refuse("对象", "import", "--from", w.repo, "--replace", "--apply")
	dotfile := w.Put(w.Root+"/dotfiles.json", "{}")
	w.OK(os.Remove(w.app + "/settings.json"))
	w.OK(os.Symlink(dotfile, w.app+"/settings.json"))
	w.refuse("软链接", "import", "--from", w.repo, "--replace", "--apply")
	w.refuse("软链接", "export", "--to", w.repo, "--apply")
	w.same(w.Get(dotfile), "{}")
}

func TestRoundTrip(t *testing.T) {
	w := newWorld(t)
	w.ok("export", "--to", w.repo, "--theme", "night", "--apply")
	w.app = w.Root + "/other"
	w.OK(os.Mkdir(w.app, 0o755))
	w.Env = append(w.Env, "HERDR_APP_HOME="+w.app)
	w.ok("import", "--from", w.repo, "--apply")
	w.same(w.Files(w.app), w.Files(w.repo))
	w.ok("rollback", "--apply")
	w.same(w.Files(w.app), obj{})
}

func TestUsage(t *testing.T) {
	w := newWorld(t)
	for _, args := range [][]string{{}, {"bogus"}, {"export"}, {"import"}, {"export", "--to"}, {"import", "--from", w.repo, "x"}, {"rollback", "--bogus"},
		{"export", "--to", ""}, {"import", "--from="}, {"rollback", "--to", ""}} {
		w.same(w.run(args...).Code, 2)
	}
	w.Env = append(w.Env, "HERDR_APP_HOME="+filepath.Join(w.Root, "none"))
	w.refuse("找不到 App 目录", "import", "--from", w.repo, "--apply")
	w.refuse("找不到 App 目录", "export", "--to", w.repo, "--apply")
}

// 撤销记录缺少内容，或 App 目录已换成另一个时，不撤销，也不删除文件。
func TestRollbackNeedsItsOwnRecord(t *testing.T) {
	prepare := func(t *testing.T) *world {
		w := newWorld(t)
		w.write(w.app, "settings.json", obj{"zoom": 1.1})
		w.write(w.repo, "settings.json", obj{"zoom": 1.5})
		w.ok("import", "--from", w.repo, "--replace", "--apply")
		return w
	}
	t.Run("缺少原内容的摘要", func(t *testing.T) {
		w := prepare(t)
		found, _ := filepath.Glob(w.Root + "/state/herdr-prefs/*/txn/*/journal.json")
		w.Put(found[0], regexp.MustCompile(`(?m)^ *"old": "[0-9a-f]+",\n`).ReplaceAllString(w.Get(found[0]), ""))
		w.refuse("已损坏", "rollback", "--apply")
	})
	t.Run("换了目录", func(t *testing.T) {
		w := prepare(t)
		w.OK(os.Rename(w.app, w.Root+"/moved"))
		w.OK(os.CopyFS(w.app, os.DirFS(w.Root+"/moved")))
		w.refuse("已不是原来的目录", "rollback", "--apply")
	})
}

// 导出到重新建立的目录时从头记录，不受原来的记录影响。
func TestExportToRecreatedFolder(t *testing.T) {
	w := newWorld(t)
	w.ok("export", "--to", w.repo, "--apply")
	w.OK(os.Rename(w.repo, w.Root+"/moved"))
	w.ok("export", "--to", w.repo, "--apply")
	w.ok("rollback", "--to", w.repo, "--apply")
	if left, err := os.ReadDir(w.repo); err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
	odd := w.Root + "/o\x1b[31mdd"
	for _, args := range [][]string{{"export", "--to", odd}, {"export", "--to", odd, "--apply"}} {
		if out := w.ok(args...); strings.Contains(out, "\x1b") || !strings.Contains(out, `o\x1b[31mdd`) {
			t.Fatalf("%q", out)
		}
	}
}
