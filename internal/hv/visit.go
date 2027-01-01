package hv

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/ljh740/outrider/internal/tty"
	"github.com/ljh740/outrider/internal/vt"
)

// networkError 是可以自动重连的中断。
type networkError struct{ error }

var (
	errNetwork = networkError{errors.New(textNetwork)}
	errIdle    = errors.New("idle in background") // 后台空闲到期，不是故障
)

// 身份核对通过后才输出就绪标记，其后是终端内容。标记中带有远端的尺寸。
var readyRE = regexp.MustCompile(`\x1eHV/1;(\d+);(\d+)\x1f`)

const (
	maxBanner  = 64 << 10 // 就绪之前最多接收的输出
	maxEvents  = 4 << 20  // 一条事件的上限
	maxReplay  = 1 << 20
	detachKey  = 0x1c // Ctrl+\，也是 hc attach 自己的脱离键
	verifyWait = 20 * time.Second
)

// openStream 准备接入命令。经 HC 连接时由自身的子进程核对后接入，经 SSH 时由远端脚本完成，两者的协议相同。
func (a *app) openStream(host, origin string, r row, mode string, l *link, kind string) (*exec.Cmd, error) {
	if l != nil {
		data, err := json.Marshal(l)
		return exec.Command(a.self, "_stream", origin, string(data), kind, r.Address, r.Token, mode), err
	}
	return a.ssh(host, mode == "interact", coreScript+visitScript, r.Address, r.Token, mode), nil
}

// attach 接入一个终端，直到脱离或断开。wantMenu 表示用户按 ~? 打开了本机菜单。
func (a *app) attach(host, origin string, r row, observe bool, act *activity) (wantMenu bool, err error) {
	t, known, err := a.target(host)
	if err != nil {
		return false, err
	}
	run := func(l *link) error {
		mode := "interact"
		if observe {
			mode = "observe"
		}
		c, err := a.openStream(host, origin, r, mode, l, t.Kind)
		if err != nil {
			return err
		}
		if observe {
			return a.observe(c, r.Address, act)
		}
		wantMenu, err = a.interact(c, act)
		return err
	}
	if r.ViaHC == "" && !known {
		return wantMenu, run(nil)
	}
	if !known || t.CoreID != r.ViaHC {
		return false, errors.New(textConfigChanged)
	}
	err = a.with(host, t, origin, nil, func(l link) error { return run(&l) })
	return wantMenu, err
}

// serveStream 是隐藏子命令 _stream：在本机核对后接入 HC 连接上的终端。
func (a *app) serveStream(args []string) error {
	origin, kind, address, token, mode := args[0], args[2], args[3], args[4], args[5]
	var l link
	if err := json.Unmarshal([]byte(args[1]), &l); err != nil {
		return err
	}
	r, err := a.verify(origin, l, kind, address, token)
	if err != nil {
		return err
	}
	target := l.Name + "/" + address
	binary, err := exec.LookPath("hc")
	if err != nil {
		return err
	}
	fmt.Printf("\x1eHV/1;%d;%d\x1f", r.Cols, r.Rows)
	if mode == "interact" {
		signal.Reset()
		return syscall.Exec(binary, []string{"hc", "attach", target}, os.Environ())
	}
	// 与远端脚本相同：画面走标准输出，尺寸变化走标准错误，标准输入结束时停止。
	events := exec.Command(binary, "events", "--terminal", target, "--json")
	events.Stdout = os.Stderr
	screen := exec.Command(binary, "attach", "--observe", target)
	screen.Stdout = os.Stdout
	tracker, err := start(events)
	if err != nil {
		return err
	}
	defer tracker.stop(0, time.Second)
	viewer, err := start(screen)
	if err != nil {
		return err
	}
	defer viewer.stop(0, time.Second)
	closed := make(chan struct{})
	go func() { io.Copy(io.Discard, os.Stdin); close(closed) }()
	lost := tracker.done
	for {
		select {
		case <-viewer.done:
			return status(viewer.Cmd, nil)
		case <-closed:
			return nil
		case <-a.context().Done():
			return a.stopped()
		case <-lost:
			fmt.Fprintln(os.Stderr, "HV/1 lost")
			lost = nil
		}
	}
}

// keyboard 在本机识别脱离键，不为此向远端程序发送任何内容。
type keyboard struct {
	done, menu   bool
	tilde, paste bool
	escape       []byte
}

