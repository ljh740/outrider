package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 所有 Git 操作只在没有远端的临时仓库中进行。HOME 为虚构目录，PATH 不含用户自己的工具。
type world struct {
	t               *testing.T
	root, repo, out string
	env             []string
}

var host = runtime.GOOS + "/" + runtime.GOARCH

func newWorld(t *testing.T) *world {
	t.Helper()
	if exec.Command("git", "-C", "../..", "rev-parse", "--git-dir").Run() != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("CI 必须在 Git 仓库中运行")
		}
		t.Skip("打包需要 Git 提交，源码包中没有")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, root: root, repo: root + "/repo dir", out: root + "/out"}
	for _, d := range []string{w.repo, root + "/home", root + "/bin", root + "/tmp"} {
		must(t, os.Mkdir(d, 0o755))
	}
	for _, name := range []string{"go", "git"} {
		full, err := exec.LookPath(name)
		must(t, err)
		must(t, os.Symlink(full, root+"/bin/"+name))
	}
	w.env = []string{"HOME=" + root + "/home", "TMPDIR=" + root + "/tmp", "PATH=" + root + "/bin:/usr/bin:/bin"}
	raw, err := exec.Command("go", "env", "-json", "GOPATH", "GOCACHE", "GOMODCACHE", "GOPROXY", "GOSUMDB").Output()
	must(t, err)
	var goenv map[string]string
	must(t, json.Unmarshal(raw, &goenv))
	for k, v := range goenv {
		w.env = append(w.env, k+"="+v)
	}
	files, err := exec.Command("git", "-C", "../..", "ls-files", "-coz", "--exclude-standard").Output()
	must(t, err)
	for _, f := range strings.Split(strings.TrimRight(string(files), "\x00"), "\x00") {
		src, dst := filepath.Join("../..", f), filepath.Join(w.repo, f)
		fi, err := os.Lstat(src)
		must(t, err)
		must(t, os.MkdirAll(filepath.Dir(dst), 0o755))
		if fi.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(src)
			must(t, err)
			must(t, os.Symlink(target, dst))
			continue
		}
		b, err := os.ReadFile(src)
		must(t, err)
		must(t, os.WriteFile(dst, b, fi.Mode().Perm()))
	}
	w.git("init", "-q")
	w.git("config", "maintenance.auto", "false") // 提交后不在后台整理对象，避免改动 .git
	w.commit("2026-01-02T03:04:05Z")
	return w
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (w *world) exec(env []string, name string, args ...string) (int, string) {
	w.t.Helper()
	c := exec.CommandContext(w.t.Context(), name, args...)
	c.Dir, c.Env = w.repo, append(slices.Clone(w.env), env...)
	out, err := c.CombinedOutput()
	if c.ProcessState == nil {
		w.t.Fatal(err)
	}
	return c.ProcessState.ExitCode(), string(out)
}

func (w *world) git(args ...string) string {
	w.t.Helper()
	code, out := w.exec(nil, "git", args...)
	if code != 0 {
		w.t.Fatal(args, out)
	}
	return strings.TrimSpace(out)
}

func (w *world) commit(date string) {
	w.t.Helper()
	w.git("add", "-A")
	code, out := w.exec([]string{"GIT_COMMITTER_DATE=" + date, "GIT_AUTHOR_DATE=" + date},
		"git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "test")
	if code != 0 {
		w.t.Fatal(out)
	}
}

func (w *world) pack(env []string, args ...string) (int, string) {
	w.t.Helper()
	return w.exec(env, w.repo+"/package.sh", args...)
}

func (w *world) mustPack(args ...string) string {
	w.t.Helper()
	code, out := w.pack(nil, append([]string{"-out", w.out}, args...)...)
	if code != 0 {
		w.t.Fatal(args, out)
	}
	return out
}

// snapshot 记录目录下的全部文件，不存在时为空。
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if !d.Type().IsRegular() {
			got[rel] = d.Type().String()
			return nil
		}
		b, err := os.ReadFile(p)
		got[rel] = digest(b)
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return got
}

