package hr

import (
	"slices"
	"strings"
	"testing"
)

func TestWrap(t *testing.T) {
	for _, c := range []struct {
		text string
		cols int
		want []string
	}{{"中文abc", 4, []string{"中文", "abc"}}, {"codex app-server stop", 12, []string{"codex ", "app-server ", "stop"}}, {"用 agent 上手", 9, []string{"用 agent ", "上手"}},
		{"请先执行codex", 12, []string{"请先执行", "codex"}}, {"", 5, []string{""}}, {"a\x1b[31mb\u202e", 20, []string{"a [31mb "}}} {
		if got := wrap(c.text, c.cols, "", ""); !slices.Equal(got, c.want) {
			t.Fatalf("%q，应为 %q", got, c.want)
		}
	}
	for cols := 8; cols < 40; cols++ {
		for _, line := range wrap(strings.Repeat("处理：codex features disable daemon_auto_start，然后重新打开会话。", 3), cols, "  ", "    ") {
			if width(line) > cols {
				t.Fatalf("%d %q", cols, line)
			}
		}
	}
}

func TestDiff(t *testing.T) {
	for _, c := range []struct{ old, new, want string }{
		{"", "a\nb\n", "@@ -0,0 +1,2 @@\n+a\n+b"},
		{"a\n", "", "@@ -1 +0,0 @@\n-a"},
		{"1\n2\n3\n4\n5\n6\n7\n8\n9\n", "1\n2\n3\n4\nx\n6\n7\n8\n9\n", "@@ -2,7 +2,7 @@\n 2\n 3\n 4\n-5\n+x\n 6\n 7\n 8"},
		{"a\nb\n", "a\nb\nc\n", "@@ -1,2 +1,3 @@\n a\n b\n+c"},
		{"same\n", "same\n", ""},
	} {
		if got := strings.Join(diff(c.old, c.new), "\n"); got != c.want {
			t.Fatalf("%q\n应为 %q", got, c.want)
		}
	}
}

func TestShellWords(t *testing.T) {
	for text, want := range map[string][]string{`a 'b c' "d e\"" f\ g`: {"a", "b c", `d e"`, "f g"}, `codex -c 'x="y"'`: {"codex", "-c", `x="y"`}, "": nil, `a ''`: {"a", ""}} {
		got, err := splitWords(text)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%q %q %v", text, got, err)
		}
		if again, err := splitWords(quoteAll(got)); err != nil || !slices.Equal(again, got) {
			t.Fatalf("%q %v", again, err)
		}
	}
	for _, bad := range []string{`'`, `"a`, `a\`} {
		if _, err := splitWords(bad); err == nil {
			t.Fatal(bad)
		}
	}
}