// feed 返回应当发给远端的按键。~. 脱离，~? 打开菜单，~~ 输入一个 ~。
func (k *keyboard) feed(data []byte) (out []byte) {
	for _, c := range data {
		if c == detachKey {
			k.done = true
			return
		}
		if k.tilde {
			k.tilde = false
			if c == '.' || c == '?' {
				k.done, k.menu = true, c == '?'
				return
			}
			out = append(out, '~')
			if c == '~' {
				continue
			}
		}
		// 方向键、功能键和括号粘贴协议中的 ~ 必须立即透传。
		switch {
		case c == 0x1b:
			k.escape = []byte{c}
		case len(k.escape) > 0:
			k.escape = append(k.escape, c)
			switch string(k.escape) {
			case "\x1b[200~":
				k.paste = true
			case "\x1b[201~":
				k.paste = false
			}
			if string(k.escape) != "\x1b[" && (c >= 64 && c <= 126 || len(k.escape) > 24) {
				k.escape = nil
			}
		case !k.paste && c == '~':
			k.tilde = true
			continue
		}
		out = append(out, c)
	}
	return
}

// read 读取一段数据，暂时没有数据时为空。对方关闭时返回 io.EOF。
func read(fd int, buf []byte) ([]byte, error) {
	n, err := unix.Read(fd, buf)
	switch {
	case err == unix.EINTR || err == unix.EAGAIN:
		return nil, nil
	case err == unix.EIO || err == nil && n == 0: // 伪终端的另一端全部关闭时为 EIO
		return nil, io.EOF
	case err != nil:
		return nil, err
	}
	return buf[:n], nil
}

// interact 在伪终端中运行 c，把它与当前终端相连。
func (a *app) interact(c *exec.Cmd, act *activity) (wantMenu bool, err error) {
	master, slave, err := pty.Open()
	if err != nil {
		return false, err
	}
	defer master.Close()
	fd := int(master.Fd())
	unix.SetNonblock(fd, true)
	tty.Resize(fd, tty.Usable(tty.Winsize(0)))
	_, err = tty.Raw(int(slave.Fd()))
	if err != nil {
		slave.Close()
		return false, err
	}
	restore, err := tty.Raw(0)
	if err != nil {
		slave.Close()
		return false, err
	}
	c.Stdin, c.Stdout, c.Stderr = slave, slave, slave
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	p, err := start(c)
	slave.Close()
	if err != nil {
		restore()
		return false, err
	}
	defer func() {
		restore()
		p.stop(0, 2*time.Second)
	}()
	return a.relay(p, fd, act)
}

func (a *app) relay(p *child, master int, act *activity) (wantMenu bool, err error) {
	keys := &keyboard{}
	size := tty.Winsize(master)
	deadline := time.Now().Add(verifyWait)
	var banner, queue []byte
	ready := false
	buf := make([]byte, 64<<10)
	for {
		if !ready && time.Now().After(deadline) {
			return false, errors.New(textVerifyTimeout)
		}
		if keys.done && time.Now().After(deadline) {
			return keys.menu, nil
		}
		input := -1
		if !keys.done && len(queue) < 64<<10 {
			input = 0
		}
		output := -1
		if len(queue) > 0 {
			output = master
		}
		r, err := a.wait(200*time.Millisecond, []int{master, input}, output)
		if err != nil {
			return false, err
		}
		typed := r.Read(0)
		if err := act.tick(typed); err != nil {
			return false, err
		}
		if typed {
			data, err := read(0, buf)
			if err != nil {
				return false, nil
			}
			out := keys.feed(data)
			switch {
			case !ready:
				// 核验期间只接受取消，不把提前敲入的内容排队送给远端。
				if keys.done || bytes.IndexByte(data, 3) >= 0 {
					return false, errors.New(textCancelled)
				}
			default:
				queue = append(queue, out...)
				if keys.done {
					// 只发送 hc attach 自己的脱离键。超时也只结束自己启动的连接。
					queue = append(queue, detachKey)
					deadline = time.Now().Add(2 * time.Second)
				}
			}
		}
		if r.Read(master) {
			data, err := read(master, buf)
			if err != nil {
				break
			}
			if !ready {
				banner = append(banner, data...)
				m := readyRE.FindIndex(banner)
				if m == nil {
					if len(banner) > maxBanner {
						return false, errors.New(textBanner)
					}
					continue
				}
				ready, data, keys = true, banner[m[1]:], &keyboard{}
				act.ready()
			}
			os.Stdout.Write(data)
		}
		if len(queue) > 0 && r.Write(master) {
			if n, err := unix.Write(master, queue); err == nil {
				queue = queue[n:]
			}
		}
		// 窗口暂时隐藏时尺寸为零，保留最后一次有效的。
		if now := tty.Winsize(0); now.Col > 0 && now.Row > 0 && now != size {
			size = now
			tty.Resize(master, size)
		}
	}
	if keys.done {
		return keys.menu, nil
	}
	if !p.wait(2 * time.Second) {
		return false, errors.New(textStuck)
	}
	return false, ended(p, ready, string(banner))
}

