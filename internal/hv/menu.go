package hv

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"

	"github.com/ljh740/outrider/internal/tty"
	"github.com/ljh740/outrider/internal/vt"
)

// 界面只输出过滤后的文字和自己生成的颜色，绝不转发来自远端的控制序列。

// printable 把不可见字符换成空格。
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, strings.ToValidUTF8(s, "\ufffd"))
}

// clip 取出从第 from 格起 width 格能放下的内容。
func clip(text string, from, width int) string {
	var b strings.Builder
	at := 0
	for _, r := range norm.NFC.String(printable(text)) {
		n := vt.Width(r)
		if at+n > from+width {
			break
		}
		if at >= from && (n > 0 || b.Len() > 0) {
			b.WriteRune(r)
		} else if at < from && at+n > from {
			b.WriteByte(' ')
		}
		at += n
	}
	return b.String()
}

// fit 在放不下时以省略号结尾。
func fit(text string, width int) string {
	text = clean(text)
	used := 0
	for i, r := range text {
		if used += vt.Width(r); used >= width {
			return text[:i] + "…"
		}
	}
	return text
}

func windowSize() (cols, rows int) {
	w := tty.Usable(tty.Winsize(1))
	return int(w.Col), int(w.Row)
}

// interactive 判断输入输出是否都是终端。
func interactive() bool { return tty.Is(0) && tty.Is(1) }

func isDumb() bool { t := os.Getenv("TERM"); return t == "" || t == "dumb" }

func plain() bool { _, set := os.LookupEnv("NO_COLOR"); return set }

// full 进入全屏界面，返回复原的方法。
func full() (func(), error) {
	restore, err := tty.Raw(0)
	if err != nil {
		return nil, err
	}
	fmt.Print("\x1b[?1049h\x1b[?25l\x1b[?1000h\x1b[?1006h")
	return func() {
		restore()
		fmt.Print("\x1b[?1006l\x1b[?1000l\x1b[?25h\x1b[0m\x1b[?1049l")
	}, nil
}