func equal(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func (w *world) install(component, version, bin string) {
	w.t.Helper()
	top := component + "-" + version + "-" + strings.ReplaceAll(host, "/", "-")
	unpack, err := os.MkdirTemp(w.root, "unpack-")
	must(w.t, err)
	must(w.t, os.MkdirAll(bin, 0o755))
	for _, args := range [][]string{
		{"tar", "-xzf", w.out + "/" + bundle + "-" + version + "/" + top + ".tar.gz", "-C", unpack},
		{"install", "-m", "755", unpack + "/" + top + "/" + component, bin + "/" + component},
	} {
		if code, out := w.exec(nil, args[0], args[1:]...); code != 0 {
			w.t.Fatal(args, out)
		}
	}
}

func (w *world) report(bin string) map[string]any {
	w.t.Helper()
	c := exec.Command(bin, "version")
	c.Env = []string{"HOME=" + w.root + "/home", "PATH="}
	out, err := c.Output()
	var v map[string]any
	if err != nil || json.Unmarshal(out, &v) != nil {
		w.t.Fatal(bin, err, string(out))
	}
	return v
}

func TestIndependentPackagesAreCompleteAndReproducible(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.git("tag", "v1.2.3")
	w.git("tag", "nightly") // 无关的标签
	log := w.mustPack()
	if strings.Count(log, "：已在本机执行") != 7 || strings.Count(log, "：未执行") != 21 {
		t.Fatal("没有区分原生执行与交叉编译", log)
	}
	if entries, _ := os.ReadDir(w.out); len(entries) != 1 || entries[0].Name() != "outrider-1.2.3" {
		t.Fatal(entries)
	}
	dir := w.out + "/outrider-1.2.3"
	raw, err := os.ReadFile(dir + "/outrider-1.2.3.json")
	must(t, err)
	var m Manifest
	must(t, json.Unmarshal(raw, &m))
	if m.Version != "1.2.3" || m.Tag != "v1.2.3" || m.Commit != w.git("rev-parse", "HEAD") || m.CommitTime != "2026-01-02T03:04:05Z" || len(m.Assets) != 28 || m.Data.Schema < 1 || m.Data.Input < 1 {
		t.Fatal(string(raw))
	}
	if code, out := w.exec(nil, "sh", "-c", `cd "$1" && shasum -a 256 -c SHA256SUMS`, "sh", dir); code != 0 || strings.Count(out, ": OK") != 29 {
		t.Fatal(out)
	}
	for i, a := range m.Assets {
		if a.Platform != allPlatforms[i/7] || a.Pack != packs()[i%7] {
			t.Fatal(m.Assets)
		}
		data, err := os.ReadFile(filepath.Join(dir, a.Name))
		must(t, err)
		checkContents(t, w, a, data)
	}

	// 另一份位置不同的浅克隆，加上会影响编译的个人设置、本地隐藏改动和无关标签，结果仍逐字节相同。
	first := snapshot(t, w.out)
	other := *w
	other.repo, other.out = w.root+"/elsewhere", w.root+"/again"
	w.git("clone", "-q", "--depth=1", "file://"+w.repo, other.repo)
	other.git("tag", "-d", "nightly")
	must(t, os.WriteFile(other.repo+"/.git/info/exclude", []byte("hidden.go\n"), 0o600))
	must(t, os.WriteFile(other.repo+"/cmd/handoff/hidden.go", []byte("package main\n\nfunc init() { panic(\"hidden\") }\n"), 0o600))
	must(t, os.WriteFile(other.repo+"/tools/pack/hidden.go", []byte("package main\n\nfunc init() { panic(\"hidden\") }\n"), 0o600))
	other.git("update-index", "--assume-unchanged", "packaging/handoff.md")
	must(t, os.WriteFile(other.repo+"/packaging/handoff.md", []byte("private"), 0o600))
	must(t, os.WriteFile(w.root+"/home/.gitconfig", []byte("[core]\n\tautocrlf = true\n"), 0o600))
	hostile := []string{"GOFLAGS=-tags=other", "GOAMD64=v3", "CGO_ENABLED=1", "GOOS=plan9", "TZ=Asia/Tokyo", "ASK_HUMAN_ROLE=receiver", "GIT_DIR=" + w.root + "/nowhere", "GIT_INDEX_FILE=" + w.root + "/index"}
	if code, out := other.pack(hostile, "-out", other.out); code != 0 {
		t.Fatal(out)
	}
	if again := snapshot(t, other.out); !equal(first, again) {
		t.Fatal("重复构建不一致", first, again)
	}
	// 同一输出目录重复打包：内容一致时成功且不改动。
	if log := w.mustPack(); !strings.Contains(log, "已存在且内容一致") || !equal(first, snapshot(t, w.out)) {
		t.Fatal(log)
	}
}

func checkContents(t *testing.T, w *world, a Asset, data []byte) {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	must(t, err)
	tr := tar.NewReader(zr)
	top := strings.TrimSuffix(a.Name, ".tar.gz") + "/"
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		must(t, err)
		body, err := io.ReadAll(tr)
		must(t, err)
		names = append(names, strings.TrimPrefix(h.Name, top))
		if strings.HasSuffix(h.Name, "/"+licenseName) && !bytes.Contains(body, []byte("Copyright (c) 2026 outrider contributors")) {
			t.Fatal(h.Name, "许可内容不符")
		}
		for _, private := range []string{w.root, os.Getenv("HOME") + "/"} {
			if len(private) > 1 && bytes.Contains(body, []byte(private)) {
				t.Fatal(h.Name, "含有本机路径")
			}
		}
		if strings.HasSuffix(h.Name, noticesName) {
			own, other := "modernc.org/sqlite v", "github.com/creack/pty v"
			switch a.Pack {
			case "hv":
				own, other = other, own
			case "herdr-prefs":
				own, other = "Go go1.", own
			case "herdr-mods":
				own, other = "Ugur Tarlig", own // herdr-agent-recency 的许可
			case bundle:
				for _, part := range []string{other, "Ugur Tarlig", "Apache License"} {
					if !bytes.Contains(body, []byte(part)) {
						t.Fatal(h.Name, "缺少", part)
					}
				}
				other = "没有这一项"
			}
			if bytes.Contains(body, []byte(other)) {
				t.Fatal(h.Name, "列出了没有编入的", other)
			}
			for _, part := range []string{"Outrider 本身采用 MIT 许可", "Go go1.", own, "golang.org/x/sys v", "Redistribution and use"} {
				if !bytes.Contains(body, []byte(part)) {
					t.Fatal(h.Name, "缺少", part)
				}
			}
		}
	}
	if !slices.Equal(names, append([]string{"", "README.md", licenseName, noticesName}, programs(a.Pack)...)) {
		t.Fatal(names)
	}
}

