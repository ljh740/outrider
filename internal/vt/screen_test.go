package vt

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// 样本是真实程序在伪终端中的输出，只含虚构内容。raw 为程序的原始输出，hc 为经 hc attach --observe 收到的输出。
// 每个尺寸一段，screens 是 tmux 收到前若干块后的画面（capture-pane -p -e -N）。
type segment struct {
	Cols, Rows int
	Chunks     [][]byte
	Screens    map[string][]string
}

func samples(t testing.TB) map[string][]segment {
	t.Helper()
	files, _ := filepath.Glob("testdata/*.json.gz")
	if len(files) == 0 {
		t.Fatal("没有样本")
	}
	all := map[string][]segment{}
	for _, file := range files {
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		z, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(err)
		}
		var s []segment
		if err := json.NewDecoder(z).Decode(&s); err != nil {
			t.Fatal(file, err)
		}
		f.Close()
		all[strings.TrimSuffix(filepath.Base(file), ".json.gz")] = s
	}
	return all
}

func open(t testing.TB, cols, rows int, data ...string) *Screen {
	t.Helper()
	s, err := New(cols, rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range data {
		s.Write([]byte(d))
	}
	return s
}

// dump 逐格列出字符和样式，便于与 tmux 的画面比较。
func dump(s *Screen, y int) (cells []string) {
	for _, c := range s.lines[y] {
		if c.char != tail {
			c.style.attr &^= blink
			if c.text() == " " {
				c.style.fg, c.style.attr = 0, c.style.attr&(reverse|underline|strike)
			}
			cells = append(cells, c.text()+c.style.sequence())
		}
	}
	return
}

func TestMatchesTmux(t *testing.T) {
	for name, segments := range samples(t) {
		for i, g := range segments {
			s := open(t, g.Cols, g.Rows)
			for n, chunk := range g.Chunks {
				s.Write(chunk)
				want, ok := g.Screens[strconv.Itoa(n+1)]
				if !ok {
					continue
				}
				// capture-pane 的样式跨行延续，整屏写入同一个画面后再比较。
				ref := open(t, g.Cols, g.Rows, "\x1b[?7l")
				for y, line := range want {
					fmt.Fprintf(ref, "\x1b[%dH%s", y+1, line)
				}
				for y := range g.Rows {
					if a, b := dump(s, y), dump(ref, y); !slices.Equal(a, b) {
						t.Errorf("%s 第 %d 段 %dx%d 前 %d 块 第 %d 行\n得到 %q\n应为 %q", name, i, g.Cols, g.Rows, n+1, y, s.Line(y, 0, g.Cols, true), ref.Line(y, 0, g.Cols, true))
						break
					}
				}
			}
		}
	}
}

// 连接可能在任意字节处分包，结果应与一次收到相同。
func TestSplitAnywhere(t *testing.T) {
	for name, segments := range samples(t) {
		for _, g := range segments {
			data := slices.Concat(g.Chunks...)
			whole, bytes := open(t, g.Cols, g.Rows, string(data)), open(t, g.Cols, g.Rows)
			for i := range data {
				bytes.Write(data[i : i+1])
			}
			for y := range g.Rows {
				if a, b := whole.Line(y, 0, g.Cols, true), bytes.Line(y, 0, g.Cols, true); a != b {
					t.Fatalf("%s %q %q", name, a, b)
				}
			}
		}
	}
}

func TestScreen(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{ // 9x3，行尾空格省略
		{"行尾宽字符", "1234567长长", "1234567长|长|"},
		{"放不下的宽字符整个换行", "12345678长", "12345678|长|"},
		{"覆盖宽字符的一半", "长长\x1b[1;2Hx\x1b[1;3Hy", " xy||"},
		{"擦除宽字符的一半", "a长b\x1b[1;3H\x1b[K", "a||"},
		{"组合字符", "e\u0301x\u200by\u202e", "e\u0301xy||"},
		{"表情合成", "👩\u200d💻x", "👩\u200d💻x||"},
		{"换行前的等待", "123456789\rA\x1b[K", "A||"},
		{"换行后回滚", "1\r\n2\r\n3\r\n4", "2|3|4"},
		{"关闭自动换行", "\x1b[?7l1234567890", "123456780||"},
		{"滚动区", "1\r\n2\r\n3\x1b[2;3r\x1b[3;1H\n4", "1|3|4"},
		{"无参数的滚动区使光标归位", "\x1b[2;3r\x1b[3;1H\x1b[rx", "x||"},
		{"反向滚动", "1\r\n2\x1b[H\x1bM0", "0|1|2"},
		{"插入与删除行", "1\r\n2\r\n3\x1b[1;1H\x1b[L\x1b[2;1H\x1b[M", "|2|"},
		{"插入与删除字符", "abcdef\x1b[1;2H\x1b[2@\x1b[1;5H\x1b[P", "a  bdef||"},
		{"插入模式", "abc\x1b[1;1H\x1b[4hX\x1b[4lY", "XYbc||"},
		{"备用屏幕", "main\x1b[?1049h\x1b[Halt\x1b[?1049l!", "main!||"},
		{"制表位", "a\tb\x1b[3g\r\tc", "a       c||"},
		{"制表符字符集", "\x1b(0lqk\x1b(Bq", "┌─┐q||"},
		{"重复", "ab\x1b[3b", "abbbb||"},
		{"相对移动不越界", "\x1b[99;99Hx\x1b[99A\x1b[99Dy\x1b[99B\x1b[99Cz", "y||        z"},
		{"超大参数", "\x1b[99999999999999999999;1Hx\x1b[4294967297A", "||x"},
		{"标题与查询不显示", "a\x1b]0;标题\x07b\x1b]8;;http://x\x1b\\c\x1bP+q544e\x1b\\d\x1b_x\x1b\\e\x1b[c\x1b[6n\x1b[>0q", "abcde||"},
		{"未知序列", "a\x1b[?2026hb\x1b[=5;1uc\x1b[>4;2md\x1b[?4me\x1b[1;2;3;4zf\x1b%Gg\x1b[1$wh", "abcdefgh||"},
		{"不完整的序列", "ab\x1b[38;5", "ab||"},
		{"被打断的序列", "a\x1b[3\x1b[1Cb\x1b]0;x\x1b[1Cc\x1b[3\x18d", "a b cd||"},
		{"无效 UTF-8", "a\xffb\xe4\xbdc\xe4\x1b[1Cd", "a\ufffdb\ufffdc\ufffd d||"},
		{"行分隔符", "a\u2028b\u0085c", "abc||"},
	} {
		s := open(t, 9, 3, c.in)
		var lines []string
		for y := range 3 {
			lines = append(lines, strings.TrimRight(s.Line(y, 0, 9, false), " "))
		}
		if got := strings.Join(lines, "|"); got != c.want {
			t.Errorf("%s 得到 %q，应为 %q", c.name, got, c.want)
		}
	}
}

func TestStyles(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[31mx":                               "\x1b[0;31mx",
		"\x1b[1;2;3;4;5;7;9;97;104mx":             "\x1b[0;1;2;3;4;7;9;97;104mx",
		"\x1b[1;4;7m\x1b[22;24;27mx":              "\x1b[0mx",
		"\x1b[38;5;208;48;2;1;2;3mx":              "\x1b[0;38;5;208;48;2;1;2;3mx",
		"\x1b[38:5:9;1mx":                         "\x1b[0;1;91mx",
		"\x1b[38:2::1:2:3;48:2:4:5:6mx":           "\x1b[0;38;2;1;2;3;48;2;4;5;6mx",
		"\x1b[4:3;58;5;1mx":                       "\x1b[0;4mx",
		"\x1b[4;4:0;58:2::1:2:3mx":                "\x1b[0mx",
		"\x1b[38;5;999;1mx":                       "\x1b[0;1mx",
		"\x1b[1;31m\x1b[mx":                       "\x1b[0mx",
		"\x1b[31m\x1b[39;42m\x1b[49mx":            "\x1b[0mx",
		"\x1b[41m\x1b[K":                          "\x1b[0;41m ",
		"\x1b[38m\x1b[38;2;1mx":                   "\x1b[0mx",
		"\x1b[" + strings.Repeat("1;", 99) + "mx": "\x1b[0;1mx",
	} {
		if got := open(t, 4, 1, in).Line(0, 0, 1, true); got != want {
			t.Errorf("%q 得到 %q，应为 %q", in, got, want)
		}
	}
}

// 水平移动时可能切到宽字符中间，用空格补齐，不让后面的内容错位。
func TestLineClipsWideCharacters(t *testing.T) {
	s := open(t, 8, 2, "a长b文\r\n  x")
	for _, c := range []struct {
		from, width int
		want        string
	}{{0, 8, "a长b文  "}, {0, 2, "a "}, {0, 3, "a长"}, {2, 3, " b "}, {1, 2, "长"}, {7, 9, " "}, {8, 1, ""}} {
		if got := s.Line(0, c.from, c.width, false); got != c.want {
			t.Errorf("%d+%d 得到 %q，应为 %q", c.from, c.width, got, c.want)
		}
	}
	if s.Filled() != 2 || open(t, 3, 3, "\x1b[41m  ").Filled() != 0 {
		t.Error("有内容的行数不符")
	}
	for _, size := range [][2]int{{0, 1}, {1, 0}, {MaxCols + 1, 1}, {1, MaxRows + 1}, {-1, 5}} {
		if _, err := New(size[0], size[1]); err == nil {
			t.Error("接受了异常尺寸", size)
		}
	}
}

// 任意输入都不能崩溃、不能增加内存，输出中只有可见字符和自己生成的颜色。
func FuzzScreen(f *testing.F) {
	for _, segments := range samples(f) {
		for _, g := range segments {
			f.Add(g.Cols, g.Rows, slices.Concat(g.Chunks...))
		}
	}
	f.Add(1, 1, []byte("长\x1b[1049h\x1b[2;1r\x1b[9L\t\x1b[5S\x1b8"))
	f.Fuzz(func(t *testing.T, cols, rows int, data []byte) {
		s, err := New(cols%130, rows%50)
		if err != nil {
			return
		}
		s.Write(data)
		if len(s.params) > maxParams+1 || len(s.partial) > 3 || len(s.lines) != s.rows || s.other != nil && len(s.other) != s.rows ||
			s.cur.x < 0 || s.cur.x > s.cols || s.cur.y < 0 || s.cur.y >= s.rows || s.top < 0 || s.top > s.bottom || s.bottom >= s.rows {
			t.Fatalf("状态越界 %+v", s.cur)
		}
		for y, line := range s.lines {
			if len(line) != s.cols {
				t.Fatal("行宽改变")
			}
			for _, c := range line {
				if len(c.marks) > maxMarks {
					t.Fatal("组合字符过长")
				}
			}
			text := s.Line(y, 0, s.cols, false)
			if !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool {
				return r < 0x20 || r >= 0x7f && r < 0xa0 || Width(r) == 0 && r != joiner && !unicode.Is(unicode.M, r)
			}) {
				t.Fatalf("输出了控制字符 %q", text)
			}
			total := 0
			for x, c := range line {
				if c.char == tail && (x == 0 || Width(line[x-1].char) != 2) {
					t.Fatal("多余的右半格")
				}
			}
			for _, c := range line {
				if c.char != tail {
					total += max(1, Width(c.char))
				}
			}
			if total != s.cols {
				t.Fatalf("占 %d 格，应为 %d：%q", total, s.cols, text)
			}
		}
	})
}
