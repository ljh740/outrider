package outrider_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestReleaseIsDraftedCheckedThenPublished(t *testing.T) {
	version := latestVersion(t)
	tag, name, commit := "v"+version, "outrider-"+version, strings.Repeat("a", 40)
	old := releaseRow{ID: 100, Tag: "v0.0.1", Name: "old", Latest: "true"}
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, fail, want string
		edit             func(dir, state string) // 改动包目录或已有的 Release
		public           bool                    // 结束后该标签有公开的 Release
		drafts           int                     // 结束后留下的草稿
	}{
		{name: "成功", want: "已发布", public: true},
		{name: "读不到标签", fail: "tag", want: "没有创建任何内容"},
		{name: "标签被移动", fail: "moved", want: "不是已验证的"},
		{name: "查询失败", fail: "list", want: "没有创建任何内容"},
		{name: "创建失败", fail: "create", want: "创建草稿的结果不确定"},
		{name: "上传中断，没有留下文件", fail: "upload", want: "已删除没有完成的草稿"},
		{name: "上传中断，留下的文件不知道是谁的", fail: "upload-partial", want: "无法确认来源的内容，没有删除", drafts: 1},
		{name: "已上传但回执丢失", fail: "upload-lost", want: "无法确认来源的内容，没有删除", drafts: 1},
		{name: "资产损坏", fail: "corrupt", want: "不一致"},
		{name: "资产大小不符", fail: "short", want: "信息不符"},
		{name: "上传期间标签被移动", fail: "moved-later", want: "已删除没有完成的草稿"},
		{name: "草稿被改名并出现同标签草稿", fail: "renamed", want: "无法确认来源的内容，没有删除", drafts: 2},
		{name: "只有说明被改", fail: "body", want: "无法确认来源的内容，没有删除", drafts: 1},
		{name: "追加了别的资产", fail: "appended", want: "无法确认来源的内容，没有删除", drafts: 1},
		{name: "资产被替换", fail: "replaced", want: "无法确认来源的内容，没有删除", drafts: 1},
		{name: "公开后说明被改", fail: "body-after", want: "与核对过的不同", public: true},
		{name: "回读后资产被移除", fail: "removed", want: "没有公开"},
		{name: "公开后资产被移除", fail: "after", want: "与核对过的不同", public: true},
		{name: "回读失败", fail: "download", want: "已删除没有完成的草稿"},
		{name: "公开失败", fail: "publish", want: "已删除没有完成的草稿"},
		{name: "已公开但回执丢失", fail: "publish-lost", want: "已经公开", public: true},
		{name: "草稿删不掉", fail: "delete", want: "没有删除成功", drafts: 1},
		{name: "状态不明", fail: "state", want: "无法确认 Release", drafts: 1},
		{name: "已有 Release", want: "不覆盖", public: true, edit: func(_, state string) {
			b, _ := json.Marshal([]releaseRow{old, {ID: 101, Tag: tag, Name: "mine"}})
			os.WriteFile(state+"/releases.json", b, 0o600)
		}},
		{name: "已有草稿", want: "不覆盖", drafts: 1, edit: func(_, state string) {
			b, _ := json.Marshal([]releaseRow{old, {ID: 101, Tag: tag, Name: "mine", Draft: true}})
			os.WriteFile(state+"/releases.json", b, 0o600)
		}},
		{name: "包被改动", want: "不一致", edit: func(dir, _ string) { os.WriteFile(dir+"/"+name+"-linux-arm64.tar.gz", []byte("x"), 0o600) }},
		{name: "多余文件", want: "不一致", edit: func(dir, _ string) { os.WriteFile(dir+"/extra", nil, 0o600) }},
		{name: "多余目录", want: "中不是只有", edit: func(dir, _ string) { os.Mkdir(filepath.Dir(dir)+"/outrider-0.0.1", 0o700) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			bin, state, packages, tmp := root+"/bin", root+"/state", root+"/packages", root+"/tmp"
			dir := packages + "/" + name
			for _, d := range []string{bin, state, dir, tmp} {
				must(t, os.MkdirAll(d, 0o700))
			}
			self, err := os.Executable()
			must(t, err)
			must(t, os.Symlink(self, bin+"/gh"))
			files := map[string]string{
				name + "-linux-arm64.tar.gz": "package one", "hr-" + version + "-darwin-arm64.tar.gz": "package two",
				name + ".json": fmt.Sprintf("{\n  \"tag\": %q,\n  \"commit\": %q\n}\n", tag, commit),
			}
			sums := ""
			for f, body := range files {
				must(t, os.WriteFile(dir+"/"+f, []byte(body), 0o600))
				sums += fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(body)), f)
			}
			files["SHA256SUMS"] = sums
			must(t, os.WriteFile(dir+"/SHA256SUMS", []byte(sums), 0o600))
			b, _ := json.Marshal([]releaseRow{old})
			must(t, os.WriteFile(state+"/releases.json", b, 0o600))
			if tc.edit != nil {
				tc.edit(dir, state)
			}
			c := exec.Command("./release.sh", "publish", tag, commit, packages)
			c.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + root, "TMPDIR=" + tmp, "LANG=en_US.UTF-8",
				"GH_REPO=ljh740/outrider", "GH_TOKEN=fake", "FAKE=" + state, "TAG=" + tag, "COMMIT=" + commit, "FAIL=" + tc.fail}
			out, err := c.CombinedOutput()
			if !strings.Contains(string(out), tc.want) || (err == nil) != (tc.name == "成功") {
				t.Fatal(err, string(out))
			}
			if left, _ := os.ReadDir(tmp); len(left) != 0 {
				t.Fatal("留下了临时文件", left)
			}
			b, err = os.ReadFile(state + "/releases.json")
			must(t, err)
			var rows []releaseRow
			must(t, json.Unmarshal(b, &rows))
			if rows[0] != old {
				t.Fatal("改动了其他版本的 Release", rows)
			}
			public, drafts := false, 0
			for _, r := range rows[1:] {
				if r.Draft {
					drafts++
				} else {
					public = true
				}
				if r.Name != "mine" && r.Name != "theirs" && (r.Latest != map[bool]string{true: "true"}[!r.Draft] || r.Target != commit || r.Name != "Outrider "+version) {
					t.Fatal(r)
				}
			}
			if public != tc.public || drafts != tc.drafts {
				t.Fatal(string(out), string(b))
			}
			if tc.name != "成功" {
				return
			}
			b, err = os.ReadFile(state + "/assets.json")
			must(t, err)
			var assets []struct {
				ID            int
				Release, Name string
			}
			must(t, json.Unmarshal(b, &assets))
			for _, a := range assets {
				if got, _ := os.ReadFile(fmt.Sprintf("%s/%d", state, a.ID)); a.Release != "101" || string(got) != files[a.Name] {
					t.Fatal("资产与包不同", a)
				}
			}
			if len(assets) != len(files) {
				t.Fatal("资产不全", assets)
			}
			body := rows[1].Body
			for _, want := range []string{changes(t, version), "/ljh740/outrider/" + tag + "/install.sh | sh -s -- --version " + version, "没有经过 Apple 公证", "不要为此关闭系统的安全功能", "-c SHA256SUMS", "/blob/" + tag + "/docs/install.md"} {
				if !strings.Contains(body, want) {
					t.Fatal("说明缺少", want, body)
				}
			}
		})
	}
}