func TestInvalidInputsLeaveNoOutput(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	reject := func(want string, args ...string) {
		t.Helper()
		before := snapshot(t, w.root)
		code, out := w.pack(nil, args...)
		if code == 0 || !strings.Contains(out, want) || strings.Contains(out, "已生成 /") {
			t.Fatalf("%v：%d %s", args, code, out)
		}
		after := snapshot(t, w.root)
		for k := range after {
			if k == "out" || k == "home" || strings.HasPrefix(k, "home/") {
				continue // Go 工具自己会在虚构 HOME 写遥测状态。
			}
			if before[k] != after[k] {
				t.Fatalf("%v 留下或改动了 %s", args, k)
			}
		}
	}
	reject("有且仅有一个", "-out", w.out)
	for _, tag := range []string{"1.0.0", "v1.0", "v01.0.0", "v1.0.0-rc1", "hr-v1.0.0"} {
		w.git("tag", tag)
	}
	reject("有且仅有一个", "-out", w.out)
	w.git("tag", "v1.0.0")
	reject("一次打包全部程序", "-out", w.out, "handoff")
	reject("不是要求的", "-out", w.out, "-tag", "v2.0.0")
	reject("不是 vX.Y.Z", "-out", w.out, "-tag", "v1.0.0-rc1")
	reject("不是 vX.Y.Z", "-out", w.out, "-tag", "hr-v1.0.0")
	reject("不能为空", "-out", w.out, "-platforms", "")
	for _, p := range []string{"windows/amd64", ",", host + "," + host} {
		reject("不受支持", "-out", w.out, "-platforms", p)
	}

	// 输出路径。
	must(t, os.WriteFile(w.root+"/file", nil, 0o600))
	must(t, os.Mkdir(w.root+"/real", 0o755))
	must(t, os.Symlink("real", w.root+"/link"))
	must(t, os.Symlink("repo dir/internal", w.root+"/into"))
	must(t, os.Symlink("nowhere", w.root+"/dangling"))
	reject("不是普通目录", "-out", w.root+"/file")
	reject("不是普通目录", "-out", w.root+"/link")
	reject("不是普通目录", "-out", w.root+"/dangling")
	reject("未被忽略", "-out", w.repo+"/packages")
	reject("未被忽略", "-out", w.root+"/into/packages")
	reject("仓库根目录", "-out", w.repo)
	reject("Git 目录", "-out", w.repo+"/.git/packages")
	reject("Git 目录", "-out", w.repo+"/.git")
	if _, err := os.Stat(w.repo + "/.GIT"); err == nil { // 大小写不敏感的文件系统
		reject("Git 目录", "-out", w.repo+"/.GIT/sample.sqlite")
		reject("Git 目录", "-out", w.root+"/REPO DIR/.Git/dist")
		reject("未被忽略", "-out", w.root+"/REPO DIR/packages")
	}
	w.git("worktree", "add", "-q", "--detach", w.root+"/tree")
	main := w.repo
	w.repo = w.root + "/tree"
	reject("Git 目录", "-out", main+"/.git/worktrees/tree/a.sqlite")
	reject("Git 目录", "-out", main+"/.git/a.sqlite")
	w.repo = main
	w.git("worktree", "remove", w.root+"/tree")

	// 脏工作区与歧义标签。
	must(t, os.WriteFile(w.repo+"/untracked", nil, 0o600))
	reject("均干净", "-out", w.out)
	must(t, os.Remove(w.repo+"/untracked"))
	readme, err := os.ReadFile(w.repo + "/README.md")
	must(t, err)
	must(t, os.WriteFile(w.repo+"/README.md", append(readme, '\n'), 0o644))
	reject("均干净", "-out", w.out)
	w.git("add", "README.md")
	reject("均干净", "-out", w.out)
	w.git("reset", "-q", "--hard")
	w.git("tag", "v1.0.1")
	reject("有且仅有一个", "-out", w.out)
	reject("有且仅有一个", "-out", w.out, "-tag", "v1.0.1")
	// build.sh 使用同一份校验。
	if code, out := w.exec(nil, w.repo+"/build.sh", "release", "handoff"); code == 0 || !strings.Contains(out, "有且仅有一个") {
		t.Fatal(code, out)
	}
}

