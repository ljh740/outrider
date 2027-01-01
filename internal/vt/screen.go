// Package vt 在内存中还原终端画面，供旁观时重新绘制。
//
// 它只取最终显示的字符和颜色。远端输出的控制序列在这里消化：认识的改变画面，
// 不认识或不完整的跳过，任何一个都不会原样交给用户的终端。行为以 tmux 为准。
// 不含回滚、鼠标和键盘协议。
package vt

import (
	"fmt"
	"strings"
	"unicode"

	"golang.org/x/text/width"
)

// 允许的最大尺寸。内存随尺寸增长，超出的按异常处理。
const (
	MaxCols = 1000
	MaxRows = 500
)

// 一个格子里基字符之后的组合字符最多保留的字节数。
const maxMarks = 32

type attr uint16

const (
	bold attr = 1 << iota
	dim
	italic
	underline
	blink
	reverse
	hidden
	strike
)

// color 为 0 时是默认色，否则高 8 位是种类，低 24 位是编号或 RGB。
type color uint32

const (
	indexed color = 1 << 24
	direct  color = 2 << 24
)

type style struct {
	fg, bg color
	attr   attr
}

// cell 是一个格子。宽字符占两格，右半格的 char 为 tail。
type cell struct {
	char  rune // 0 为空白
	marks string
	style style
}

const tail rune = -1

func (c cell) text() string {
	if c.char == 0 {
		return " "
	}
	return string(c.char) + c.marks
}

type cursor struct {
	x, y  int // x 等于列数时，下一个字符先换行
	style style
	sets  [2]bool // G0、G1 是否为制表符字符集
	shift int
	home  bool // 坐标相对滚动区
}

type grid [][]cell

// Screen 是一个终端画面。零值不可用，用 New 创建。
type Screen struct {
	cols, rows  int
	lines       grid
	cur, saved  cursor
	top, bottom int // 滚动区，含两端
	tabs        []bool
	wrap        bool
	insert      bool
	last        rune // 供 REP 重复

	other    grid // 备用屏幕启用时，保存主屏幕的内容
	otherCur cursor

	parser
}

// New 创建空白画面。尺寸超出范围时返回错误。
func New(cols, rows int) (*Screen, error) {
	if cols < 1 || rows < 1 || cols > MaxCols || rows > MaxRows {
		return nil, fmt.Errorf("screen size %dx%d out of range", cols, rows)
	}
	s := &Screen{cols: cols, rows: rows}
	s.reset()
	return s, nil
}

func (s *Screen) Size() (cols, rows int) { return s.cols, s.rows }

func (s *Screen) reset() {
	s.lines, s.other = newGrid(s.cols, s.rows), nil
	s.cur, s.saved = cursor{}, cursor{}
	s.top, s.bottom, s.wrap, s.insert, s.last = 0, s.rows-1, true, false, 0
	s.tabs = make([]bool, s.cols)
	for x := 8; x < s.cols; x += 8 {
		s.tabs[x] = true
	}
}

func newGrid(cols, rows int) grid {
	all := make([]cell, cols*rows)
	g := make(grid, rows)
	for y := range g {
		g[y] = all[y*cols : (y+1)*cols : (y+1)*cols]
	}
	return g
}

// Width 是字符在终端中占的格数。
func Width(r rune) int {
	switch {
	case r < 0x20 || r >= 0x7f && r < 0xa0:
		return 0
	case r < 0x300:
		return 1
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Zl, unicode.Zp):
		return 0
	}
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	}
	return 1
}

// blank 是清除后的格子，只保留当前背景色。
func (s *Screen) blank() cell { return cell{style: style{bg: s.cur.style.bg}} }

// split 保证 x 处不是宽字符的中间。改动 x 两侧之前调用。
func (s *Screen) split(y, x int) {
	if x > 0 && x < s.cols && s.lines[y][x].char == tail {
		s.lines[y][x].char, s.lines[y][x-1].char, s.lines[y][x-1].marks = 0, 0, ""
	}
}