// changes 是更新记录中一节的内容。
func changes(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(b), "\n## "+name+"\n")
	if !ok {
		t.Fatal("更新记录中没有", name)
	}
	text, _, _ := strings.Cut(rest, "\n## ")
	return strings.TrimSpace(text)
}

func latestVersion(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^## (\d+\.\d+\.\d+)$`).FindSubmatch(b)
	if m == nil {
		t.Fatal("更新记录中没有版本")
	}
	return string(m[1])
}

// 更新记录的各节从“未发布”开始，版本递减，没有空的版本。
func TestChangelogIsOrdered(t *testing.T) {
	b, err := os.ReadFile("CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	heads := regexp.MustCompile(`(?m)^## (.+)$`).FindAllStringSubmatch(string(b), -1)
	if len(heads) < 2 || heads[0][1] != "未发布" {
		t.Fatal(heads)
	}
	last := []int{1 << 30, 0, 0}
	for _, h := range heads[1:] {
		var v [3]int
		if _, err := fmt.Sscanf(h[1], "%d.%d.%d", &v[0], &v[1], &v[2]); err != nil || fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]) != h[1] || slices.Compare(v[:], last) >= 0 {
			t.Error("版本格式或顺序不对", h[1])
		}
		if last = v[:]; changes(t, h[1]) == "" {
			t.Error(h[1], "没有内容")
		}
	}
}