func TestExistingDifferentVersionIsNeverOverwritten(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.git("tag", "v1.0.0")
	must(t, os.MkdirAll(w.out+"/outrider-1.0.0", 0o755))
	must(t, os.WriteFile(w.out+"/outrider-1.0.0/old", []byte("old"), 0o600))
	before := snapshot(t, w.out)
	code, out := w.pack(nil, "-out", w.out, "-platforms", host)
	if code == 0 || !strings.Contains(out, "未覆盖") || !equal(before, snapshot(t, w.out)) {
		t.Fatal(code, out)
	}
}

// 提交中的软链接不能把仓库外的内容带进包或编译结果。
func TestCommittedSymlinksNeverPullOutsideContent(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	must(t, os.MkdirAll(w.root+"/outside", 0o755))
	must(t, os.WriteFile(w.root+"/outside/handoff.md", []byte("OUTSIDE"), 0o600))
	must(t, os.WriteFile(w.root+"/outside/extra.go", []byte("package main\n\nfunc init() { println(\"OUTSIDE\") }\n"), 0o600))
	n := 0
	try := func(want string, change func()) {
		t.Helper()
		change()
		w.commit("2026-01-04T00:00:00Z")
		n++
		w.git("tag", fmt.Sprintf("v1.0.%d", n))
		code, out := w.pack(nil, "-out", w.out, "-platforms", host)
		if code == 0 || !strings.Contains(out, want) || len(snapshot(t, w.out)) > 1 {
			t.Fatal(n, code, out)
		}
		w.git("reset", "-q", "--hard", "HEAD~1")
	}
	doc := w.repo + "/packaging/handoff.md"
	for _, target := range []string{w.root + "/outside/handoff.md", "../../outside/handoff.md", "ask-human.md"} {
		try("不是普通文件", func() { must(t, os.Remove(doc)); must(t, os.Symlink(target, doc)) })
	}
	try("不是普通文件", func() {
		must(t, os.RemoveAll(w.repo+"/packaging"))
		must(t, os.Symlink("../outside", w.repo+"/packaging"))
	})
	try("extra.go", func() { must(t, os.Symlink("../../../outside/extra.go", w.repo+"/cmd/handoff/extra.go")) })
}

// 引导打包所用的脚本和源码必须来自提交中的普通文件，隐藏的工作区改动不起作用。
func TestBootstrapUsesOnlyCommittedFiles(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	rev := w.git("rev-parse", "HEAD")
	w.git("tag", "v1.2.3")
	for name, body := range map[string]string{
		"release-tag.sh":             "#!/bin/sh\necho '" + rev + " v9.8.7 9.8.7'\n",
		"tools/pack/main.go":         "package main\n\nfunc main() { panic(\"hidden\") }\n",
		"internal/buildinfo/info.go": "package hidden\n",
		"go.mod":                     "hidden\n",
	} {
		w.git("update-index", "--assume-unchanged", name)
		must(t, os.WriteFile(w.repo+"/"+name, []byte(body), 0o755))
	}
	must(t, os.WriteFile(w.repo+"/.git/info/attributes", []byte("tools/** export-ignore\n"), 0o600))
	if s := w.git("status", "--porcelain"); s != "" {
		t.Fatal(s)
	}
	code, out := w.pack(nil, "-out", w.out, "-tag", "v9.8.7", "-platforms", host)
	if code == 0 || !strings.Contains(out, "不是要求的 v9.8.7") {
		t.Fatal(code, out)
	}
	w.mustPack("-platforms", host)
	if entries, _ := os.ReadDir(w.out); len(entries) != 1 || entries[0].Name() != "outrider-1.2.3" {
		t.Fatal(entries)
	}
}

// 用户参数不能替换 package.sh 已固定的仓库、提交和标签校验脚本。
func TestSourceArgumentsCannotBeOverridden(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	rev := w.git("rev-parse", "HEAD")
	w.git("tag", "v1.2.3")
	w.git("tag", "v1.2.4")
	fake := w.root + "/fake.sh"
	must(t, os.WriteFile(fake, []byte("#!/bin/sh\necho '"+rev+" v1.2.3 1.2.3'\n"), 0o755))
	try := func(want string, args ...string) {
		t.Helper()
		code, out := w.pack(nil, append([]string{"-out", w.out, "-platforms", host}, args...)...)
		if code == 0 || !strings.Contains(out, want) || len(snapshot(t, w.out)) != 0 {
			t.Fatal(args, code, out)
		}
	}
	for name, value := range map[string]string{"tag-script": fake, "repo": w.root, "commit": rev} {
		for _, dash := range []string{"-", "--"} {
			try("flag provided but not defined", dash+name, value)
			try("flag provided but not defined", dash+name+"="+value)
		}
	}
	// 照抄内部位置参数，只会被当成多余的参数。
	try("一次打包全部程序", "x", "-tag-script", fake)
	try("一次打包全部程序", w.repo, rev, fake)
	try("一次打包全部程序", "--", w.repo, rev, fake)
	// 公开参数重复时以最后一个为准，仍须通过全部校验。
	try("有且仅有一个", "-tag", "v1.2.4", "-tag", "v1.2.3")
	must(t, os.WriteFile(w.repo+"/untracked", nil, 0o600))
	try("均干净")
	if err := run(t.Context(), []string{"-tag", "v1.2.3"}, io.Discard); err == nil || !strings.Contains(err.Error(), "package.sh") {
		t.Fatal(err)
	}
}

