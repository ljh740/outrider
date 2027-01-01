package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func panelFiles(t *testing.T) map[string][]string {
	t.Helper()
	var list struct {
		Panels map[string]struct{ Files []string }
	}
	data, err := os.ReadFile("../../mods/panels.json")
	must(t, err)
	must(t, json.Unmarshal(data, &list))
	out := map[string][]string{}
	for name, p := range list.Panels {
		out[name] = p.Files
	}
	return out
}

// 从打出的包安装，核对面板内容、许可，以及面板的安装、升级、回退和卸载。
func TestPackedPanelsAndPrefsWork(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.git("tag", "v0.1.0")
	w.mustPack("-platforms", host)

	// 模拟下一版：版本升高，一个面板有更新。
	edit := func(name, old, new string) {
		t.Helper()
		b, err := os.ReadFile(w.repo + "/" + name)
		must(t, err)
		if !bytes.Contains(b, []byte(old)) {
			t.Fatal(name, old)
		}
		must(t, os.WriteFile(w.repo+"/"+name, bytes.Replace(b, []byte(old), []byte(new), 1), 0o644))
	}
	edit("mods/handoff/README.md", "# handoff", "# handoff next")
	w.commit("2026-01-05T00:00:00Z")
	w.git("tag", "v0.2.0")
	w.mustPack("-platforms", host)

	home := w.root + "/user"
	app := home + "/app"
	must(t, os.MkdirAll(app+"/mods/spaces", 0o755))
	must(t, os.WriteFile(app+"/mods/spaces/main.js", []byte("shipped"), 0o644))
	must(t, os.WriteFile(app+"/settings.json", []byte(`{"zoom": 1.5, "core": "/opt/core"}`), 0o644))
	original := snapshot(t, app)
	env := []string{"HOME=" + home, "HERDR_APP_HOME=" + app}
	run := func(ok bool, args ...string) string {
		t.Helper()
		code, out := w.exec(env, home+"/.local/bin/"+args[0], args[1:]...)
		if (code == 0) != ok {
			t.Fatal(args, code, out)
		}
		return out
	}
	web := serve(t, w.out)
	install := func(version string, names ...string) {
		t.Helper()
		if code, out := w.exec(append(env, "OUTRIDER_RELEASES="+web.url), "sh", append([]string{w.repo + "/install.sh", "--version", version}, names...)...); code != 0 {
			t.Fatal(version, names, code, out)
		}
	}
	install("0.1.0", "herdr-mods", "herdr-prefs")
	run(true, "herdr-mods", "install", "--all")
	if !equal(original, snapshot(t, app)) {
		t.Fatal("预览或安装命令改动了 App 目录")
	}
	run(true, "herdr-mods", "install", "--all", "--apply")
	for name, files := range panelFiles(t) {
		for _, f := range files {
			want, err := os.ReadFile("../../mods/" + name + "/" + f)
			must(t, err)
			if got, err := os.ReadFile(app + "/mods/" + name + "/" + f); err != nil || !bytes.Equal(got, want) {
				t.Fatal("包内面板与源码不同", name, f, err)
			}
		}
	}
	first := snapshot(t, app)
	install("0.2.0", "herdr-mods")
	if out := run(true, "herdr-mods", "status"); strings.Count(out, "可更新") != 1 {
		t.Fatal(out)
	}
	run(true, "herdr-mods", "install", "handoff", "--apply")
	if b, _ := os.ReadFile(app + "/mods/handoff/README.md"); !bytes.HasPrefix(b, []byte("# handoff next")) {
		t.Fatal("没有升级")
	}
	run(true, "herdr-mods", "rollback", "--apply")
	if !equal(first, snapshot(t, app)) {
		t.Fatal("回退后与升级前不同")
	}
	must(t, os.WriteFile(app+"/mods/handoff/main.js", []byte("edited"), 0o644))
	run(false, "herdr-mods", "uninstall", "--all", "--apply")
	run(true, "herdr-mods", "uninstall", "--all", "--replace", "--apply")
	if !equal(original, snapshot(t, app)) {
		t.Fatal("卸载后留下或删除了其他文件")
	}
	run(true, "herdr-prefs", "export", "--to", home+"/repo", "--apply")
	if b, _ := os.ReadFile(home + "/repo/settings.json"); string(b) != "{\n  \"zoom\": 1.5\n}\n" {
		t.Fatal(string(b))
	}
	run(true, "herdr-prefs", "import", "--from", w.repo+"/examples/personal-config/common", "--replace", "--apply")
	run(true, "herdr-prefs", "rollback", "--apply")
	if !equal(original, snapshot(t, app)) {
		t.Fatal("撤销导入后与原来不同")
	}
}

// 缺少面板文件时程序无法使用，打包时的自检就应当发现。缺少许可时拒绝打包。
func TestPanelPackagingRejectsWrongSources(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for _, c := range []struct{ file, want string }{
		{"internal/mods/LICENSE-herdr-agent-recency", "LICENSE-herdr-agent-recency"},
		{"mods/personal-agents/LICENSE", "LICENSE"},
	} {
		must(t, os.Remove(w.repo+"/"+c.file))
		w.commit("2026-01-04T00:00:00Z")
		w.git("tag", "v0.1.0")
		if code, out := w.pack(nil, "-out", w.out, "-platforms", host); code == 0 || !strings.Contains(out, c.want) {
			t.Fatal(c, code, out)
		}
		w.git("tag", "-d", "v0.1.0")
		w.git("reset", "-q", "--hard", "HEAD~1")
	}
	if entries, _ := os.ReadDir(w.out); len(entries) != 0 {
		t.Fatal(entries)
	}
}
