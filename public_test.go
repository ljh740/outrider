package outrider_test

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
)

func publicFiles(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("git", "ls-files", "-coz", "--exclude-standard").Output()
	if err != nil {
		t.Skip("不在 Git 工作区")
	}
	var files []string
	for _, f := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		fi, err := os.Lstat(f)
		if os.IsNotExist(err) { // 已从工作区删除，尚未提交
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if f == "CLAUDE.md" {
			if to, err := os.Readlink(f); err != nil || to != "AGENTS.md" {
				t.Errorf("CLAUDE.md 应是指向 AGENTS.md 的相对链接，现在是 %q", to)
			}
			continue
		}
		if !fi.Mode().IsRegular() {
			t.Errorf("%s 不是普通文件", f)
			continue
		}
		files = append(files, f)
	}
	return files
}

func TestPublicFilesAreSelfContained(t *testing.T) {
	// 个人主目录和外接卷路径。示例统一使用 example、me 等虚构用户。
	personal := regexp.MustCompile(`/(?:Users|home)/[A-Za-z0-9_][A-Za-z0-9._-]*/|/Volumes/[A-Za-z0-9]`)
	// 本机注册表、授信、凭据和运行状态的文件名。虚构示例只放在 examples/，且使用其他名称或已登记。
	private := regexp.MustCompile(`^(roles|hv|routes|config|non-git|identity)\.json$|^(bot|api|bridge)-token$|^\.env|\.(sqlite|state|sock|log|pem|key)$`)
	for _, f := range publicFiles(t) {
		if private.MatchString(filepath.Base(f)) && f != "examples/hv.json" && !strings.HasPrefix(f, "examples/personal-config/") {
			t.Errorf("%s 看起来是本机配置或运行数据", f)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range personal.FindAllString(string(b), -1) {
			if !strings.HasPrefix(m, "/home/example/") {
				t.Errorf("%s 含有本机路径 %s", f, m)
			}
		}
	}
}

var (
	mdLink    = regexp.MustCompile(`\]\(([^)\s]+)\)|(?:href|src)="([^"]+)"|(https://[^\s)>"` + "`" + `]+)`)
	mdHeading = regexp.MustCompile(`^(#{1,6}) +(.+?)\s*$`)
)

// 说明文字中的链接目标，以及标题在 GitHub 上的锚点。代码块不算，但 text 块是给用户复制的话，其中的网址也要核对。
func markdown(t *testing.T, file string) (links, headings []string, anchors map[string]bool) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	anchors = map[string]bool{}
	fenced, copied := false, false
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			copied = fenced && strings.TrimSpace(line) == "```text"
			continue
		}
		if fenced && !copied {
			continue
		}
		for _, m := range mdLink.FindAllStringSubmatch(line, -1) {
			links = append(links, m[1]+m[2]+m[3])
		}
		if m := mdHeading.FindStringSubmatch(line); m != nil && !fenced {
			headings = append(headings, m[1])
			slug := strings.Map(func(r rune) rune {
				switch {
				case r == ' ':
					return '-'
				case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
					return unicode.ToLower(r)
				}
				return -1
			}, m[2])
			name := slug
			for i := 1; anchors[name]; i++ {
				name = fmt.Sprintf("%s-%d", slug, i)
			}
			anchors[name] = true
		}
	}
	if fenced {
		t.Errorf("%s 有没结束的代码块", file)
	}
	return links, headings, anchors
}