// 在临时仓库中走一遍 prepare 和 check。
func TestReleasePrepare(t *testing.T) {
	const head = "# 更新记录\n\n说明。\n\n## 未发布\n"
	root := t.TempDir()
	script, err := os.ReadFile("release.sh")
	if err != nil {
		t.Fatal(err)
	}
	write(t, root+"/release.sh", string(script), 0o755)
	run := func(name string, args ...string) (int, string) {
		t.Helper()
		c := exec.Command(name, args...)
		c.Dir = root
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, _ := c.CombinedOutput()
		return c.ProcessState.ExitCode(), string(out)
	}
	commit := func(text string) {
		t.Helper()
		write(t, root+"/CHANGELOG.md", text, 0o644)
		run("git", "add", "-A")
		if code, out := run("git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "t"); code != 0 {
			t.Fatal(out)
		}
	}
	read := func() string { b, _ := os.ReadFile(root + "/CHANGELOG.md"); return string(b) }
	refuse := func(why string, args ...string) {
		t.Helper()
		before := read()
		if code, out := run("./release.sh", args...); code == 0 || !strings.Contains(out, why) || read() != before {
			t.Error(args, code, out)
		}
	}
	run("git", "init", "-q")
	commit(head + "\n- `hr`：新功能 \\n & 符号。\n")
	refuse("请先运行 ./release.sh prepare", "check", "v1.0.0")
	for _, v := range []string{"1.0", "1.0.0-rc1", "01.0.0", "1.0.0.0", "1x0x0", "hr-v1.0.0", ""} {
		refuse("不是 X.Y.Z", "prepare", v)
	}
	refuse("用法", "prepare")
	refuse("用法", "prepare", "hr", "1.0.0")
	write(t, root+"/other", "", 0o600)
	refuse("工作区不干净", "prepare", "1.0.0")
	os.Remove(root + "/other")
	if code, out := run("./release.sh", "prepare", "v1.0.0"); code != 0 {
		t.Fatal(out)
	}
	first := head + "\n## 1.0.0\n\n- `hr`：新功能 \\n & 符号。\n"
	if read() != first {
		t.Fatal(read())
	}
	if code, out := run("./release.sh", "check", "v1.0.0"); code != 0 {
		t.Fatal(out)
	}
	if _, out := run("git", "status", "--porcelain"); out != " M CHANGELOG.md\n" {
		t.Fatal("改动了其他文件", out)
	}
	for _, tag := range []string{"1.0.0", "vv1.0.0", "v1.0", "v1x0x0", "hr-v1.0.0"} {
		refuse("不是 vX.Y.Z", "check", tag)
	}
	refuse("最近的版本是 1.0.0", "check", "v1.1.0")
	commit(first)
	refuse("没有内容", "prepare", "1.0.1")
	commit(strings.Replace(first, head, head+"\n- 修复。\n", 1))
	refuse("不属于 1.0.0", "check", "v1.0.0")
	for _, v := range []string{"1.0.0", "0.9.9", "0.10.0"} {
		refuse("没有比上一个版本", "prepare", v)
	}
	if code, out := run("./release.sh", "prepare", "1.0.10"); code != 0 {
		t.Fatal(out)
	}
	commit(strings.Replace(read(), head, head+"\n- 又修复。\n", 1))
	refuse("没有比上一个版本", "prepare", "1.0.9") // 按数字比较
	if code, out := run("./release.sh", "prepare", "1.1.0"); code != 0 {
		t.Fatal(out)
	}
	if want := head + "\n## 1.1.0\n\n- 又修复。\n\n## 1.0.10\n\n- 修复。\n\n## 1.0.0\n"; !strings.HasPrefix(read(), want) {
		t.Fatal(read())
	}
	commit("# 更新记录\n\n## 1.0.0\n\n- x\n")
	refuse("第一节应是", "check", "v1.0.0")
	for _, tail := range []string{"## 1.0.0\n\n- a\n\n## 1.0.0\n\n- b\n", "## 1.0.0\n\n- a\n\n## 2.0.0\n\n- b\n", "## 1.0.0\n\n- a\n\n## 其他\n\n- b\n", "## 1.0.0\n\n- a\n\n## 未发布\n\n- b\n",
		"## 1.0.10\n\n- a\n\n## 1.0.9\n\n- b\n\n## 1.0.9\n\n- c\n"} {
		commit(head + "\n" + tail)
		refuse("由新到旧", "check", "v1.0.0")
		refuse("由新到旧", "prepare", "3.0.0")
	}
	commit(head + "\n- 新。\n\n## 1.0.10\n\n- a\n\n## 1.0.9\n\n- b\n\n## 0.20.0\n\n- c\n")
	os.RemoveAll(root + "/.git")
	refuse("无法确认工作区状态", "prepare", "1.0.11")
}

