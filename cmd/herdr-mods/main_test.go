package main

import (
	"encoding/json"
	"io/fs"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ljh740/outrider/internal/testkit"
	panels "github.com/ljh740/outrider/mods"
)

func TestMain(m *testing.M) { os.Exit(testkit.Main(m, "mods")) }

var all = []string{"handoff", "machine-panel", "personal-agents", "personal-spaces", "recent-agents"}

type catalog struct {
	Schema int                       `json:"schema"`
	Panels map[string]map[string]any `json:"panels"`
}

func (c catalog) files(name string) (out []string) {
	for _, f := range c.Panels[name]["files"].([]any) {
		out = append(out, f.(string))
	}
	return out
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func current() (c catalog) {
	must(0, json.Unmarshal(must(fs.ReadFile(panels.Files, "panels.json")), &c))
	return c
}

func content(name, file string) string { return string(must(fs.ReadFile(panels.Files, name+"/"+file))) }

// 三个版本的程序：当前版；清单中去掉 recent-agents/hv-return.js 的版本；在此之上改了 main.js、增加 extra.js 的版本。
const (
	now     = "now"
	dropped = "dropped"
	next    = "next"
)

var programs = map[string]func() (string, error){now: program(now), dropped: program(dropped), next: program(next)}

func program(version string) func() (string, error) {
	return sync.OnceValues(func() (string, error) {
		changed := map[string]string{}
		if version != now {
			c := current()
			files := slices.DeleteFunc(c.files("recent-agents"), func(f string) bool { return f == "hv-return.js" })
			if version == next {
				files = slices.Insert(files, len(files)-1, "extra.js")
				changed["recent-agents/extra.js"], changed["recent-agents/main.js"] = "next", "import './extra.js';"
			}
			c.Panels["recent-agents"]["files"] = files
			changed["panels.json"] = string(must(json.Marshal(c)))
		}
		dir := filepath.Join(testkit.Dir, "source", version)
		replace := map[string]string{}
		for file, text := range changed {
			to := filepath.Join(dir, file)
			must(0, os.MkdirAll(filepath.Dir(to), 0o755))
			must(0, os.WriteFile(to, []byte(text), 0o644))
			replace[must(filepath.Abs("../../mods/"+file))] = to
		}
		must(0, os.MkdirAll(dir, 0o755))
		must(0, os.WriteFile(dir+".json", must(json.Marshal(map[string]any{"Replace": replace})), 0o644))
		return testkit.Build("herdr-mods-"+version, ".", testkit.RaceOn, "-overlay", dir+".json")
	})
}

type world struct {
	*testkit.Sandbox
	app     string
	version string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	t.Parallel()
	s := testkit.NewSandbox(t)
	w := &world{s, s.Root + "/app", now}
	s.Env = append(s.Env, "HERDR_APP_HOME="+w.app, "XDG_STATE_HOME="+s.Root+"/state")
	w.Put(w.app+"/mods/spaces/main.js", "shipped")
	w.Put(w.app+"/machine-panel.json", `{"targets": []}`)
	return w
}

func (w *world) run(args ...string) testkit.Result {
	w.Helper()
	file, err := programs[w.version]()
	w.OK(err)
	return w.Run(nil, append([]string{file}, args...)...)
}

// ok 要求成功，返回标准输出。
func (w *world) ok(args ...string) string {
	w.Helper()
	r := w.run(args...)
	if r.Code != 0 || r.Err != "" {
		w.Fatal(args, r)
	}
	return r.Out
}

// refuse 要求拒绝，说明中含有 why，并且 App 目录没有变化。
func (w *world) refuse(why string, args ...string) {
	w.Helper()
	before := w.files()
	if r := w.run(args...); r.Code != 1 || !strings.Contains(r.Err, why) || !strings.HasPrefix(r.Err, "herdr-mods：") {
		w.Fatal(args, r, " 应说明 ", why)
	}
	w.same(w.files(), before)
}

func (w *world) files() map[string]string { w.Helper(); return w.Files(w.app) }

func (w *world) same(got, want any) {
	w.Helper()
	if !reflect.DeepEqual(got, want) {
		w.Fatalf("得到 %.2000v\n应为 %.2000v", got, want)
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

func (w *world) states() map[string]string {
	w.Helper()
	var r struct {
		AppHome string `json:"app_home"`
		Panels  map[string]struct{ State string }
	}
	w.OK(json.Unmarshal([]byte(w.ok("status", "--json")), &r))
	out := map[string]string{}
	for name, p := range r.Panels {
		out[name] = p.State
	}
	return out
}

func (w *world) state(panel, want string) { w.Helper(); w.same(w.states()[panel], want) }

// with 返回其余面板都未安装时的状态。
func with(installed map[string]string) map[string]string {
	out := map[string]string{}
	for _, name := range all {
		out[name] = "available"
	}
	maps.Copy(out, installed)
	return out
}

func TestCatalog(t *testing.T) {
	c := current()
	if got := slices.Sorted(maps.Keys(c.Panels)); !slices.Equal(got, all) {
		t.Fatal(got)
	}
	for name, p := range c.Panels {
		files := c.files(name)
		if files[len(files)-1] != "main.js" || len(p["access"].([]any)) == 0 {
			t.Error(name, files)
		}
		for _, f := range files {
			if content(name, f) == "" {
				t.Error(name, f)
			}
		}
	}
}

func TestPreviewInstallUninstall(t *testing.T) {
	w := newWorld(t)
	original := w.files()
	w.has(w.ok("install", "--all"), "预览", "新增  "+w.app+"/mods/handoff/main.js")
	w.same(w.files(), original)
	w.same(len(w.Files(w.Root+"/state")), 0)
	w.has(w.ok("install", "machine-panel", "--apply"), "增删 hc 机器连接")
	w.same(w.states(), with(map[string]string{"machine-panel": "installed"}))
	w.has(w.ok("install", "machine-panel", "--apply"), "没有需要改动")
	w.ok("install", "--all", "--apply")
	for name, state := range w.states() {
		w.same([]string{name, state}, []string{name, "installed"})
	}
	w.has(w.ok("status"), "App 目录："+w.app, "已安装", "- 运行 git 和 hc machine ls")
	var s struct {
		Schema int
		Panels []string
	}
	w.OK(json.Unmarshal([]byte(w.ok("selection")), &s))
	w.same([]any{s.Schema, s.Panels}, []any{1, all})
	w.Put(w.app+"/mods/handoff/gpui-kit.d.ts", "generated")
	w.Put(w.app+"/mods/handoff/notes.txt", "mine")
	w.Put(w.app+"/mods/recent-agents/jsconfig.json", "generated")
	w.has(w.ok("uninstall", "--all", "--apply"), "不属于本工具的文件，已保留（gpui-kit.d.ts、notes.txt）", "仅剩 App 生成的文件，可自行删除（jsconfig.json）")
	original["mods/handoff/gpui-kit.d.ts"], original["mods/handoff/notes.txt"], original["mods/recent-agents/jsconfig.json"] = "generated", "mine", "generated"
	w.same(w.files(), original)
	dirs := must(os.ReadDir(w.app + "/mods"))
	w.same(len(dirs), 3) // 空目录已删除
	w.refuse("没有这些面板", "uninstall", "handoff", "--apply")
}

func TestSelection(t *testing.T) {
	w := newWorld(t)
	choice := w.Put(w.Root+"/panels.json", `{"schema": 1, "panels": ["handoff", "recent-agents"]}`)
	w.ok("install", "--selection", choice, "--apply")
	w.same(w.states(), with(map[string]string{"handoff": "installed", "recent-agents": "installed"}))
	for body, why := range map[string]string{`{"schema": 1, "panels": ["../spaces"]}`: "没有这些面板", `{"schema": 2, "panels": []}`: "格式", "[]": "格式", "x": "JSON",
		`{"schema": 1, "panels": ["handoff"], "x": 1}`: "格式", `{"schema": 1, "panels": [1]}`: "格式", `{"schema": 1, "panels": null}`: "格式", `{"schema": 1}`: "格式"} {
		w.Put(choice, body)
		w.refuse(why, "install", "--selection", choice, "--apply")
	}
	w.refuse("一种", "install", "--apply")
	w.refuse("一种", "install", "handoff", "--all")
	w.refuse("", "install", "--selection", "", "--apply") // 脚本中的变量为空
	for _, args := range [][]string{{}, {"install", "--bogus"}, {"bogus"}, {"status", "handoff"}, {"install", "handoff", "--selection"}} {
		w.same(w.run(args...).Code, 2)
	}
}

func TestConflictsFailAsAWhole(t *testing.T) {
	w := newWorld(t)
	mine := w.Put(w.app+"/mods/recent-agents/main.js", "private")
	w.state("recent-agents", "unmanaged")
	w.refuse("recent-agents/main.js", "install", "--all", "--apply")
	original := w.files()
	w.ok("install", "--all", "--replace", "--apply")
	w.same(w.Get(mine), content("recent-agents", "main.js"))
	w.has(w.ok("rollback"), "预览", "撤销：安装 ")
	w.has(w.ok("rollback", "--apply"), "已撤销")
	w.same(w.files(), original)
	w.state("recent-agents", "unmanaged")
}

func TestIdenticalFilesAreNotAdoptedSilently(t *testing.T) {
	w := newWorld(t)
	files := current().files("handoff")
	for _, list := range [][]string{{"main.js"}, files} {
		for _, f := range list {
			w.Put(w.app+"/mods/handoff/"+f, content("handoff", f))
		}
		w.refuse("handoff/main.js", "install", "handoff", "--apply")
		w.state("handoff", "unmanaged")
	}
	original := w.files()
	w.same(strings.Count(w.ok("install", "handoff", "--replace"), "接管"), len(files))
	w.ok("install", "handoff", "--replace", "--apply")
	w.state("handoff", "installed")
	w.ok("uninstall", "handoff", "--apply")
	w.ok("rollback", "--apply")
	w.same(w.files(), original)
	w.state("handoff", "installed")
	w.ok("rollback", "--apply")
	w.same(w.files(), original)
	w.state("handoff", "unmanaged")
}

// 批量安装中只要有一个文件不归本工具，全部面板都不改动。
func TestBatchWithPartlyIdenticalFiles(t *testing.T) {
	w := newWorld(t)
	w.ok("install", "handoff", "--apply")
	for _, f := range []string{"hv-return.js", "LICENSE"} {
		w.Put(w.app+"/mods/recent-agents/"+f, content("recent-agents", f))
	}
	original := w.files()
	w.refuse("hv-return.js", "install", "--all", "--apply")
	w.same(w.states(), with(map[string]string{"handoff": "installed", "recent-agents": "unmanaged"}))
	w.same(strings.Count(w.ok("install", "--all", "--replace", "--apply"), "接管"), 2)
	w.ok("rollback", "--apply")
	w.same(w.files(), original)
	w.state("recent-agents", "unmanaged")
}

func TestManagedFilesDeletedOrRecreated(t *testing.T) {
	w := newWorld(t)
	w.ok("install", "handoff", "--apply")
	first := w.files()
	path := w.app + "/mods/handoff/main.js"
	body := w.Get(path)
	w.OK(os.Remove(path))
	w.state("handoff", "modified")
	w.has(w.ok("status"), "已修改或缺失：main.js")
	w.has(w.ok("install", "handoff", "--apply"), "新增") // 缺失的受管文件可以补回
	w.same(w.files(), first)
	w.OK(os.Remove(path))
	w.ok("uninstall", "handoff", "--apply")
	if _, err := os.Stat(w.app + "/mods/handoff"); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	w.Put(path, body) // 移除后手工放回的文件不再归本工具
	w.refuse("main.js", "install", "handoff", "--apply")
	w.refuse("main.js", "rollback", "--apply")
	w.OK(os.Remove(path))
	w.ok("rollback", "--apply")
	delete(first, "mods/handoff/main.js")
	w.same(w.files(), first)
	w.state("handoff", "modified")
}

// as 用指定版本的程序执行 f。
func (w *world) as(version string, f func()) {
	old := w.version
	w.version = version
	f()
	w.version = old
}

func TestUpgradeThatDropsAMissingFile(t *testing.T) {
	w := newWorld(t)
	w.ok("install", "recent-agents", "--apply")
	path := w.app + "/mods/recent-agents/hv-return.js"
	body := w.Get(path)
	w.OK(os.Remove(path))
	before := w.files()
	w.as(dropped, func() { w.ok("install", "recent-agents", "--apply") })
	w.Put(path, body)
	w.refuse("hv-return.js", "rollback", "--apply")
	w.ok("uninstall", "recent-agents", "--apply")
	w.same(w.Get(path), body)
	w.ok("rollback", "--apply")
	w.OK(os.Remove(path))
	w.ok("rollback", "--apply")
	w.same(w.files(), before)
}

func (w *world) managed() map[string]string {
	w.Helper()
	states, _ := filepath.Glob(w.Root + "/state/herdr-mods/*/state.json")
	if len(states) == 0 {
		return nil
	}
	var v struct {
		Data struct {
			Panels map[string]struct{ Files map[string]string }
		}
	}
	w.OK(json.Unmarshal([]byte(w.Get(states[0])), &v))
	return v.Data.Panels["recent-agents"].Files
}

// 随机混合工具操作和手工改动。不在记录中的文件，工具不能改动、删除或纳入管理。
func TestRandomSequencesNeverTouchWhatIsNotManaged(t *testing.T) {
	names := current().files("recent-agents")
	var mu sync.Mutex
	refused, accepted := 0, 0
	t.Run("seeds", func(t *testing.T) {
		for group := range 6 {
			t.Run("", func(t *testing.T) {
				w := newWorld(t)
				base := w.app + "/mods/recent-agents"
				present := func() map[string]string {
					out := map[string]string{}
					for _, p := range names {
						if data, err := os.ReadFile(base + "/" + p); err == nil {
							out[p] = string(data)
						}
					}
					return out
				}
				for seed := group; seed < 60; seed += 6 {
					w.OK(os.RemoveAll(base))
					w.OK(os.RemoveAll(w.Root + "/state"))
					rnd := rand.New(rand.NewSource(int64(seed)))
					var steps []string
					for range 60 {
						managed := w.managed()
						step := []string{"install", "next", "uninstall", "rollback", "rollback", "delete", "delete", "put", "put", "edit"}[rnd.Intn(10)]
						f := []string{"hv-return.js", "hv-return.js", "hv-return.js", "main.js"}[rnd.Intn(4)]
						steps = append(steps, step+" "+f)
						switch step {
						case "delete":
							os.Remove(base + "/" + f)
							continue
						case "put":
							w.Put(base+"/"+f, content("recent-agents", f))
							continue
						case "edit":
							w.Put(base+"/"+f, "edited")
							continue
						}
						before := present()
						args := map[string][]string{"rollback": {"rollback", "--apply"}, "uninstall": {"uninstall", "recent-agents", "--apply"}}[step]
						if args == nil {
							args = []string{"install", "recent-agents", "--apply"}
						}
						w.version = now
						if step == "next" {
							w.version = dropped
						}
						r := w.run(args...)
						mu.Lock()
						if r.Code == 0 {
							accepted++
						} else {
							refused++
						}
						mu.Unlock()
						after, kept := present(), w.managed()
						if r.Code != 0 && !maps.Equal(before, after) {
							t.Fatal(seed, steps, r)
						}
						for p, body := range before {
							_, ours := managed[p]
							if now, ok := after[p]; (!ours || body == "edited") && (!ok || now != body) {
								t.Fatal(seed, steps, p, r)
							}
							if _, taken := kept[p]; !ours && taken {
								t.Fatal(seed, steps, p, r)
							}
						}
					}
				}
			})
		}
	})
	if refused < 100 || accepted < 100 {
		t.Fatal(refused, accepted)
	}
}

func TestAppGeneratedFilesThroughTheWholeCycle(t *testing.T) {
	w := newWorld(t)
	w.ok("install", "recent-agents", "--apply")
	extra := map[string]string{"gpui-kit.d.ts": "types", "jsconfig.json": "{}", "mine.txt": "unknown"}
	for name, body := range extra {
		w.Put(w.app+"/mods/recent-agents/"+name, body)
	}
	first := w.files()
	w.state("recent-agents", "installed")
	w.has(w.ok("install", "recent-agents", "--apply"), "没有需要改动")
	w.as(next, func() { w.ok("install", "recent-agents", "--apply") })
	want := maps.Clone(first)
	delete(want, "mods/recent-agents/hv-return.js")
	want["mods/recent-agents/extra.js"], want["mods/recent-agents/main.js"] = "next", "import './extra.js';"
	w.same(w.files(), want)
	w.ok("rollback", "--apply")
	w.same(w.files(), first)
	w.has(w.ok("uninstall", "recent-agents", "--apply"), "mine.txt")
	w.same(w.Files(w.app+"/mods/recent-agents"), extra)
	w.ok("rollback", "--apply")
	w.same(w.files(), first)
	w.ok("uninstall", "recent-agents", "--apply")
	w.ok("install", "recent-agents", "--apply") // 只剩 App 生成的文件和未知文件时可以重新安装
	w.same(w.files(), first)
}

func TestLocalEditsSurvive(t *testing.T) {
	w := newWorld(t)
	w.ok("install", "handoff", "--apply")
	path := w.Put(w.app+"/mods/handoff/main.js", "edited")
	w.state("handoff", "modified")
	w.refuse("handoff/main.js", "install", "handoff", "--apply")
	w.refuse("handoff/main.js", "uninstall", "handoff", "--apply")
	w.refuse("handoff/main.js", "rollback", "--apply")
	w.ok("uninstall", "handoff", "--replace", "--apply")
	w.same(len(w.Files(w.app+"/mods/handoff")), 0)
	w.ok("rollback", "--apply")
	w.same(w.Get(path), "edited")
}

func TestUpgradeAndDowngrade(t *testing.T) {
	w := newWorld(t)
	w.ok("install", "recent-agents", "handoff", "--apply")
	first := w.files()
	w.as(next, func() {
		w.state("recent-agents", "outdated")
		w.state("handoff", "installed")
		w.has(w.ok("install", "recent-agents"), "新增", "更新", "删除")
		// 新版要写入的文件已被用户占用时整体拒绝。
		mine := w.Put(w.app+"/mods/recent-agents/extra.js", "mine")
		w.refuse("extra.js", "install", "recent-agents", "--apply")
		w.OK(os.Remove(mine))
		w.ok("install", "recent-agents", "--apply")
	})
	second := w.files()
	if _, ok := second["mods/recent-agents/hv-return.js"]; ok {
		t.Fatal("没有移除旧文件")
	}
	w.ok("install", "recent-agents", "--apply") // 用旧版安装即回退
	w.same(w.files(), first)
	w.ok("rollback", "--apply")
	w.same(w.files(), second)
	w.ok("rollback", "--apply")
	w.same(w.files(), first)
}

func TestLinksAreNeverFollowed(t *testing.T) {
	w := newWorld(t)
	mine := w.Put(w.Root+"/checkout/keep", "")
	w.OK(os.Symlink(filepath.Dir(mine), w.app+"/mods/handoff"))
	w.state("handoff", "unmanaged")
	w.refuse("软链接", "install", "handoff", "--replace", "--apply")
	w.same(w.Files(filepath.Dir(mine)), map[string]string{"keep": ""})
}

func TestMissingAppHome(t *testing.T) {
	w := newWorld(t)
	w.Env = append(w.Env, "HERDR_APP_HOME="+w.Root+"/none")
	w.refuse("找不到 App 目录", "install", "--all", "--apply")
	if _, err := os.Stat(w.Root + "/none"); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestCheckUsesAnIsolatedCopy(t *testing.T) {
	w := newWorld(t)
	w.refuse("找不到 herdr-app", "check", "--all")
	w.Put(w.Root+"/bin/herdr-app", `#!/bin/sh
set -e
[ "$1" = check ]
case "$2" in "$HERDR_APP_HOME"/mods/*) ;; *) exit 3 ;; esac
[ -z "$SECRET" ]
[ -f "$2/main.js" ]
echo x > "$2/gpui-kit.d.ts"
case "$2" in *handoff) echo broken >&2; exit 1 ;; esac
`)
	w.OK(os.Chmod(w.Root+"/bin/herdr-app", 0o755))
	w.Env = append(w.Env, "PATH="+w.Root+"/bin:/usr/bin:/bin", "SECRET=x")
	before := w.files()
	r := w.run("check", "--all")
	w.same([]int{r.Code, strings.Count(r.Out, "通过"), strings.Count(r.Out, "失败")}, []int{1, 4, 1})
	w.has(r.Out, "broken")
	w.same(w.files(), before)
	w.has(w.ok("check", "recent-agents"), "通过")
}

// App 目录整个换成另一个后，内容相同也不是本工具安装的，不按原来的记录移除。重新安装时需要接管。
func TestReplacedAppHomeIsNotOurs(t *testing.T) {
	w := newWorld(t)
	w.ok("install", "handoff", "--apply")
	w.OK(os.Rename(w.app, w.Root+"/moved"))
	w.OK(os.CopyFS(w.app, os.DirFS(w.Root+"/moved")))
	for _, args := range [][]string{{"uninstall", "handoff"}, {"uninstall", "--all"}, {"uninstall", "handoff", "--replace", "--apply"}, {"rollback", "--apply"}} {
		w.refuse("已不是原来的目录", args...)
	}
	w.state("handoff", "unmanaged")
	w.refuse("不是由本工具安装", "install", "handoff", "--apply")
	w.ok("install", "handoff", "--replace", "--apply")
	w.state("handoff", "installed")
	w.ok("uninstall", "handoff", "--apply")
	w.state("handoff", "available")
}

// 没有可移除的面板时不算一次操作，之后的撤销仍针对真正的上一次。
func TestEmptyUninstallIsNotAnOperation(t *testing.T) {
	w := newWorld(t)
	w.ok("install", "handoff", "--apply")
	w.ok("uninstall", "handoff", "--apply")
	w.has(w.ok("uninstall", "--all", "--apply"), "没有需要改动的内容")
	w.ok("rollback", "--apply")
	w.state("handoff", "installed")
}

// 名称和路径中的控制字符只以转义显示，JSON 保留原值。
func TestControlCharactersAreEscaped(t *testing.T) {
	w := newWorld(t)
	choice := w.Put(w.Root+"/panels.json", `{"schema": 1, "panels": ["\u001b[31mred\nline"]}`)
	r := w.run("install", "--selection", choice)
	if w.has(r.Err, `\x1b[31mred\nline`); strings.Contains(r.Err, "\x1b") {
		t.Fatalf("%q", r.Err)
	}
	// 系统错误中的文件名带有换行时也只占一行。
	if r := w.run("install", "--selection", w.Root+"/no\nsuch", "--apply"); r.Code != 1 || strings.Count(r.Err, "\n") != 1 || !strings.Contains(r.Err, `no\nsuch`) {
		t.Fatalf("%q", r.Err)
	}
	if r := w.run("install", "--no\nsuch"); r.Code != 2 || !strings.Contains(r.Err, `--no\nsuch`) {
		t.Fatalf("%q", r.Err)
	}
	app := w.Root + "/a\x1b[31mpp"
	w.OK(os.Rename(w.app, app))
	w.Env = append(w.Env, "HERDR_APP_HOME="+app)
	for _, args := range [][]string{{"status"}, {"install", "handoff"}, {"install", "handoff", "--apply"}, {"rollback"}} {
		if out := w.ok(args...); strings.Contains(out, "\x1b") || !strings.Contains(out, `a\x1b[31mpp`) && args[0] != "status" {
			t.Fatalf("%q", out)
		}
	}
	var v struct {
		AppHome string `json:"app_home"`
	}
	w.OK(json.Unmarshal([]byte(w.ok("status", "--json")), &v))
	if !strings.HasSuffix(v.AppHome, app) {
		t.Fatalf("%q", v.AppHome)
	}
}
