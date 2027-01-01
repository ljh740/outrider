package hr

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"

	"github.com/ljh740/outrider/internal/tty"
	"github.com/ljh740/outrider/internal/vt"
)

// 窗口再小就看不清将要确认的内容。
const minCols, minRows = 24, 7

// errQuit 表示用户要求退出，或终端已经关闭。
var errQuit = errors.New("quit")

// option 是菜单中的一项。
type option struct {
	label  string
	value  any // nil 表示只显示，不能选
	detail string
	box    bool // 显示为勾选框
	marked bool
	head   string // 显示在它上方的小标题
}

// display 显示菜单并等待选择。正常终端使用全屏菜单，TERM=dumb 时改用逐行的编号菜单，两者走同一个流程。
type display interface {
	// menu 返回选中项的序号，返回上一层时为 -1。没有选项时只用来阅读。
	menu(title string, text []string, options []option, at int) (int, error)
	busy(text string)
}

func interactive() bool { return tty.Is(0) && tty.Is(1) }

func windowSize() (cols, rows int) {
	w := tty.Usable(tty.Winsize(1))
	return int(w.Col), int(w.Row)
}

func width(s string) (n int) {
	for _, r := range s {
		n += vt.Width(r)
	}
	return n
}

// wrap 按显示宽度折行，不从英文单词中间断开。不可打印的字符换成空格，文件内容不会变成终端控制序列。
func wrap(s string, cols int, first, rest string) []string {
	var out []string
	line, used, space := []rune(first), width(first), 0 // space 是当前行最后一个可以断开的位置
	indent := []rune(rest)
	for _, r := range norm.NFC.String(strings.ReplaceAll(strings.ToValidUTF8(s, "\ufffd"), "\t", "    ")) {
		if !unicode.IsPrint(r) {
			r = ' '
		}
		n := vt.Width(r)
		if used+n > cols && strings.TrimSpace(string(line)) != "" {
			var keep []rune
			if r != ' ' && n < 2 && space > 0 && space*3 > len(line) {
				line, keep = line[:space], slices.Clone(line[space:])
			}
			out = append(out, string(line))
			line, space = append(slices.Clone(indent), keep...), 0
			used = width(string(line))
			if r == ' ' {
				continue
			}
		}
		if (r == ' ' || n == 2) && len(line) > len(indent) {
			space = len(line) + 1
		}
		line, used = append(line, r), used+n
	}
	return append(out, string(line))
}

func (o option) line(number int) string {
	box := ""
	if o.box {
		box = "[ ] "
		if o.marked {
			box = "[x] "
		}
	}
	return fmt.Sprintf("%2d %s%s", number, box, o.label)
}

// plainMenu 是逐行的编号菜单，用于不支持光标控制的终端。
type plainMenu struct {
	stop *interrupts
	in   *bufio.Reader
}

func (p *plainMenu) busy(text string) { fmt.Println("\n" + text) }

func (p *plainMenu) ask(prompt string) (string, error) {
	fmt.Print(prompt)
	for p.in.Buffered() == 0 {
		if p.stop.Err() != nil {
			fmt.Println()
			return "", errQuit
		}
		ready, err := tty.Wait(200*time.Millisecond, []int{0}, nil)
		if err != nil {
			return "", errQuit
		}
		if ready.Read(0) {
			break
		}
	}
	line, err := p.in.ReadString('\n')
	if err != nil && (line == "" || !errors.Is(err, io.EOF)) {
		return "", errQuit
	}
	return strings.TrimSpace(line), nil
}

var menuNumber = regexp.MustCompile(`^[0-9]{1,4}$`)

func (p *plainMenu) menu(title string, text []string, options []option, _ int) (int, error) {
	cols, _ := windowSize()
	cols = max(20, cols-1)
	lines := []string{"", "== " + title + " =="}
	for _, part := range strings.Split(strings.Join(text, "\n"), "\n") {
		lines = append(lines, wrap(part, cols, "", "")...)
	}
	for n, o := range options {
		if o.head != "" {
			lines = append(lines, o.head)
		}
		lines = append(lines, wrap(o.line(n+1), cols, "", "   ")...)
		if o.detail != "" {
			lines = append(lines, wrap(o.detail, cols, "     ", "     ")...)
		}
	}
	fmt.Println(strings.Join(lines, "\n"))
	if len(options) == 0 {
		_, err := p.ask(textPlainRead)
		return -1, err
	}
	for {
		answer, err := p.ask(textPlainAsk)
		if err != nil {
			return -1, err
		}
		if menuNumber.MatchString(answer) {
			n, _ := strconv.Atoi(answer)
			if n == 0 {
				return -1, nil
			}
			if n <= len(options) && options[n-1].value != nil {
				return n - 1, nil
			}
		}
		fmt.Println(textBadNumber)
	}
}

