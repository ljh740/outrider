// Package outrider_test 验证构建脚本、安装方式和各组件的依赖边界。
// 只在临时副本与虚构 HOME 中运行，不改动仓库产物，不访问 Docker 或网络。
package outrider_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/ljh740/outrider/"

func write(t *testing.T, name, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

// tree 记录目录下全部文件、链接和目录，失败的构建不得留下任何差异。
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		switch {
		case d.IsDir():
			out[rel] = "dir"
		case d.Type()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			out[rel] = "link " + target
			return err
		default:
			b, err := os.ReadFile(p)
			fi, _ := d.Info()
			out[rel] = fi.Mode().String() + " " + string(b)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameTree(t *testing.T, before, after map[string]string) {
	t.Helper()
	for k := range before {
		if before[k] != after[k] {
			t.Errorf("%s 改变：%q → %q", k, before[k], after[k])
		}
	}
	for k := range after {
		if _, ok := before[k]; !ok {
			t.Errorf("残留 %s", k)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

// fakeRepo 用替身 go 生成小脚本产物，专测 build.sh 的替换与恢复。
// FAKE_FAIL_MV=n 使第 n 次 mv 失败。FAKE_KILL_MV=n 在第 n 次 mv 完成后终止构建脚本。
func fakeRepo(t *testing.T) (string, func(env []string, args ...string) (int, string)) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, bin := filepath.Join(root, "repo dir"), filepath.Join(root, "bin")
	for _, name := range []string{"build.sh", "telegram/build.sh"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(repo, name), string(b), 0755)
	}
	write(t, filepath.Join(bin, "go"), `#!/bin/sh
case "$1" in
    env) echo fake; exit 0 ;;
    build) ;;
    *) exit 9 ;;
esac
while [ "$#" -gt 1 ]; do
    if [ "$1" = -o ]; then out=$2; fi
    shift
done
name=${1##*/}
[ "$name" != "${FAKE_FAIL_BUILD-}" ] || exit 1
printf '#!/bin/sh\n# new\necho "{\\"component\\": \\"%s\\"}"\nexit %s\n' "${FAKE_COMPONENT:-$name}" "${FAKE_EXIT:-0}" >"$out"
chmod 755 "$out"
`, 0755)
	write(t, filepath.Join(bin, "mv"), `#!/bin/sh
n=$(($(cat "$FAKE_COUNT" 2>/dev/null || echo 0) + 1))
echo "$n" >"$FAKE_COUNT"
[ "$n" != "${FAKE_FAIL_MV-}" ] || exit 1
[ "$n" -lt "${FAKE_FAIL_FROM-999}" ] || exit 1
/bin/mv "$@" || exit
[ "$n" != "${FAKE_KILL_MV-}" ] || kill -TERM "$PPID"
`, 0755)
	write(t, filepath.Join(bin, "docker"), "#!/bin/sh\n[ \"$1\" = info ] && { echo arm64; exit 0; }\n[ -f build/ask-human ] && [ -f build/ca-certificates.crt ] && echo \"docker $*\"\n", 0755)
	return repo, func(env []string, args ...string) (int, string) {
		t.Helper()
		count := filepath.Join(root, "count")
		os.Remove(count)
		c := exec.Command(filepath.Join(repo, args[0]), args[1:]...)
		c.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + root, "FAKE_COUNT=" + count}, env...)
		out, _ := c.CombinedOutput()
		if c.ProcessState == nil {
			t.Fatal("未能启动构建脚本")
		}
		return c.ProcessState.ExitCode(), string(out)
	}
}

func TestBuildRefusesUnsafeOutputsWithoutChanges(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(t *testing.T, repo string)
		args  []string
	}{
		"handoff 是目录":      {func(t *testing.T, r string) { write(t, r+"/dist/handoff/keep", "x", 0600) }, []string{"local", "handoff"}},
		"handoff 是目录，全部构建": {func(t *testing.T, r string) { write(t, r+"/dist/handoff/keep", "x", 0600) }, []string{"local"}},
		"handoff 链接到目录": {func(t *testing.T, r string) {
			write(t, r+"/elsewhere/keep", "x", 0600)
			symlink(t, "../elsewhere", r+"/dist/handoff")
		}, []string{"local", "handoff"}},
		"ask-human 是目录": {func(t *testing.T, r string) { write(t, r+"/dist/ask-human/keep", "x", 0600) }, []string{"local"}},
		"dist 是目录链接": {func(t *testing.T, r string) {
			write(t, r+"/elsewhere/handoff", "live", 0700)
			symlink(t, "elsewhere", r+"/dist")
		}, []string{"local"}},
	} {
		t.Run(name, func(t *testing.T) {
			repo, run := fakeRepo(t)
			tc.setup(t, repo)
			before := tree(t, repo)
			if code, out := run(nil, append([]string{"build.sh"}, tc.args...)...); code == 0 || strings.Contains(out, "已构建") {
				t.Fatal(code, out)
			}
			sameTree(t, before, tree(t, repo))
		})
	}
}