func (s *Screen) clear(y, from, to int) {
	from, to = max(0, from), min(to, s.cols)
	if from >= to {
		return
	}
	s.split(y, from)
	s.split(y, to)
	for x := from; x < to; x++ {
		s.lines[y][x] = s.blank()
	}
}

// scroll 把 [top,bottom] 的内容上移 n 行，n 为负时下移。
func (s *Screen) scroll(top, bottom, n int) {
	size := bottom - top + 1
	n = max(-size, min(n, size))
	region := s.lines[top : bottom+1]
	moved := make(grid, size)
	for y := range region {
		moved[((y-n)%size+size)%size] = region[y]
	}
	copy(region, moved)
	for y := range region {
		if n > 0 && y >= size-n || n < 0 && y < -n {
			s.clear(top+y, 0, s.cols)
		}
	}
}

func (s *Screen) lineFeed() {
	switch {
	case s.cur.y == s.bottom:
		s.scroll(s.top, s.bottom, 1)
	case s.cur.y < s.rows-1:
		s.cur.y++
	}
}

func (s *Screen) reverseFeed() {
	switch {
	case s.cur.y == s.top:
		s.scroll(s.top, s.bottom, -1)
	case s.cur.y > 0:
		s.cur.y--
	}
}

// print 在光标处写入一个可见字符。
func (s *Screen) print(r rune) {
	if s.cur.sets[s.cur.shift] && r >= 0x5f && r <= 0x7e {
		r = lineDrawing[r-0x5f]
	}
	n := Width(r)
	if n == 0 || s.joined() {
		s.combine(r)
		return
	}
	if s.cur.x > s.cols-n {
		if !s.wrap || n > s.cols {
			if n > 1 {
				return
			}
			s.cur.x = s.cols - 1
		} else {
			s.cur.x = 0
			s.lineFeed()
		}
	}
	x, line := s.cur.x, s.lines[s.cur.y]
	if s.insert {
		s.shiftRight(n)
	}
	s.split(s.cur.y, x)
	s.split(s.cur.y, x+n)
	line[x] = cell{char: r, style: s.cur.style}
	if n == 2 {
		line[x+1] = cell{char: tail, style: s.cur.style}
	}
	s.cur.x += n
	s.last = r
}

// previous 是光标前的字符所在的格子，没有时为空。
func (s *Screen) previous() *cell {
	x := s.cur.x - 1
	if x > 0 && s.lines[s.cur.y][x].char == tail {
		x--
	}
	if x < 0 || s.lines[s.cur.y][x].char <= 0 {
		return nil
	}
	return &s.lines[s.cur.y][x]
}

const joiner = '\u200d'

// joined 判断前一个字符是否以零宽连接符结尾，下一个字符与它合成一个图形。
func (s *Screen) joined() bool {
	c := s.previous()
	return c != nil && strings.HasSuffix(c.marks, string(joiner))
}

func (s *Screen) combine(r rune) {
	// 双向控制等不可见字符不带到用户的终端，只保留组合所需的。
	if r != joiner && !unicode.Is(unicode.M, r) && !s.joined() {
		return
	}
	if c := s.previous(); c != nil && len(c.marks)+4 <= maxMarks {
		c.marks += string(r)
	}
}

// shiftRight 在光标处插入 n 个空格，右侧超出的丢弃。
func (s *Screen) shiftRight(n int) {
	x, line := min(s.cur.x, s.cols-1), s.lines[s.cur.y]
	n = min(n, s.cols-x)
	s.split(s.cur.y, x)
	s.split(s.cur.y, s.cols-n)
	copy(line[x+n:], line[x:s.cols-n])
	s.fill(line[x : x+n])
}

func (s *Screen) shiftLeft(n int) {
	x, line := min(s.cur.x, s.cols-1), s.lines[s.cur.y]
	n = min(n, s.cols-x)
	s.split(s.cur.y, x)
	s.split(s.cur.y, x+n)
	copy(line[x:], line[x+n:])
	s.fill(line[s.cols-n:])
}

func (s *Screen) fill(cells []cell) {
	for i := range cells {
		cells[i] = s.blank()
	}
}