// screen 是全屏菜单，显示在备用屏幕中。
type screen struct {
	color bool
	title string // 上一页的标题和滚动位置，重新显示同一页时沿用
	top   int
}

// openScreen 进入全屏。返回的函数在任何方式退出时复原终端，可以重复调用。
func openScreen() (*screen, func(), error) {
	restore, err := tty.Raw(0)
	if err != nil {
		return nil, nil, err
	}
	_, plain := os.LookupEnv("NO_COLOR")
	s := &screen{color: !plain}
	s.write("\x1b[?1049h\x1b[?25l")
	return s, sync.OnceFunc(func() {
		restore()
		s.write("\x1b[0m\x1b[?25h\x1b[?1049l")
	}), nil
}

func (s *screen) write(text string) { io.WriteString(os.Stdout, text) }

func (s *screen) draw(title string, lines []string, from, to int, footer string, cols, rows int) {
	var b strings.Builder
	for i := range rows {
		text, style := "", "0"
		switch {
		case i == 0:
			text, style = title, "1"
			if s.color {
				style = "1;36"
			}
		case i == rows-1:
			text = footer
		case i <= len(lines):
			text = lines[i-1]
			if i-1 >= from && i-1 < to {
				style = "7"
			}
		}
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K\x1b[%sm%s\x1b[0m", i+1, style, wrap(text, cols-1, "", "")[0])
	}
	s.write(b.String())
}

func (s *screen) busy(text string) {
	cols, rows := windowSize()
	s.draw(text, nil, 0, 0, "", cols, rows)
	s.title, s.top = "", 0
}

var escapes = map[string]string{"A": "up", "B": "down", "5~": "pgup", "6~": "pgdn", "H": "home", "1~": "home", "F": "end", "4~": "end"}

// key 读一个键。窗口大小与画面所用的不同时返回 resize。
func (s *screen) key(cols, rows int) (string, error) {
	for {
		ready, err := tty.Wait(200*time.Millisecond, []int{0}, nil)
		if err != nil {
			return "", errQuit
		}
		if ready.Read(0) {
			break
		}
		if c, r := windowSize(); c != cols || r != rows {
			return "resize", nil
		}
	}
	b, err := s.read()
	if err != nil {
		return "", err
	}
	switch b {
	case 0x1b:
		var seq []byte
		for len(seq) < 40 {
			if ready, err := tty.Wait(80*time.Millisecond, []int{0}, nil); err != nil || !ready.Read(0) {
				break
			}
			c, err := s.read()
			if err != nil {
				return "", err
			}
			seq = append(seq, c)
			if len(seq) == 1 && c != '[' && c != 'O' {
				return "", nil
			}
			if len(seq) > 1 && c >= 64 && c <= 126 {
				break
			}
		}
		if len(seq) == 0 {
			return "esc", nil
		}
		return escapes[string(seq[1:])], nil
	case 3:
		return "", errQuit
	case '\r', '\n':
		return "enter", nil
	case 0x7f, '\b':
		return "back", nil
	}
	if b >= 0x80 {
		return "", nil
	}
	return string(rune(b)), nil
}

func (s *screen) read() (byte, error) {
	var b [1]byte
	for {
		n, err := unix.Read(0, b[:])
		if err == unix.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return 0, errQuit
		}
		return b[0], nil
	}
}

func (s *screen) menu(title string, text []string, options []option, at int) (int, error) {
	top, fresh := 0, s.title != title // fresh 时不把视图拉回选中项
	if !fresh {
		top = s.top
	}
	typed, hint := "", ""
	flushInput() // 多按的键不带到这一页
	for {
		cols, rows := windowSize()
		if cols < minCols || rows < minRows {
			s.draw(textTooSmall, textTooSmallHelp, 0, 0, "", cols, rows)
			k, err := s.key(cols, rows)
			if err != nil || k == "esc" {
				return -1, err
			}
			continue
		}
		var lines []string
		type span struct{ start, focus, end int }
		var spans []span
		for _, part := range strings.Split(strings.Join(text, "\n"), "\n") {
			lines = append(lines, wrap(part, cols-1, "", "")...)
		}
		for n, o := range options {
			if o.head != "" {
				lines = append(lines, "", o.head)
			} else if n == 0 && len(lines) > 0 {
				lines = append(lines, "")
			}
			mark := "  "
			if n == at {
				mark = "› "
			}
			p := span{start: len(lines)}
			lines = append(lines, wrap(o.line(n+1), cols-1, mark, "     ")...)
			p.focus = len(lines)
			if o.detail != "" {
				lines = append(lines, wrap(o.detail, cols-1, "      ", "      ")...)
			}
			p.end = len(lines)
			spans = append(spans, p)
		}
		room, most := rows-2, max(0, len(lines)-rows+2)
		var on span
		if len(options) > 0 {
			on = spans[at]
		}
		reveal := func() int {
			if on.start < top || on.end-on.start > room {
				return on.start
			}
			return max(top, on.end-room)
		}
		if !fresh && len(options) > 0 && (on.start < top || on.start >= top+room) {
			top = reveal()
		}
		fresh = false
		top = max(0, min(top, most))
		s.title, s.top = title, top
		footer := hint
		if footer == "" && typed != "" {
			footer = sprintf(textFooterTyped, typed)
		} else if footer == "" {
			footer = textFooterRead
			if len(options) > 0 {
				footer = textFooterPick
			}
			if top < most {
				footer = sprintf(textFooterMore, most-top) + footer
			}
		}
		s.draw(title, lines[top:min(len(lines), top+room)], on.start-top, on.focus-top, footer, cols, rows)
		k, err := s.key(cols, rows)
		if err != nil {
			return -1, err
		}
		hint = ""
		if k == "esc" {
			return -1, nil
		}
		if c, r := windowSize(); c != cols || r != rows {
			continue // 窗口变了，用户看到的已不是这一页，先重新显示
		}
		if page, ok := map[string]int{"pgup": 1 - room, "pgdn": room - 1, "home": -len(lines), "end": len(lines)}[k]; ok {
			top, fresh = top+page, true
			continue
		}
		switch {
		case len(k) == 1 && k[0] >= '0' && k[0] <= '9' && len(options) > 0:
			if len(typed) < 3 {
				typed += k
			}
			if n, _ := strconv.Atoi(typed); n > 0 && n <= len(options) {
				at = n - 1
			}
		case k == "back":
			typed = typed[:max(0, len(typed)-1)]
		case k == "enter" && typed != "":
			n, _ := strconv.Atoi(typed)
			typed = ""
			if n == 0 {
				return -1, nil
			}
			if n <= len(options) && options[n-1].value != nil {
				return n - 1, nil
			}
			hint = textBadNumber
		case k == "enter" || k == " " || k == "up" || k == "down":
			typed = ""
			step := 1
			if k == "up" {
				step = -1
			}
			switch {
			case len(options) == 0:
				if k == "enter" {
					return -1, nil
				}
				top, fresh = top+step, true
			case on.start >= top+room && k != "up": // 先看完上面的说明，再到选项
				top, fresh = min(top+room-1, reveal()), true
			case k == "enter" || k == " ":
				if on.start < top {
					top = reveal()
				} else if options[at].value != nil {
					return at, nil
				} else {
					hint = textNotSelectable
				}
			case k == "up" && at == 0 || k == "down" && at == len(options)-1:
				top, fresh = top+step, true
			default:
				at += step
				if k == "up" && at == 0 && top > 0 {
					top = max(0, min(top, spans[0].start-2))
				}
			}
		}
	}
}

// flushInput 丢弃还没有读取的按键。
func flushInput() {
	for {
		ready, err := tty.Wait(0, []int{0}, nil)
		if err != nil || !ready.Read(0) {
			return
		}
		var b [256]byte
		if n, err := unix.Read(0, b[:]); n <= 0 || err != nil {
			return
		}
	}
}