func TestBuildFailureRestoresEverything(t *testing.T) {
	// 全部构建共四次替换：handoff、ask-human、hv、hr。
	for _, env := range []string{"FAKE_FAIL_BUILD=ask-human", "FAKE_COMPONENT=other", "FAKE_EXIT=7",
		"FAKE_FAIL_MV=1", "FAKE_FAIL_MV=2", "FAKE_FAIL_MV=3", "FAKE_FAIL_MV=4", "FAKE_KILL_MV=1", "FAKE_KILL_MV=2", "FAKE_KILL_MV=3", "FAKE_KILL_MV=4"} {
		for _, layout := range []string{"separate", "empty"} {
			t.Run(env+"/"+layout, func(t *testing.T) {
				repo, run := fakeRepo(t)
				if layout != "empty" {
					write(t, repo+"/dist/ask-human", "old ask", 0755)
					write(t, repo+"/dist/handoff", "old handoff", 0755)
					write(t, repo+"/dist/hv", "old hv", 0755)
					write(t, repo+"/dist/hr", "old hr", 0755)
				} else if err := os.Mkdir(repo+"/dist", 0700); err != nil {
					t.Fatal(err)
				}
				before := tree(t, repo)
				if code, out := run([]string{env}, "build.sh", "local"); code == 0 || strings.Contains(out, "已构建") {
					t.Fatal(code, out)
				}
				sameTree(t, before, tree(t, repo))
			})
		}
	}
}

// 恢复本身也失败时必须报错，并留下可手动取回的备份。
func TestBuildKeepsBackupWhenRestoreFails(t *testing.T) {
	repo, run := fakeRepo(t)
	write(t, repo+"/dist/handoff", "old handoff", 0755)
	write(t, repo+"/dist/ask-human", "old ask", 0755)
	code, out := run([]string{"FAKE_FAIL_FROM=2"}, "build.sh", "local")
	kept, _ := filepath.Glob(repo + "/dist/.build.*/old/handoff")
	if code == 0 || len(kept) != 1 || !strings.Contains(out, filepath.Dir(kept[0])) {
		t.Fatal(code, out, kept)
	}
	if b, _ := os.ReadFile(kept[0]); string(b) != "old handoff" {
		t.Fatal(string(b))
	}
}

func TestSingleComponentBuildLeavesTheOtherAlone(t *testing.T) {
	repo, run := fakeRepo(t)
	write(t, repo+"/dist/ask-human", "old ask", 0755)
	if code, out := run(nil, "build.sh", "local", "handoff"); code != 0 {
		t.Fatal(code, out)
	}
	got := tree(t, repo)
	if got["dist/ask-human"] != "-rwxr-xr-x old ask" || !strings.Contains(got["dist/handoff"], "# new") {
		t.Fatal(got)
	}
	write(t, repo+"/dist/handoff", "mine", 0755)
	if code, out := run(nil, "telegram/build.sh", "local"); code != 0 {
		t.Fatal(code, out)
	}
	got = tree(t, repo)
	if got["dist/handoff"] != "-rwxr-xr-x mine" || !strings.Contains(got["dist/ask-human"], "# new") {
		t.Fatal(got)
	}
	if len(got) != 7 { // 根、dist 及两份产物、telegram 及脚本、build.sh
		t.Fatal("有临时文件残留", got)
	}
}