// move 把光标移到绝对位置。启用原点模式时行号相对滚动区。
func (s *Screen) move(x, y int) {
	top, bottom := 0, s.rows-1
	if s.cur.home {
		top, bottom = s.top, s.bottom
		y += top
	}
	s.cur.x, s.cur.y = max(0, min(x, s.cols-1)), max(top, min(y, bottom))
}

// vertical 上下移动 n 行，从滚动区内出发时不越过边界。
func (s *Screen) vertical(n int) {
	s.cur.x = min(s.cur.x, s.cols-1)
	top, bottom := 0, s.rows-1
	if s.cur.y >= s.top {
		top = s.top
	}
	if s.cur.y <= s.bottom {
		bottom = s.bottom
	}
	s.cur.y = max(top, min(s.cur.y+n, bottom))
}

func (s *Screen) tab(n int) {
	for ; n > 0 && s.cur.x < s.cols-1; n-- {
		for s.cur.x++; s.cur.x < s.cols-1 && !s.tabs[s.cur.x]; s.cur.x++ {
		}
	}
	for ; n < 0 && s.cur.x > 0; n++ {
		for s.cur.x--; s.cur.x > 0 && !s.tabs[s.cur.x]; s.cur.x-- {
		}
	}
}

// alternate 切换备用屏幕。keep 表示同时保存或恢复光标。
func (s *Screen) alternate(on, keep bool) {
	if on == (s.other != nil) {
		return
	}
	if on {
		s.other, s.otherCur = s.lines, s.cur
		s.lines = newGrid(s.cols, s.rows)
		return
	}
	s.lines, s.other = s.other, nil
	if keep {
		s.cur = s.otherCur
	}
}

// Filled 是有内容的行数，即最后一行可见文字的行号加一。
func (s *Screen) Filled() int {
	for y := s.rows - 1; y >= 0; y-- {
		for _, c := range s.lines[y] {
			if c.char > 0 && c.char != ' ' {
				return y + 1
			}
		}
	}
	return 0
}

// Line 给出第 y 行从 from 起 width 格的内容。colored 时带颜色，开头重置样式。
// 边界切到宽字符中间时以空格代替。
func (s *Screen) Line(y, from, width int, colored bool) string {
	var b strings.Builder
	var now style
	end := min(from+width, s.cols)
	for x := from; x < end; x++ {
		c := s.lines[y][x]
		text := c.text()
		if c.char == tail {
			if x > from {
				continue
			}
			text = " "
		} else if x+1 == s.cols || s.lines[y][x+1].char != tail {
			if Width(c.char) == 2 { // 只剩半个，不能让后面的内容错位
				text = " "
			}
		} else if x+1 >= end {
			text = " "
		}
		if colored && (x == from || c.style != now) {
			now = c.style
			b.WriteString(now.sequence())
		}
		b.WriteString(text)
	}
	return b.String()
}

func (t style) sequence() string {
	var b strings.Builder
	b.WriteString("\x1b[0")
	for i, code := range [...]string{";1", ";2", ";3", ";4", "", ";7", ";8", ";9"} { // 不转发闪烁
		if t.attr&(1<<i) != 0 {
			b.WriteString(code)
		}
	}
	for i, c := range [...]color{t.fg, t.bg} {
		base, n := 30+10*i, int(c&0xffffff)
		switch c &^ 0xffffff {
		case indexed:
			switch {
			case n < 8:
				fmt.Fprintf(&b, ";%d", base+n)
			case n < 16:
				fmt.Fprintf(&b, ";%d", base+60+n-8)
			default:
				fmt.Fprintf(&b, ";%d;5;%d", base+8, n)
			}
		case direct:
			fmt.Fprintf(&b, ";%d;2;%d;%d;%d", base+8, n>>16, n>>8&255, n&255)
		}
	}
	b.WriteByte('m')
	return b.String()
}

var lineDrawing = []rune(" ◆▒␉␌␍␊°±␤␋┘┐┌└┼⎺⎻─⎼⎽├┤┴┬│≤≥π≠£·")