// 只有确定不影响程序的说明文件才能少跑检查。
func TestScopeSkipsOnlyPlainDocuments(t *testing.T) {
	root := t.TempDir()
	script, err := os.ReadFile("tools/ci-scope.sh")
	if err != nil {
		t.Fatal(err)
	}
	write(t, root+"/tools/ci-scope.sh", string(script), 0o755)
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(args, string(out))
		}
	}
	git("init", "-q")
	write(t, root+"/main.go", "package main\n\nfunc main() { println(1) }\n", 0o600)
	git("add", "-A")
	git("commit", "-qm", "base")
	for _, c := range []struct {
		event, want string
		files       []string
	}{
		{"pull_request", "false", []string{"docs/hr.md", "README.md", "README.zh-CN.md", "CHANGELOG.md", "SECURITY.md", "AGENTS.md", "assets/hero.svg", ".github/ISSUE_TEMPLATE/problem.yml", ".github/pull_request_template.md"}},
		{"push", "true", []string{"docs/hr.md"}},
		{"", "true", []string{"docs/hr.md"}},
		{"pull_request", "true", []string{"docs/hr.md", "cmd/hr/main.go"}},
		{"pull_request", "true", []string{"guides/cards/dev.md"}},
		{"pull_request", "true", []string{"mods/handoff/README.md"}},
		{"pull_request", "true", []string{"packaging/hr.md"}},
		{"pull_request", "true", []string{"SETUP.md"}},
		{"pull_request", "true", []string{"assets/demo_test.go"}},
		{"pull_request", "true", []string{"assets/draw.sh"}},
		{"pull_request", "true", []string{".github/ISSUE_TEMPLATE/run.sh"}},
		{"pull_request", "true", []string{"install.sh"}},
		{"pull_request", "true", []string{".github/workflows/ci.yml"}},
		{"pull_request", "true", []string{"docs/含空格 的.go"}},
		{"pull_request", "true", nil},
	} {
		for _, f := range c.files {
			write(t, root+"/"+f, "x", 0o600)
		}
		git("add", "-A")
		git("commit", "-q", "--allow-empty", "-m", "change")
		out, err := exec.Command(root+"/tools/ci-scope.sh", c.event).CombinedOutput()
		if err != nil || string(out) != "code="+c.want+"\n" {
			t.Error(c, err, string(out))
		}
		git("reset", "-q", "--hard", "HEAD^")
	}
	git("mv", "main.go", "README.md") // 把代码改名成说明，仍算改了代码
	git("commit", "-qm", "rename")
	if out, _ := exec.Command(root+"/tools/ci-scope.sh", "pull_request").Output(); string(out) != "code=true\n" {
		t.Error("改名被当作只改了说明", string(out))
	}
}