// 从目录链接进入时，只能写入脚本真正所在的仓库。
func TestBuildUsesPhysicalRepository(t *testing.T) {
	repo, _ := fakeRepo(t)
	root := filepath.Dir(repo)
	other := filepath.Join(root, "other")
	symlink(t, "../repo dir/telegram", other+"/telegram")
	before := tree(t, other)
	for _, tc := range []struct{ cwd, cmd string }{
		{other + "/telegram", "./build.sh local"},
		{other, "./telegram/../build.sh local handoff"},
	} {
		os.RemoveAll(repo + "/dist")
		c := exec.Command("sh", "-c", `cd "$1" && exec `+tc.cmd, "sh", tc.cwd)
		c.Env = []string{"PATH=" + root + "/bin:/usr/bin:/bin", "FAKE_COUNT=" + t.TempDir() + "/count"}
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(tc, err, string(out))
		}
		if entries, _ := os.ReadDir(repo + "/dist"); len(entries) != 1 {
			t.Fatal(tc, entries)
		}
		sameTree(t, before, tree(t, other))
	}
}

func TestDockerBuildStagesInputs(t *testing.T) {
	repo, run := fakeRepo(t)
	write(t, repo+"/telegram/build/ask-human/keep", "x", 0600)
	before := tree(t, repo)
	if code, out := run(nil, "build.sh", "docker"); code == 0 {
		t.Fatal(out)
	}
	sameTree(t, before, tree(t, repo))
	if err := os.RemoveAll(repo + "/telegram/build"); err != nil {
		t.Fatal(err)
	}
	write(t, repo+"/telegram/build/ask-human", "old", 0755)
	before = tree(t, repo)
	if code, out := run([]string{"FAKE_FAIL_BUILD=ask-human"}, "build.sh", "docker"); code == 0 {
		t.Fatal(out)
	}
	sameTree(t, before, tree(t, repo))
	write(t, repo+"/telegram/build/ca-certificates.crt", "old ca", 0644)
	before = tree(t, repo)
	for _, env := range []string{"FAKE_FAIL_MV=1", "FAKE_FAIL_MV=2", "FAKE_KILL_MV=1", "FAKE_KILL_MV=2"} {
		if code, out := run([]string{env}, "build.sh", "docker"); code == 0 || strings.Contains(out, "docker compose") {
			t.Fatal(env, code, out)
		}
		sameTree(t, before, tree(t, repo))
	}
	if code, out := run(nil, "build.sh", "docker"); code != 0 || !strings.Contains(out, "docker compose build") {
		t.Fatal(code, out)
	}
	if entries, _ := os.ReadDir(repo + "/telegram/build"); len(entries) != 2 {
		t.Fatal(entries)
	}
}

func TestComponentDependencyBoundary(t *testing.T) {
	deps := func(pkg string) []string {
		out, err := exec.Command("go", "list", "-deps", pkg).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(out))
	}
	handoff, ask := deps("./cmd/handoff"), deps("./cmd/ask-human")
	for _, p := range []string{"askhuman", "telegram", "bridgeledger", "bridgewire"} {
		if slices.Contains(handoff, module+"internal/"+p) {
			t.Error("handoff 不应编入审批或接收器代码", p)
		}
	}
	if slices.Contains(handoff, "net/http") {
		t.Error("handoff 不应编入 HTTP 客户端或服务端")
	}
	for _, p := range []string{"cli", "route"} {
		if slices.Contains(ask, module+"internal/"+p) {
			t.Error("ask-human 不应编入台账命令", p)
		}
	}
	hv := deps("./cmd/hv")
	for _, p := range []string{"ledger", "cli", "askhuman", "bridgeledger", "bridgewire"} {
		if slices.Contains(hv, module+"internal/"+p) {
			t.Error("hv 不应编入台账或审批代码", p)
		}
	}
	for _, p := range []string{"net/http", "modernc.org/sqlite"} {
		if slices.Contains(hv, p) {
			t.Error("hv 不应编入", p)
		}
	}
	hr := deps("./cmd/hr")
	for _, p := range []string{"cli", "askhuman", "bridgeledger", "bridgewire", "route"} {
		if slices.Contains(hr, module+"internal/"+p) {
			t.Error("hr 不应编入台账命令或审批代码", p)
		}
	}
	if slices.Contains(hr, "net/http") {
		t.Error("hr 不应编入 HTTP 客户端或服务端")
	}
	for _, c := range []string{"herdr-mods", "herdr-prefs"} {
		for _, p := range deps("./cmd/" + c) {
			if p == "net/http" || p == "modernc.org/sqlite" || p == module+"internal/ledger" || p == module+"internal/hr" {
				t.Error(c, "不应编入", p)
			}
		}
	}
	// 打包程序只能依赖标准库和版本读取代码，不受本机模块目录影响。
	for _, p := range deps("./tools/pack") {
		if strings.Contains(strings.Split(p, "/")[0], ".") && p != module+"tools/pack" && p != module+"internal/buildinfo" {
			t.Error("打包程序不应依赖", p)
		}
	}
	// 共享数据代码必须来自同一个包，版本报告才可比较。
	for _, d := range [][]string{handoff, ask} {
		if !slices.Contains(d, module+"internal/ledger") {
			t.Error("缺少共享台账代码")
		}
	}
}