func TestBootstrapRejectsCommittedSymlinks(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	// 链接目标内容与原文件相同，只有文件类型不对。
	must(t, os.CopyFS(w.root+"/outside", os.DirFS(w.repo)))
	for i, name := range []string{"tools/pack/fixture.go", "tools/pack/main.go", "release-tag.sh", "go.mod", "go.sum", "internal/buildinfo", "tools/pack", "tools"} {
		must(t, os.RemoveAll(w.repo+"/"+name))
		must(t, os.Symlink(w.root+"/outside/"+name, w.repo+"/"+name))
		w.commit("2026-01-05T00:00:00Z")
		w.git("tag", fmt.Sprintf("v2.0.%d", i))
		code, out := w.pack(nil, "-out", w.out, "-platforms", host)
		if code == 0 || !strings.Contains(out, "普通文件") || len(snapshot(t, w.out)) != 0 {
			t.Fatal(name, code, out)
		}
		w.git("reset", "-q", "--hard", "HEAD~1")
	}
}

// 本机模块目录被改动时，包内容不受影响。下载的压缩包与 go.sum 不符时拒绝打包。
func TestModuleCacheChangesNeverReachPackages(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.git("tag", "v1.0.0")
	w.mustPack("-platforms", host)
	clean := snapshot(t, w.out)

	var realCache, proxy string
	for _, kv := range w.env {
		if v, ok := strings.CutPrefix(kv, "GOMODCACHE="); ok {
			realCache = v
		} else if v, ok := strings.CutPrefix(kv, "GOPROXY="); ok {
			proxy = v
		}
	}
	cache := w.root + "/modcache"
	env := []string{"GOMODCACHE=" + cache, "GOFLAGS=-modcacherw", "GOPROXY=file://" + realCache + "/cache/download," + proxy}
	if code, out := w.exec(env, "go", "mod", "download"); code != 0 {
		t.Fatal(out)
	}
	uuid := cache + "/github.com/google/uuid@v1.6.0"
	must(t, os.WriteFile(uuid+"/LICENSE.local", []byte("SIDECAR"), 0o644))
	must(t, os.Remove(uuid+"/LICENSE"))
	must(t, os.WriteFile(uuid+"/LICENSE", []byte("CHANGED"), 0o644))
	must(t, os.WriteFile(uuid+"/extra.go", []byte("package uuid\n\nfunc init() { panic(\"SIDECAR\") }\n"), 0o644))
	env = []string{"GOMODCACHE=" + cache, "GOPROXY=off"}
	again := w.root + "/again"
	if code, out := w.pack(env, "-out", again, "-platforms", host); code != 0 {
		t.Fatal(out)
	}
	if !equal(clean, snapshot(t, again)) {
		t.Fatal("被改动的模块目录影响了产物")
	}

	zip := cache + "/cache/download/github.com/google/uuid/@v/v1.6.0.zip"
	b, err := os.ReadFile(zip)
	must(t, err)
	b[len(b)/2] ^= 1
	must(t, os.Remove(zip))
	must(t, os.WriteFile(zip, b, 0o644))
	bad := w.root + "/bad"
	if code, out := w.pack(env, "-out", bad, "-platforms", host); code == 0 || len(snapshot(t, bad)) > 1 {
		t.Fatal(code, out)
	}
}

