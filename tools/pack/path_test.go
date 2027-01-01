package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 输出路径同样按物理目录解析。
func TestOutputPathResolvesPhysically(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	must(t, os.MkdirAll(root+"/slot/inner", 0o755))
	must(t, os.MkdirAll(root+"/alias", 0o755))
	must(t, os.Symlink("../slot/inner", root+"/alias/jump"))
	must(t, os.Mkdir(root+"/target", 0o755))
	must(t, os.Symlink("../target", root+"/slot/output"))
	t.Chdir(root)
	for in, want := range map[string]string{
		"alias/jump/..":                   "/slot",
		"alias/jump/../":                  "/slot",
		"alias/jump/../new":               "/slot/new",
		root + "/alias/jump/../x/":        "/slot/x",
		"alias/jump/../inner/.":           "/slot/inner",
		"alias/jump":                      "/alias/jump", // 末级链接不跟随，由 prepareOutput 拒绝
		"alias/jump/../../alias/jump":     "/alias/jump",
		"new/deep":                        "/new/deep",
		"alias/jump/../output":            "/slot/output",
		"alias/jump/../output/.":          "/slot/output",
		"slot/inner/../output/./.":        "/slot/output",
		"alias/jump/../output//.///./":    "/slot/output",
		"alias/jump/.././.":               "/slot",
		root + "/alias/jump/../output/./": "/slot/output",
	} {
		if got, err := physicalOutput(in); err != nil || got != root+want {
			t.Errorf("%s：%s %v，应为 %s", in, got, err, want)
		}
	}
	// 实际入口必须拒绝末级链接，链接目标不能出现任何文件。
	must(t, exec.Command("git", "init", "-q", root+"/slot/inner").Run())
	for _, out := range []string{"slot/output", "slot/output/.", "slot/output/", "alias/jump/../output", "alias/jump/../output/.", "slot/inner/../output/./."} {
		if _, err := prepareOutput(t.Context(), root+"/slot/inner", out, cleanEnv()); err == nil || !strings.Contains(err.Error(), "不是普通目录") {
			t.Error("没有拒绝末级链接", out, err)
		}
	}
	if entries, err := os.ReadDir(root + "/target"); err != nil || len(entries) != 0 {
		t.Error("链接目标被写入", entries, err)
	}
	if got, err := physicalOutput("missing/../x"); err == nil {
		t.Error("上级不存在时不应猜测位置", got)
	}
}

// 目录链接后接 ..：必须使用物理目录，不能误用链接旁边的同名内容。
func TestVerifyResolvesPhysically(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.git("tag", "v1.0.0")
	w.mustPack("-platforms", host)
	must(t, os.MkdirAll(w.root+"/slot/inner", 0o755))
	must(t, os.CopyFS(w.root+"/alias", os.DirFS(w.out+"/outrider-1.0.0")))
	must(t, os.Symlink("../slot/inner", w.root+"/alias/jump"))
	rel, err := filepath.Rel(w.repo, w.root+"/alias")
	must(t, err)
	for _, jump := range []string{w.root + "/alias/jump/..", rel + "/jump/.."} {
		if code, out := w.pack(nil, "-verify", jump); code == 0 || !strings.Contains(out, "inner 不是普通文件") {
			t.Fatal(jump, code, out)
		}
	}
	if code, out := w.pack(nil, "-execute=false"); code == 0 || !strings.Contains(out, "只能与 -verify") {
		t.Fatal(code, out)
	}
}
