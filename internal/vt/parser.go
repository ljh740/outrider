package vt

import "unicode/utf8"

type stage uint8

const (
	ground  stage = iota
	escape        // 刚收到 ESC
	control       // CSI 参数
	text          // OSC、DCS 等字符串，内容全部丢弃
	textEnd       // 字符串中的 ESC，可能是结束符
)

// 参数的个数和大小都有上限，再长的序列也不增加内存。
const (
	maxParams = 32
	maxValue  = 65535
)

type param struct {
	value int  // 省略时为 -1
	sub   bool // 由冒号接在前一个之后
}

type parser struct {
	stage   stage
	prefix  byte // CSI 后的 < = > ?
	middle  byte // 中间字节，多于一个时为 0xff
	params  []param
	partial []byte // 不完整的 UTF-8，最多 3 字节
}

// Write 处理一段输出，序列可以在任意位置断开。它总是处理全部内容，不会失败。
func (s *Screen) Write(data []byte) (int, error) {
	total := len(data)
	for len(data) > 0 {
		b := data[0]
		if s.stage == ground && b >= 0x80 || len(s.partial) > 0 {
			data = data[s.multibyte(data):]
			continue
		}
		data = data[1:]
		s.step(b)
	}
	return total, nil
}

// multibyte 取出一个多字节字符，返回用掉的字节数。
func (s *Screen) multibyte(data []byte) int {
	old := len(s.partial)
	var buf [utf8.UTFMax]byte
	n := copy(buf[:], s.partial)
	n += copy(buf[n:], data)
	if !utf8.FullRune(buf[:n]) {
		s.partial = append(s.partial, data[:n-old]...)
		return n - old
	}
	r, size := utf8.DecodeRune(buf[:n])
	s.partial = s.partial[:0]
	if r == utf8.RuneError && size <= 1 {
		// 不成字符的部分合起来占一格，后面的字节重新解析。
		for n > 1 && utf8.FullRune(buf[:n]) {
			n--
		}
		s.print(utf8.RuneError)
		return n - old
	}
	if r >= 0xa0 {
		s.print(r)
	}
	return size - old
}

func (s *Screen) step(b byte) {
	// 控制字符在序列中间也生效，ESC 总是开始新的序列。
	switch {
	case s.stage == text || s.stage == textEnd:
		switch {
		case b == 0x07 || b == 0x18 || b == 0x1a:
			s.stage = ground
		case b == 0x1b:
			s.stage = textEnd
		case s.stage == textEnd && b == '\\':
			s.stage = ground
		case s.stage == textEnd: // ESC 后不是结束符，说明字符串被新的序列打断
			s.stage = escape
			s.step(b)
		}
		return
	case b == 0x1b:
		s.begin(escape)
		return
	case b == 0x18 || b == 0x1a:
		s.stage = ground
		return
	case b < 0x20:
		s.c0(b)
		return
	case b == 0x7f:
		return
	case s.stage != ground && b >= 0x80: // 序列中不应出现，放弃它
		s.stage = ground
		return
	}
	switch s.stage {
	case ground:
		s.print(rune(b))
	case escape:
		switch {
		case b == '[' && s.middle == 0:
			s.begin(control)
		case s.middle == 0 && (b == ']' || b == 'P' || b == '_' || b == '^' || b == 'X' || b == 'k'):
			s.stage = text
		case b < 0x30:
			s.hold(b)
		default:
			s.stage = ground
			s.esc(b)
		}
	case control:
		switch {
		case b >= '0' && b <= '9':
			p := s.param()
			p.value = min(max(p.value, 0)*10+int(b-'0'), maxValue)
		case b == ';' || b == ':':
			s.param()
			if len(s.params) <= maxParams {
				s.params = append(s.params, param{-1, b == ':'})
			}
		case b >= '<' && b <= '?':
			if len(s.params) > 0 || s.prefix != 0 {
				b = 0xff
			}
			s.prefix = b
		case b < 0x30:
			s.hold(b)
		default:
			s.stage = ground
			s.csi(b)
		}
	}
}

func (s *Screen) begin(next stage) {
	s.stage, s.prefix, s.middle, s.params, s.partial = next, 0, 0, s.params[:0], s.partial[:0]
}

func (s *Screen) hold(b byte) {
	if s.middle != 0 {
		b = 0xff
	}
	s.middle = b
}