// draw 重画整屏。focus 是反白的行，styled 为真时第 1 行以后到倒数第 2 行之前已带颜色。
func draw(lines []string, focus int, styled bool) {
	cols, rows := windowSize()
	var b strings.Builder
	b.WriteString("\x1b[H")
	for i := range rows {
		text := ""
		body := styled && i > 0 && i < len(lines)-1
		if body {
			text = lines[i]
		} else if i < len(lines) {
			text = clip(lines[i], 0, cols-1)
		}
		style := "0"
		if i == focus {
			style = "7"
		} else if i == 0 && !plain() {
			style = "1;36"
		}
		if !styled && !plain() && i >= 2 {
			text = strings.Replace(text, textConnected, "\x1b[32m"+textConnected+"\x1b[0;"+style+"m", 1)
		}
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K\x1b[%sm%s\x1b[0m", i+1, style, text)
	}
	os.Stdout.WriteString(b.String())
}

// key 是一次按键。文字键的 name 是字符本身，特殊键用名称，无法识别的为空。
type key struct {
	name string
	row  int // 鼠标点击的行，从 1 开始
}

// readByte 限时读取一个字节，超时返回假。
func (a *app) readByte(limit time.Duration) (byte, bool, error) {
	for {
		r, err := a.wait(limit, []int{0})
		if err != nil || !r.Read(0) {
			return 0, false, err
		}
		var b [1]byte
		n, err := unix.Read(0, b[:])
		if err == unix.EINTR || err == unix.EAGAIN {
			continue
		}
		if err != nil || n == 0 {
			return 0, false, errEnd
		}
		return b[0], true, nil
	}
}

var (
	mouseRE = regexp.MustCompile(`^\x1b\[<(\d+);\d+;(\d+)M$`)
	special = map[string]string{"A": "up", "B": "down", "C": "right", "D": "left", "5~": "pgup", "6~": "pgdn", "F": "end"}
)

func (a *app) readKey() (key, error) {
	first, _, err := a.readByte(-1)
	if err != nil {
		return key{}, err
	}
	seq := []byte{first}
	if first != 0x1b {
		for !utf8.FullRune(seq) {
			b, ok, err := a.readByte(100 * time.Millisecond)
			if err != nil || !ok {
				return key{}, err
			}
			seq = append(seq, b)
		}
		if r, _ := utf8.DecodeRune(seq); r == utf8.RuneError {
			return key{}, nil
		}
		return key{name: string(seq)}, nil
	}
	for len(seq) < 40 {
		b, ok, err := a.readByte(80 * time.Millisecond)
		if err != nil {
			return key{}, err
		}
		if !ok {
			break
		}
		seq = append(seq, b)
		if len(seq) == 2 && b != '[' && b != 'O' {
			return key{}, nil
		}
		if len(seq) > 2 && b >= 64 && b <= 126 {
			break
		}
	}
	if len(seq) == 1 {
		return key{name: "esc"}, nil
	}
	if m := mouseRE.FindSubmatch(seq); m != nil {
		switch string(m[1]) {
		case "0":
			row, _ := strconv.Atoi(string(m[2]))
			return key{row: row}, nil
		case "64":
			return key{name: "up"}, nil
		case "65":
			return key{name: "down"}, nil
		}
		return key{}, nil
	}
	return key{name: special[string(seq[2:])]}, nil
}

// option 是菜单中的一项，选中时返回 value。
type option struct {
	label string
	value any
}

// action 是菜单的附加操作，选中时返回自身。
type action string

const (
	actionManual  action = "a"
	actionRefresh action = "r"
)

// changed 表示菜单停留期间本机映射发生了变化。
type changed struct{}

type menu struct {
	title   string
	note    string
	options []option
	action  action
	watch   func() bool // 内容过期时返回真，约每秒检查一次
}

// choose 显示菜单，返回所选项的 value。返回上一级时为空。
func (a *app) choose(m menu) (any, error) {
	if tty.Is(0) && !isDumb() {
		return a.fullMenu(m)
	}
	return a.numberedMenu(m)
}

// numberedMenu 用编号和回车选择，按窗口高度分页。用于不支持全屏界面的终端。
func (a *app) numberedMenu(m menu) (any, error) {
	note := m.note
	for page := 0; ; {
		cols, rows := windowSize()
		limit := max(1, rows-8)
		pages := max(1, (len(m.options)+limit-1)/limit)
		page = min(page, pages-1)
		items := m.options[page*limit : min((page+1)*limit, len(m.options))]
		lines := []string{"", fit(m.title, cols-1)}
		if note != "" {
			lines = append(lines, fit(note, cols-1))
		}
		lines = append(lines, "")
		for i, o := range items {
			lines = append(lines, fmt.Sprintf("%2d  %s", i+1, fit(o.label, cols-5)))
		}
		if len(items) == 0 {
			lines = append(lines, textNoOptions)
		}
		lines = append(lines, "")
		if pages > 1 {
			lines = append(lines, fmt.Sprintf(textPages, page+1, pages))
		}
		help := textNumberHelp
		switch m.action {
		case actionManual:
			help = textNumberManual + help
		case actionRefresh:
			help = textNumberRefresh + help
		}
		fmt.Println(strings.Join(append(lines, help), "\n"))
		value, err := a.line(textChoose)
		if err != nil {
			return nil, err
		}
		value = strings.ToLower(value)
		n, err := strconv.Atoi(value)
		switch {
		case value == "q":
			return nil, errQuit
		case value == "0":
			return nil, nil
		case m.action != "" && value == string(m.action):
			return m.action, nil
		case pages > 1 && value == "n":
			page = (page + 1) % pages
		case pages > 1 && value == "p":
			page = (page + pages - 1) % pages
		case err == nil && n >= 1 && n <= len(items):
			return items[n-1].value, nil
		default:
			note = textBadNumber
		}
	}
}

// matches 判断 query 的字符是否依次出现在 label 中。
func matches(label, query string) bool {
	rest := strings.ToLower(label)
	for _, r := range strings.ToLower(query) {
		_, after, ok := strings.Cut(rest, string(r))
		if !ok {
			return false
		}
		rest = after
	}
	return true
}

func (a *app) fullMenu(m menu) (any, error) {
	restore, err := full()
	if err != nil {
		return nil, err
	}
	defer restore()
	check := time.Now().Add(time.Second)
	query, index, top := "", 0, 0
	for {
		cols, rows := windowSize()
		limit := max(1, rows-5)
		number, err := strconv.Atoi(query)
		numbered := err == nil && number >= 0
		items := m.options
		if numbered {
			index = number - 1
		} else {
			items = nil
			for _, o := range m.options {
				if matches(o.label, query) {
					items = append(items, o)
				}
			}
		}
		index = max(0, min(index, len(items)-1))
		top = max(0, min(top, index, len(items)-limit), index-limit+1)
		visible := items[top:min(top+limit, len(items))]
		note := m.note
		if note == "" {
			note = textMenuHelp
		}
		lines := []string{m.title, fmt.Sprintf(textSearch, query, len(items)), note}
		for i, o := range visible {
			mark := " "
			if top+i == index {
				mark = "›"
			}
			lines = append(lines, fmt.Sprintf("%s %2d  %s", mark, top+i+1, o.label))
		}
		focus := 3 + index - top
		if len(items) == 0 {
			lines, focus = append(lines, textNoMatch), -1
		}
		draw(append(lines, map[action]string{"": textFullBack, actionManual: textFullManual, actionRefresh: textFullRefresh}[m.action]), focus, false)
		for {
			r, err := a.wait(200*time.Millisecond, []int{0})
			if err != nil {
				return nil, err
			}
			if w, h := windowSize(); w != cols || h != rows || r.Read(0) {
				break
			}
			if m.watch != nil && time.Now().After(check) {
				if m.watch() {
					return changed{}, nil
				}
				check = time.Now().Add(time.Second)
			}
		}
		if w, h := windowSize(); w != cols || h != rows {
			continue
		}
		k, err := a.readKey()
		if err != nil {
			return nil, err
		}
		if k.row > 0 {
			if i := k.row - 4; i >= 0 && i < len(visible) {
				return visible[i].value, nil
			}
			continue
		}
		switch k.name {
		case "":
		case "\x03":
			return nil, errQuit
		case "esc":
			return nil, nil
		case "\x01", "\x12":
			if want := map[string]action{"\x01": actionManual, "\x12": actionRefresh}[k.name]; m.action == want {
				return m.action, nil
			}
		case "\r", "\n":
			if numbered && number == 0 {
				return nil, nil
			}
			if len(items) > 0 && (!numbered || number <= len(items)) {
				return items[index].value, nil
			}
		case "up", "down", "pgup", "pgdn":
			if numbered {
				query = ""
			}
			index += map[string]int{"up": -1, "down": 1, "pgup": -limit, "pgdn": limit}[k.name]
		case "\x7f", "\b":
			if query != "" {
				_, size := utf8.DecodeLastRuneInString(query)
				query = query[:len(query)-size]
			}
			index, top = 0, 0
		case "\x15":
			query, index, top = "", 0, 0
		default:
			if r, size := utf8.DecodeRuneInString(k.name); size == len(k.name) && unicode.IsPrint(r) && utf8.RuneCountInString(query) < 80 {
				query += k.name
				index, top = 0, 0
			}
		}
	}
}