// ended 说明连接为什么结束。就绪之前的退出码 255 也可能来自认证或主机密钥错误，不能一律重连。
func ended(p *child, ready bool, output string) error {
	reason := clean(output)
	code := p.ProcessState.ExitCode()
	if code == 255 {
		transient := ready
		for _, text := range []string{"connection reset by peer", "connection timed out", "broken pipe"} {
			transient = transient || strings.Contains(strings.ToLower(reason), text)
		}
		if transient {
			return errNetwork
		}
	}
	switch {
	case !ready && reason != "":
		return explain(errors.New(reason))
	case !ready:
		return errors.New(textEndedEarly)
	case code != 0:
		return errors.New(textEnded)
	}
	return nil
}

// picture 是旁观的画面。
type picture struct {
	address string
	canvas  *vt.Screen
	replay  []byte // 最近一次清屏以来的输出
	x, y    int
	follow  bool
	lost    bool // 不再知道远端尺寸的变化
}

var clearScreen = []byte("\x1b[2J")

func (v *picture) resize(cols, rows int) error {
	if v.canvas != nil {
		if c, r := v.canvas.Size(); c == cols && r == rows {
			return nil
		}
	}
	canvas, err := vt.New(cols, rows)
	if err != nil {
		return errors.New(textBadSize)
	}
	v.canvas = canvas
	// 远端尺寸变化后 hc 会清屏重画，但画面和尺寸各走一路，先后不定。
	// 重画已经收到时，从清屏处重放。还没收到时，稍后的清屏会盖掉这里的内容。
	canvas.Write(v.replay)
	return nil
}

func (v *picture) write(data []byte) {
	v.canvas.Write(data)
	v.replay = append(v.replay, data...)
	if i := bytes.LastIndex(v.replay, clearScreen); i > 0 {
		v.replay = append([]byte(nil), v.replay[i:]...)
	}
	if len(v.replay) > maxReplay {
		v.replay = nil // 很久没有清屏，说明尺寸也没有变化
	}
}

// render 按键移动后重画。默认跟随最后一行文字，大窗口的空白部分不追。
func (v *picture) render(name string) {
	w, h := windowSize()
	width, height := max(1, w-1), max(1, h-2)
	cols, rows := v.canvas.Size()
	last := max(0, rows-height)
	if k, ok := map[string]string{"h": "left", "j": "down", "k": "up", "l": "right", "G": "end"}[name]; ok {
		name = k
	}
	switch name {
	case "up", "down", "pgup", "pgdn":
		v.y += map[string]int{"up": -1, "down": 1, "pgup": -height, "pgdn": height}[name]
		v.follow = v.y >= last
	case "end":
		v.follow = true
	case "left":
		v.x -= max(1, width/2)
	case "right":
		v.x += max(1, width/2)
	}
	v.x = max(0, min(v.x, cols-width))
	if v.follow {
		v.y = min(last, max(0, v.canvas.Filled()-height))
	}
	v.y = max(0, min(v.y, last))
	lines := []string{fmt.Sprintf(textObserving, v.address, v.y+1, rows, v.x+1, cols)}
	for y := v.y; y < min(v.y+height, rows); y++ {
		lines = append(lines, v.canvas.Line(y, v.x, width, !plain()))
	}
	help := textObserveHelp
	if v.lost {
		help = textSizeLost
	}
	draw(append(lines, help), -1, true)
}

// observe 运行 c，在本机重画它的画面。不发送任何按键。
func (a *app) observe(c *exec.Cmd, address string, act *activity) error {
	stdin, err := c.StdinPipe() // 关闭它，远端的进程随之结束
	if err != nil {
		return err
	}
	defer stdin.Close()
	stdout, out, err := os.Pipe()
	if err != nil {
		return err
	}
	defer stdout.Close()
	stderr, errs, err := os.Pipe()
	if err != nil {
		out.Close()
		return err
	}
	defer stderr.Close()
	c.Stdout, c.Stderr = out, errs
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	restore, err := full()
	if err != nil {
		out.Close()
		errs.Close()
		return err
	}
	defer restore()
	p, err := start(c)
	out.Close()
	errs.Close()
	if err != nil {
		return err
	}
	defer func() {
		stdin.Close()
		p.stop(time.Second, 2*time.Second)
	}()
	return a.watch(p, int(stdout.Fd()), int(stderr.Fd()), address, act)
}