// param 返回正在读取的参数。
func (s *Screen) param() *param {
	if len(s.params) == 0 {
		s.params = append(s.params, param{value: -1})
	}
	return &s.params[len(s.params)-1]
}

// arg 是第 i 个参数，省略或为 0 时取 least。
func (s *Screen) arg(i, least int) int {
	if i >= len(s.params) {
		return least
	}
	return max(s.params[i].value, least)
}

func (s *Screen) c0(b byte) {
	switch b {
	case '\b':
		s.cur.x = max(0, s.cur.x-1)
	case '\t':
		s.tab(1)
	case '\n', '\v', '\f':
		s.lineFeed()
	case '\r':
		s.cur.x = 0
	case 0x0e, 0x0f:
		s.cur.shift = int(0x0f - b)
	}
}

func (s *Screen) esc(b byte) {
	switch s.middle {
	case '(', ')':
		s.cur.sets[s.middle-'('] = b == '0'
		return
	case '#':
		if b == '8' {
			for _, line := range s.lines {
				for x := range line {
					line[x] = cell{char: 'E'}
				}
			}
			s.top, s.bottom = 0, s.rows-1
			s.move(0, 0)
		}
		return
	case 0:
	default:
		return
	}
	switch b {
	case '7':
		s.saved = s.cur
	case '8':
		s.restore()
	case 'D':
		s.lineFeed()
	case 'E':
		s.cur.x = 0
		s.lineFeed()
	case 'H':
		s.tabs[min(s.cur.x, s.cols-1)] = true
	case 'M':
		s.reverseFeed()
	case 'c':
		s.reset()
	}
}

func (s *Screen) restore() {
	s.cur = s.saved
	s.cur.x, s.cur.y = min(s.cur.x, s.cols-1), min(s.cur.y, s.rows-1)
}

func (s *Screen) csi(b byte) {
	if s.middle != 0 {
		if s.middle == '!' && b == 'p' { // 软复位，不清屏
			s.cur.style, s.cur.home, s.cur.sets, s.cur.shift = style{}, false, [2]bool{}, 0
			s.top, s.bottom, s.wrap, s.insert, s.saved = 0, s.rows-1, true, false, cursor{}
		}
		return
	}
	if s.prefix == '?' && (b == 'h' || b == 'l') {
		for _, p := range s.params {
			s.private(p.value, b == 'h')
		}
		return
	}
	if s.prefix != 0 {
		return // 键盘协议、查询等，与画面无关
	}
	n := s.arg(0, 1)
	y := s.cur.y
	inside := y >= s.top && y <= s.bottom
	switch b {
	case '@':
		s.shiftRight(n)
	case 'A':
		s.vertical(-n)
	case 'B', 'e':
		s.vertical(n)
	case 'C', 'a':
		s.cur.x = max(s.cur.x, min(s.cur.x+n, s.cols-1))
	case 'D':
		s.cur.x = max(0, s.cur.x-n)
	case 'E', 'F':
		if b == 'F' {
			n = -n
		}
		s.vertical(n)
		s.cur.x = 0
	case 'G', '`':
		s.cur.x = min(n, s.cols) - 1
	case 'H', 'f':
		s.move(s.arg(1, 1)-1, n-1)
	case 'I':
		s.tab(n)
	case 'Z':
		s.tab(-n)
	case 'J':
		switch s.arg(0, 0) {
		case 0:
			s.clear(y, s.cur.x, s.cols)
			s.erase(y+1, s.rows)
		case 1:
			s.erase(0, y)
			s.clear(y, 0, s.cur.x+1)
		case 2:
			s.erase(0, s.rows)
		}
	case 'K':
		switch s.arg(0, 0) {
		case 0:
			s.clear(y, s.cur.x, s.cols)
		case 1:
			s.clear(y, 0, s.cur.x+1)
		case 2:
			s.clear(y, 0, s.cols)
		}
	case 'L':
		if inside {
			s.scroll(y, s.bottom, -n)
		}
	case 'M':
		if inside {
			s.scroll(y, s.bottom, n)
		}
	case 'P':
		s.shiftLeft(n)
	case 'S':
		s.scroll(s.top, s.bottom, n)
	case 'T':
		if len(s.params) < 2 { // 参数更多时是鼠标跟踪
			s.scroll(s.top, s.bottom, -n)
		}
	case 'X':
		s.clear(y, min(s.cur.x, s.cols-1), s.cur.x+n)
	case 'b':
		if s.last != 0 {
			for range min(n, s.cols) { // 更多也只是在重复同一行
				s.print(s.last)
			}
		}
	case 'd':
		x := s.cur.x
		s.move(x, n-1)
	case 'g':
		switch s.arg(0, 0) {
		case 0:
			s.tabs[min(s.cur.x, s.cols-1)] = false
		case 3:
			clear(s.tabs)
		}
	case 'h', 'l':
		for _, p := range s.params {
			if p.value == 4 {
				s.insert = b == 'h'
			}
		}
	case 'm':
		s.sgr()
	case 'r':
		top, bottom := n-1, s.arg(1, 0)
		if bottom == 0 || bottom > s.rows {
			bottom = s.rows
		}
		if top < bottom-1 {
			s.top, s.bottom = top, bottom-1
			s.move(0, 0)
		}
	case 's':
		s.saved = s.cur
	case 'u':
		s.restore()
	}
}