// 真实构建：打包各组件，在虚构 HOME 解包安装，再逐个单独更新。
func TestRealBuildInstallAndSingleUpdate(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src, home := filepath.Join(root, "src"), filepath.Join(root, "home")
	bin := filepath.Join(home, ".local", "bin")
	sh := func(script string) string {
		t.Helper()
		c := exec.Command("sh", "-euc", script)
		c.Env = append(os.Environ(), "SRC="+src, "HOME="+home, "BIN="+bin, "GOFLAGS=-buildvcs=false",
			"GOCACHE="+goenv(t, "GOCACHE"), "GOMODCACHE="+goenv(t, "GOMODCACHE"), "GOPATH="+goenv(t, "GOPATH"), "GOPROXY=off")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return string(out)
	}
	report := func(name string) map[string]any {
		t.Helper()
		c := exec.Command(filepath.Join(bin, name), "version")
		c.Env = []string{"HOME=" + home, "PATH=" + bin}
		out, err := c.Output()
		var v map[string]any
		if err != nil || json.Unmarshal(out, &v) != nil || v["component"] != name {
			t.Fatal(name, err, string(out))
		}
		return v
	}
	sh(`mkdir -p "$SRC" "$BIN"; cp -R build.sh go.mod go.sum cmd internal guides mods "$SRC/"; mkdir "$SRC/telegram"; cp telegram/build.sh "$SRC/telegram/"`)
	sh(`cd "$SRC"; ./build.sh local; tar -C dist -cf "$HOME/all.tar" ask-human handoff hv hr herdr-mods herdr-prefs; mkdir "$HOME/unpack"; tar -C "$HOME/unpack" -xf "$HOME/all.tar"
		for name in handoff ask-human hv hr herdr-mods herdr-prefs; do install -m 755 "$HOME/unpack/$name" "$BIN/$name"; done`)
	report("hv")
	report("hr")
	ask, handoff := report("ask-human"), report("handoff")
	for _, k := range []string{"schema_version", "input_schema"} {
		if ask[k] == nil || ask[k] != handoff[k] {
			t.Fatal(k, ask[k], handoff[k])
		}
	}
	for _, tc := range []struct{ update, other string }{{"handoff", "ask-human"}, {"ask-human", "hv"}, {"hv", "hr"}, {"hr", "herdr-mods"}, {"herdr-mods", "herdr-prefs"}, {"herdr-prefs", "handoff"}} {
		before, old := report(tc.other), report(tc.update)
		// 改动该命令自己的源码，模拟单组件新版本。
		f := filepath.Join(src, "cmd", tc.update, "extra.go")
		write(t, f, "package main\n\nimport \"os\"\n\nfunc init() { os.Setenv(\"OUTRIDER_TEST_BUILD\", \"2\") }\n", 0600)
		sh(`cd "$SRC"; ./build.sh local ` + tc.update + `; install -m 755 dist/` + tc.update + ` "$BIN/` + tc.update + `"`)
		if report(tc.other)["binary_sha256"] != before["binary_sha256"] || report(tc.update)["binary_sha256"] == old["binary_sha256"] {
			t.Fatal("单组件更新影响了另一组件或未生效", tc.update)
		}
	}
	// 只装 handoff 时可独立使用，不产生审批配置。
	sh(`rm "$BIN/ask-human" "$BIN/hv" "$BIN/hr" "$BIN/herdr-mods" "$BIN/herdr-prefs"`)
	report("handoff")
	// Linux 上 go 命令自己会写 ~/.config/go，不属于本项目。
	entries, _ := os.ReadDir(filepath.Join(home, ".config"))
	for _, e := range entries {
		if e.Name() != "go" {
			t.Fatal("版本查询或安装写入了用户配置", e.Name())
		}
	}
}

func goenv(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("go", "env", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