// 用替身 go 制造构建阶段的失败、错包和中断。
func TestBuildFailuresPublishNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.git("tag", "v1.0.0")
	real, err := os.Readlink(w.root + "/bin/go")
	must(t, err)
	must(t, os.Remove(w.root+"/bin/go"))
	// 只干预目标平台构建。FAKE_ON 为平台，FAKE_DO 为动作。
	shim := fmt.Sprintf(`#!/bin/sh
real='%s'
if [ "$1" = build ] && [ "${GOOS-}/${GOARCH-}" = "${FAKE_ON-}" ]; then
    case "$FAKE_DO" in
        fail) exit 1 ;;
        wait) : >'%s/started'; exec sleep 30 ;;
        wrong) for a; do shift; [ "$a" != ./cmd/handoff ] || a=./cmd/ask-human; set -- "$@" "$a"; done ;;
    esac
fi
exec "$real" "$@"
`, real, w.root)
	must(t, os.WriteFile(w.root+"/bin/go", []byte(shim), 0o755))
	cross := allPlatforms[(slices.Index(allPlatforms, host)+1)%len(allPlatforms)]
	clean := func(label string) {
		t.Helper()
		if left := snapshot(t, w.out); len(left) > 1 {
			t.Fatal(label, "输出目录残留", left)
		}
		if left := snapshot(t, w.root+"/tmp"); len(left) != 1 {
			t.Fatal(label, "临时目录残留", left)
		}
	}
	for _, tc := range [][3]string{{cross, "fail", "exit status 1"}, {host, "fail", "exit status 1"}, {cross, "wrong", "不是独立的 handoff"}, {host, "wrong", "不是独立的 handoff"}} {
		code, out := w.pack([]string{"FAKE_ON=" + tc[0], "FAKE_DO=" + tc[1]}, "-out", w.out, "-platforms", cross+","+host)
		if code == 0 || !strings.Contains(out, tc[2]) || strings.Contains(out, "已生成 /") {
			t.Fatal(tc, code, out)
		}
		clean(tc[1])
	}

	c := exec.Command(w.repo+"/package.sh", "-out", w.out, "-platforms", cross)
	c.Env = append(slices.Clone(w.env), "FAKE_ON="+cross, "FAKE_DO=wait")
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	must(t, c.Start())
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(w.root + "/started"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			c.Process.Kill()
			t.Fatal("没有进入目标构建")
		}
	}
	must(t, c.Process.Signal(syscall.SIGTERM))
	c.Wait()
	if c.ProcessState.ExitCode() != 143 {
		t.Fatal(c.ProcessState, out.String())
	}
	clean("中断")
}

// 程序一旦执行就会留下标记，用来证明默认校验只读取、不执行。
func TestVerifyExecutesOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	marker := w.root + "/executed"
	must(t, os.WriteFile(w.repo+"/cmd/handoff/marker.go", fmt.Appendf(nil, "package main\n\nimport \"os\"\n\nfunc init() { os.WriteFile(%q, nil, 0o600) }\n", marker), 0o644))
	w.commit("2026-01-06T00:00:00Z")
	w.git("tag", "v1.0.0")
	ran := func() bool {
		_, err := os.Stat(marker)
		os.Remove(marker)
		return err == nil
	}
	cross := allPlatforms[(slices.Index(allPlatforms, host)+1)%len(allPlatforms)]
	w.mustPack("-platforms", host+","+cross)
	if !ran() {
		t.Fatal("打包没有执行刚构建的本机程序")
	}
	dir := w.out + "/outrider-1.0.0"
	code, out := w.pack(nil, "-verify", dir)
	if code != 0 || ran() || strings.Contains(out, "已在本机执行") || strings.Count(out, "：未执行") != 14 || !strings.Contains(out, "未确认：发布者身份") {
		t.Fatal("默认校验", code, out)
	}
	for _, extra := range [][]string{{"-platforms", cross}, {"-platforms", strings.Join(allPlatforms, ",")}, {"-tag", "v1.0.0"}, {"-out", w.out}} {
		for _, mode := range [][]string{{"-verify", dir}, {"-execute", "-verify", dir}} {
			if code, out := w.pack(nil, append(slices.Clone(extra), mode...)...); code == 0 || ran() || !strings.Contains(out, "不能与打包参数") {
				t.Fatal(extra, mode, code, out)
			}
		}
	}
	// 空值不能退回打包模式、跳过标签核对或改用默认输出目录。标签本身合法。
	for _, args := range [][]string{
		{"-verify", ""}, {"-verify="}, {"--verify=", "-tag", "v1.0.0"}, {"-verify", dir, "-verify", ""},
		{"-verify", "", "-platforms", host}, {"-execute", "-verify", ""}, {"-verify", ""},
		{"-tag", ""}, {"-tag", "v1.0.0", "-tag="}, {"-out", ""}, {"-out=", "-tag", "v1.0.0"}, {"-platforms="},
		{"-verify", dir, "-tag", ""},
	} {
		code, out := w.pack(nil, args...)
		if _, err := os.Stat(w.repo + "/dist"); code == 0 || ran() || !strings.Contains(out, "不能为空") || !os.IsNotExist(err) {
			t.Fatal(args, code, out)
		}
	}
	if code, out := w.pack(nil, "-execute=false", "-out", w.root+"/none"); code == 0 || ran() || !strings.Contains(out, "只能与 -verify") {
		t.Fatal(code, out)
	}
	if code, out := w.pack(nil, "-verify", dir, "handoff"); code == 0 || ran() {
		t.Fatal(code, out)
	}
	code, out = w.pack(nil, "-execute", "-verify", dir)
	if code != 0 || !ran() || strings.Count(out, "：已在本机执行") != 7 || strings.Count(out, "：未执行") != 7 {
		t.Fatal("显式执行", code, out)
	}

	// 静态检查看不出元数据中的数据版本是假的，但必须说明无法确认。执行时才能发现。
	manifest := dir + "/outrider-1.0.0.json"
	raw, err := os.ReadFile(manifest)
	must(t, err)
	var m Manifest
	must(t, json.Unmarshal(raw, &m))
	m.Data.Schema++
	fake, err := m.encode()
	must(t, err)
	must(t, os.WriteFile(manifest, fake, 0o644))
	// 摘要未同步：静态检查失败，即使要求执行也不能运行。
	if code, out := w.pack(nil, "-execute", "-verify", dir); code == 0 || ran() {
		t.Fatal(code, out)
	}
	must(t, os.WriteFile(dir+"/SHA256SUMS", sums(m, digest(fake)), 0o644))
	if code, out := w.pack(nil, "-verify", dir); code != 0 || ran() || !strings.Contains(out, "无法确认") {
		t.Fatal(code, out)
	}
	if code, out := w.pack(nil, "-execute", "-verify", dir); code == 0 || !strings.Contains(out, "不一致") {
		t.Fatal(code, out)
	}
	ran()

	// 没有本机平台的包时，要求执行必须报错，不能当作已验证。
	other := w.root + "/cross"
	if code, out := w.pack(nil, "-out", other, "-platforms", cross); code != 0 || strings.Contains(out, "：已在本机执行") {
		t.Fatal(code, out)
	}
	ran()
	if code, out := w.pack(nil, "-execute", "-verify", other+"/outrider-1.0.0"); code == 0 || ran() || !strings.Contains(out, "没有本机平台") {
		t.Fatal(code, out)
	}
	if code, out := w.pack(nil, "-out", other, "-execute"); code == 0 || !strings.Contains(out, "只能与 -verify") {
		t.Fatal(code, out)
	}
}