// 相对链接和指向本仓库主线的完整网址，文件与锚点都要存在。
func TestDocumentLinksResolve(t *testing.T) {
	online := regexp.MustCompile(`^https://(?:github\.com/ljh740/outrider/(?:blob|tree)|raw\.githubusercontent\.com/ljh740/outrider)/main/`)
	for _, f := range publicFiles(t) {
		if filepath.Ext(f) != ".md" {
			continue
		}
		links, _, _ := markdown(t, f)
		for _, link := range links {
			file, anchor, _ := strings.Cut(link, "#")
			target := filepath.Join(filepath.Dir(f), file)
			if at := online.FindString(file); at != "" {
				target = filepath.Clean(strings.TrimPrefix(file, at))
			} else if strings.Contains(file, "://") {
				continue
			} else if file == "" {
				target = f
			}
			if _, err := os.Stat(target); err != nil || !filepath.IsLocal(target) {
				t.Errorf("%s 的链接 %s 在公开源码中不可用", f, link)
				continue
			}
			if anchor == "" {
				continue
			}
			if name, err := url.PathUnescape(anchor); err != nil || filepath.Ext(target) != ".md" {
				t.Errorf("%s 的链接 %s 无法核对锚点", f, link)
			} else if _, _, anchors := markdown(t, target); !anchors[name] {
				t.Errorf("%s 的链接 %s 指向不存在的标题", f, link)
			}
		}
	}
}

// 两份主页一起改：标题层级、命令，以及链接和图片的目标与顺序都要一致。
// 中文版的图片带 .zh-CN，页内锚点按标题的位置对应。
func TestHomePagesMatch(t *testing.T) {
	const en, zh = "README.md", "README.zh-CN.md"
	shape := func(file, other string) (links, headings, commands []string) {
		links, headings, _ = markdown(t, file)
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile("(?s)```sh\n(.*?)```").FindAllStringSubmatch(string(b), -1) {
			commands = append(commands, m[1])
		}
		var order []string
		for _, m := range regexp.MustCompile(`(?m)^#+ +(.+?)\s*$`).FindAllStringSubmatch(string(b), -1) {
			order = append(order, strings.ReplaceAll(strings.ToLower(m[1]), " ", "-"))
		}
		if !slices.Contains(links, other) {
			t.Errorf("%s 没有指向 %s", file, other)
		}
		for i, link := range links {
			if link == other {
				links[i] = "另一种语言"
			} else if strings.HasPrefix(link, "#") {
				links[i] = fmt.Sprintf("第 %d 节", slices.Index(order, link[1:])+1)
			} else if strings.HasPrefix(link, "assets/") {
				links[i] = strings.Replace(link, ".zh-CN.", ".", 1)
			}
		}
		return links, headings, commands
	}
	enLinks, enHeadings, enCommands := shape(en, zh)
	zhLinks, zhHeadings, zhCommands := shape(zh, en)
	if !slices.Equal(enHeadings, zhHeadings) {
		t.Errorf("两份主页的章节不一致：%v 与 %v", enHeadings, zhHeadings)
	}
	if !slices.Equal(enCommands, zhCommands) {
		t.Errorf("两份主页的命令不一致：\n%q\n%q", enCommands, zhCommands)
	}
	if !slices.Equal(enLinks, zhLinks) {
		t.Errorf("两份主页的链接不一致：\n%v\n%v", enLinks, zhLinks)
	}
}

func TestSharedTextsStayInSync(t *testing.T) {
	read := func(name string) []byte {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	license := read("LICENSE")
	if !bytes.HasPrefix(license, []byte("MIT License\n\nCopyright (c) 2026 outrider contributors\n")) {
		t.Error("LICENSE 不是约定的 MIT 文本")
	}
	for _, pair := range [][2]string{
		{"prompts/herdr-handoff.md", "guides/skill/references/handoff.md"},
		{"prompts/ask-human-rule.md", "guides/skill/references/approval.md"},
		{"mods/personal-agents/LICENSE", "mods/personal-spaces/LICENSE"},
	} {
		if !bytes.Equal(read(pair[0]), read(pair[1])) {
			t.Error(pair[0], "与", pair[1], "不一致")
		}
	}
}

// macOS 自带的 bash 3.2 会把紧跟在变量名后面的中文当成变量名的一部分，必须写成 ${name}。
func TestPublicScriptsBraceVariablesBeforeChinese(t *testing.T) {
	bare := regexp.MustCompile(`\$[A-Za-z_][A-Za-z_0-9]*[^\x00-\x7f]`)
	for _, f := range publicFiles(t) {
		if filepath.Ext(f) != ".sh" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := bare.Find(b); m != nil {
			t.Errorf("%s 中的 %s 要写成 ${…}", f, m)
		}
	}
}