func (s *Screen) erase(from, to int) {
	for y := from; y < to; y++ {
		s.clear(y, 0, s.cols)
	}
}

func (s *Screen) private(mode int, on bool) {
	switch mode {
	case 6:
		s.cur.home = on
		s.move(0, 0)
	case 7:
		s.wrap = on
	case 47, 1047:
		s.alternate(on, false)
	case 1048:
		if on {
			s.saved = s.cur
		} else {
			s.restore()
		}
	case 1049:
		s.alternate(on, true)
	}
}

func (s *Screen) sgr() {
	if len(s.params) == 0 {
		s.cur.style = style{}
		return
	}
	t := &s.cur.style
	for i := 0; i < len(s.params); {
		// 冒号连接的是同一项的细节，整组一起取出。
		end := i + 1
		for end < len(s.params) && s.params[end].sub {
			end++
		}
		group, n := s.params[i:end], max(s.params[i].value, 0)
		switch {
		case n == 38 || n == 48 || n == 58:
			var c color
			var valid bool
			if len(group) > 1 {
				c, valid = pick(group[1:], true)
			} else {
				rest := s.params[end:]
				c, valid = pick(rest, false)
				if len(rest) > 0 {
					end += map[int]int{5: 2, 2: 4}[rest[0].value]
				}
			}
			if valid && n == 38 {
				t.fg = c
			} else if valid && n == 48 {
				t.bg = c
			}
		case n == 0:
			*t = style{}
		case n == 4 && len(group) > 1 && group[1].value == 0:
			t.attr &^= underline
		case n >= 1 && n <= 9:
			t.attr |= [...]attr{bold, dim, italic, underline, blink, blink, reverse, hidden, strike}[n-1]
		case n == 21:
			t.attr |= underline
		case n == 22:
			t.attr &^= bold | dim
		case n >= 23 && n <= 29 && n != 26:
			t.attr &^= [...]attr{italic, underline, blink, 0, reverse, hidden, strike}[n-23]
		case n >= 30 && n <= 37:
			t.fg = indexed | color(n-30)
		case n == 39:
			t.fg = 0
		case n >= 40 && n <= 47:
			t.bg = indexed | color(n-40)
		case n == 49:
			t.bg = 0
		case n >= 90 && n <= 97:
			t.fg = indexed | color(n-90+8)
		case n >= 100 && n <= 107:
			t.bg = indexed | color(n-100+8)
		}
		i = min(end, len(s.params))
	}
}

// pick 解析 38、48 之后的颜色。冒号写法在 RGB 前可能多一个色彩空间。
func pick(rest []param, colon bool) (color, bool) {
	if len(rest) == 0 {
		return 0, false
	}
	v := rest[1:]
	switch rest[0].value {
	case 5:
		if len(v) > 0 && v[0].value <= 255 {
			return indexed | color(max(v[0].value, 0)), true
		}
	case 2:
		if colon && len(v) > 3 {
			v = v[1:]
		}
		if len(v) < 3 {
			return 0, false
		}
		var rgb color
		for _, p := range v[:3] {
			if p.value > 255 {
				return 0, false
			}
			rgb = rgb<<8 | color(max(p.value, 0))
		}
		return direct | rgb, true
	}
	return 0, false
}