func TestVerifyRejectsTampering(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.git("tag", "v1.0.0")
	w.mustPack("-platforms", host)
	dir := w.out + "/outrider-1.0.0"
	base := dir + "/outrider-1.0.0"
	archive := dir + "/ask-human-1.0.0-" + strings.ReplaceAll(host, "/", "-") + ".tar.gz"
	check := func() error { _, err := verify(t.Context(), dir, false, io.Discard); return err }
	must(t, check())
	replace := func(old, new string) func([]byte) []byte {
		return func(b []byte) []byte { return bytes.Replace(b, []byte(old), []byte(new), 1) }
	}
	for name, tc := range map[string]struct {
		file string
		edit func([]byte) []byte
	}{
		"包损坏":   {archive, func(b []byte) []byte { b[len(b)/2] ^= 1; return b }},
		"包截断":   {archive, func(b []byte) []byte { return b[:len(b)-10] }},
		"版本不符":  {base + ".json", replace(`"version": "1.0.0"`, `"version": "1.0.1"`)},
		"提交不符":  {base + ".json", replace(`"commit": "`, `"commit": "0`)},
		"未知字段":  {base + ".json", replace(`"schema": 1`, `"schema": 1, "x": 1`)},
		"摘要表不符": {dir + "/SHA256SUMS", func(b []byte) []byte { return append(b, '\n') }},
	} {
		orig, err := os.ReadFile(tc.file)
		must(t, err)
		must(t, os.WriteFile(tc.file, tc.edit(bytes.Clone(orig)), 0o644))
		if check() == nil {
			t.Error(name, "没有被发现")
		}
		must(t, os.WriteFile(tc.file, orig, 0o644))
	}
	// 以下改动同步更新全部摘要，必须由结构校验发现。
	origArchive, err := os.ReadFile(archive)
	must(t, err)
	origManifest, err := os.ReadFile(base + ".json")
	must(t, err)
	origSums, err := os.ReadFile(dir + "/SHA256SUMS")
	must(t, err)
	zr, err := gzip.NewReader(bytes.NewReader(origArchive))
	must(t, err)
	raw, err := io.ReadAll(zr)
	must(t, err)
	zip := func(body []byte, edit func(*gzip.Writer)) []byte {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		if edit != nil {
			edit(zw)
		}
		zw.Write(body)
		zw.Close()
		return b.Bytes()
	}
	padded := bytes.Clone(raw)
	readmeSize := bytes.IndexByte(padded[1024:], 0) // README 内容后的填充区
	padded[1024+readmeSize] = 'x'
	resum := func(archiveData []byte, tail string) {
		var m Manifest
		must(t, json.Unmarshal(origManifest, &m))
		m.Assets[0].Size, m.Assets[0].SHA256 = int64(len(archiveData)), digest(archiveData)
		b, err := m.encode()
		must(t, err)
		b = append(b, tail...)
		must(t, os.WriteFile(archive, archiveData, 0o644))
		must(t, os.WriteFile(base+".json", b, 0o644))
		must(t, os.WriteFile(dir+"/SHA256SUMS", sums(m, digest(b)), 0o644))
	}
	resum(zip(raw, nil), "")
	must(t, check()) // 对照：仅重新压缩仍然有效
	for name, data := range map[string][]byte{
		"第二个 gzip 成员": append(bytes.Clone(origArchive), zip([]byte("hidden"), nil)...),
		"空 gzip 成员":   append(bytes.Clone(origArchive), zip(nil, nil)...),
		"压缩包尾部字节":     append(bytes.Clone(origArchive), 0),
		"归档尾部数据":      zip(append(bytes.Clone(raw), "hidden"...), nil),
		"归档尾部零块":      zip(append(bytes.Clone(raw), make([]byte, 512)...), nil),
		"填充区数据":       zip(padded, nil),
		"gzip 头注释":    zip(raw, func(z *gzip.Writer) { z.Comment = "hidden" }),
	} {
		resum(data, "")
		if err := check(); err == nil || strings.Contains(err.Error(), "摘要") {
			t.Error(name, "没有被结构校验发现", err)
		}
	}
	for _, tail := range []string{"{}", "\n", "x"} {
		resum(origArchive, tail)
		if err := check(); err == nil || !strings.Contains(err.Error(), "多余内容") {
			t.Error("元数据尾部内容没有被发现", tail, err)
		}
	}
	must(t, os.WriteFile(archive, origArchive, 0o644))
	must(t, os.WriteFile(base+".json", origManifest, 0o644))
	must(t, os.WriteFile(dir+"/SHA256SUMS", origSums, 0o644))
	must(t, os.WriteFile(dir+"/extra", nil, 0o600))
	if check() == nil {
		t.Error("多余文件没有被发现")
	}
	must(t, os.Remove(dir+"/extra"))
	must(t, check())
}