func (a *app) watch(p *child, frames, events int, address string, act *activity) error {
	v := &picture{address: address, follow: true}
	deadline := time.Now().Add(verifyWait)
	var banner, pending []byte
	var notes strings.Builder // 就绪之前的错误输出，用来说明原因
	buf := make([]byte, 64<<10)
	w, h := 0, 0
	for {
		r, err := a.wait(200*time.Millisecond, []int{0, frames, events})
		if err != nil {
			return err
		}
		if err := act.tick(r.Read(0)); err != nil {
			return err
		}
		pressed := ""
		if r.Read(0) {
			k, err := a.readKey()
			if err != nil {
				return err
			}
			switch k.name {
			case "q", "esc", "\x1c", "\x03":
				return nil
			}
			pressed = k.name
		}
		redraw := pressed != ""
		if r.Read(events) {
			data, err := read(events, buf)
			if err != nil {
				events = -1
			}
			pending = append(pending, data...)
			if len(pending) > maxEvents {
				return errors.New(textTooLarge)
			}
			for {
				line, rest, ok := bytes.Cut(pending, []byte("\n"))
				if !ok {
					break
				}
				pending = rest
				if v.canvas == nil && len(line) > 0 && line[0] != '{' && notes.Len() < maxBanner {
					notes.Write(line)
					notes.WriteByte(' ')
				}
				if string(line) == "HV/1 lost" {
					v.lost, redraw = true, true
				}
				cols, rows, err := dimensions(line)
				if err != nil {
					return err
				}
				if cols > 0 {
					if v.canvas == nil {
						continue // 就绪标记中的尺寸更新
					}
					if err := v.resize(cols, rows); err != nil {
						return err
					}
					redraw = true
				}
			}
		}
		if r.Read(frames) {
			data, err := read(frames, buf)
			if err != nil {
				if !p.wait(2 * time.Second) {
					return errors.New(textStuck)
				}
				// 结束的原因可能还没有读到。
				for events >= 0 && v.canvas == nil {
					more, err := read(events, buf)
					if err != nil {
						break
					}
					notes.Write(more)
				}
				if err := ended(p, v.canvas != nil, notes.String()); err != nil {
					return err
				}
				return errors.New(textObserveEnded)
			}
			if v.canvas == nil {
				banner = append(banner, data...)
				m := readyRE.FindSubmatchIndex(banner)
				if m == nil {
					if len(banner) > maxBanner {
						return errors.New(textBanner)
					}
					continue
				}
				cols, _ := strconv.Atoi(string(banner[m[2]:m[3]]))
				rows, _ := strconv.Atoi(string(banner[m[4]:m[5]]))
				if err := v.resize(cols, rows); err != nil {
					return err
				}
				data = banner[m[1]:]
				act.ready()
			}
			v.write(data)
			redraw = true
		}
		if v.canvas == nil {
			if time.Now().After(deadline) {
				return errors.New(textVerifyTimeout)
			}
			continue
		}
		if cols, rows := windowSize(); redraw || cols != w || rows != h {
			w, h = cols, rows
			v.render(pressed)
		}
	}
}

// dimensions 从一条事件中取出尺寸，与尺寸无关时为零。目标结束时返回错误。
func dimensions(line []byte) (cols, rows int, err error) {
	type size struct{ Cols, Rows int }
	var e struct {
		Terminals []struct {
			State string
			size
		}
		Params struct {
			Type string
			Data size
		}
	}
	if json.Unmarshal(line, &e) != nil {
		return 0, 0, nil
	}
	if e.Terminals != nil {
		if len(e.Terminals) != 1 || e.Terminals[0].State != "live" {
			return 0, 0, errors.New(textTargetGone)
		}
		return e.Terminals[0].Cols, e.Terminals[0].Rows, nil
	}
	switch e.Params.Type {
	case "lost", "restarted", "finished", "removed":
		return 0, 0, errors.New(textTargetGone)
	case "size":
		return e.Params.Data.Cols, e.Params.Data.Rows, nil
	}
	return 0, 0, nil
}