// 工作流的语法由 actionlint 检查，这里固定不能退化的安全约束。
func TestWorkflowsStayLeastPrivilegedAndPinned(t *testing.T) {
	uses := regexp.MustCompile(`(?m)uses: (\S+)`)
	pinned := regexp.MustCompile(`(?m)^ +(go-version): (\S+)`)
	versions := map[string]string{}
	for _, name := range []string{"ci.yml", "package.yml"} {
		b, err := os.ReadFile("../../.github/workflows/" + name)
		must(t, err)
		text := string(b)
		if name == "package.yml" {
			// 只有最后的 release 任务可写。它在验证之后运行，只用本次的构件，不构建。
			rest, release, ok := strings.Cut(text, "\n  release:\n")
			if !ok || regexp.MustCompile(`(?m)^  \S`).MatchString(release) {
				t.Fatal("release 必须是最后一个任务")
			}
			if strings.Count(release, "    permissions:\n      contents: write\n") != 1 || strings.Count(release, "write") != 1 || !strings.Contains(release, "    needs: verify\n") ||
				!strings.Contains(release, `run: ./release.sh publish "$TAG" "$COMMIT" "$RUNNER_TEMP/packages"`) || strings.Count(release, "run:") != 1 ||
				strings.Count(text, "github.token") != 1 || !strings.Contains(release, "github.token") || strings.Contains(release, "setup-") {
				t.Error("release 任务的权限、次序或内容不符", release)
			}
			if !strings.Contains(rest, `run: ./release.sh check "$TAG"`) {
				t.Error("打包前没有核对更新记录")
			}
			text = rest
		}
		for _, bad := range []string{": write", "write-all", "pull_request_target", "secrets", "gh release", "git push", "docker"} {
			if strings.Contains(text, bad) {
				t.Error(name, "不应包含", bad)
			}
		}
		if !strings.Contains(text, "permissions:\n  contents: read\n") || strings.Count(text, "permissions:") != 1 {
			t.Error(name, "必须只有顶层只读权限")
		}
		if strings.Count(text, "actions/checkout@") != strings.Count(text, "persist-credentials: false") {
			t.Error(name, "checkout 不应保留凭据")
		}
		text = string(b)
		for _, m := range uses.FindAllStringSubmatch(text, -1) {
			if !strings.HasPrefix(m[1], "./") && !regexp.MustCompile(`^actions/[a-z-]+@[0-9a-f]{40}$`).MatchString(m[1]) {
				t.Error(name, "没有固定到提交", m[1])
			}
		}
		for _, m := range pinned.FindAllStringSubmatch(text, -1) {
			key, value := m[1], m[2]
			if old, ok := versions[key]; ok && old != value {
				t.Error("两个工作流的版本不同", key, old, value)
			}
			versions[key] = value
		}
		if name == "package.yml" && !strings.Contains(text, "    tags: ['v*']\n") {
			t.Error("版本标签没有触发打包")
		}
		if name == "ci.yml" {
			// 分支保护只引用 ci-ok，它必须等待全部任务，并且总是运行。
			_, last, ok := strings.Cut(text, "\n  ci-ok:\n")
			needs := regexp.MustCompile(`(?m)^    needs: \[(.*)\]$`).FindStringSubmatch(last)
			var jobs []string
			_, all, _ := strings.Cut(text, "\njobs:\n")
			for _, m := range regexp.MustCompile(`(?m)^  ([a-z-]+):$`).FindAllStringSubmatch(all, -1) {
				jobs = append(jobs, m[1])
			}
			if !ok || needs == nil || needs[1]+", ci-ok" != strings.Join(jobs, ", ") || !strings.Contains(last, "    if: always()\n") {
				t.Error("ci-ok 没有汇总全部任务", needs, jobs)
			}
		}
	}
	if len(versions) != 1 {
		t.Error("没有固定 Go 的版本", versions)
	}
}
