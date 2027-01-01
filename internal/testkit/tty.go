package testkit

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

const leaderName = "outrider-test-leader"

// leader 与终端里的 shell 一样作为会话首进程，被测程序退出后终端仍然有效，才能核对是否复原。
// 描述符 3 报告进程号和退出码，描述符 4 关闭后退出。
func leader(argv []string) int {
	signal.Notify(make(chan os.Signal, 1), syscall.SIGINT, syscall.SIGQUIT)
	c := exec.Command(argv[0], argv[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	report := os.NewFile(3, "report")
	must(c.Start())
	fmt.Fprintln(report, c.Process.Pid)
	c.Wait()
	code := c.ProcessState.ExitCode()
	if s := c.ProcessState.Sys().(syscall.WaitStatus); s.Signaled() {
		code = 128 + int(s.Signal())
	}
	fmt.Fprintln(report, code)
	io.Copy(io.Discard, os.NewFile(4, "hold"))
	return 0
}

// TTY 是一个真实的伪终端。同一时间只在其中运行一个程序，结束之后可以再运行下一个。
type TTY struct {
	PID int // 最近一次启动的程序

	t             *testing.T
	master, slave *os.File
	saved         unix.Termios
	exited        chan int
	done          bool
	mu            sync.Mutex
	all           []byte
	from          int // 最近一次启动之前的输出长度
	seen          int // See 已经读到的位置
}

// OpenTTY 在 cols × rows 的伪终端中启动程序。
func OpenTTY(t *testing.T, cols, rows int, dir string, env []string, argv ...string) *TTY {
	t.Helper()
	p := NewTTY(t, cols, rows)
	p.Start(dir, env, argv...)
	return p
}

func (p *TTY) ok(err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
}

// NewTTY 只打开伪终端，还不启动程序。
func NewTTY(t *testing.T, cols, rows int) *TTY {
	t.Helper()
	m, s, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	p := &TTY{t: t, master: m, slave: s}
	p.Resize(cols, rows)
	p.saved = p.mode()
	read := make(chan struct{})
	go func() {
		defer close(read)
		for b := make([]byte, 1<<16); ; {
			n, err := m.Read(b)
			p.mu.Lock()
			p.all = append(p.all, b[:n]...)
			p.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		s.Close()
		m.Close()
		<-read
	})
	return p
}

// Start 启动程序。
func (p *TTY) Start(dir string, env []string, argv ...string) {
	p.t.Helper()
	p.from = len(p.Output())
	self, err := os.Executable()
	p.ok(err)
	c := exec.Command(self, argv...)
	c.Args[0], c.Env, c.Dir = leaderName, env, dir
	report, w, err := os.Pipe()
	p.ok(err)
	hold, release, err := os.Pipe()
	p.ok(err)
	c.Stdin, c.Stdout, c.Stderr, c.ExtraFiles = p.slave, p.slave, p.slave, []*os.File{w, hold}
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	p.ok(c.Start())
	w.Close()
	hold.Close()
	pid, exited := 0, make(chan int, 1)
	_, err = fmt.Fscanln(report, &pid)
	p.ok(err)
	p.PID, p.exited, p.done = pid, exited, false
	go func() {
		code := -1
		fmt.Fscanln(report, &code)
		exited <- code
	}()
	p.t.Cleanup(func() {
		// 用例中途失败时程序还在运行。先让它自己收尾，不行再强制结束。
		if !p.done || p.PID != pid {
			select {
			case <-exited:
			default:
				syscall.Kill(pid, syscall.SIGTERM)
				select {
				case <-exited:
				case <-time.After(5 * time.Second):
					syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
		release.Close()
		c.Wait()
		report.Close()
	})
}

func (p *TTY) mode() unix.Termios {
	p.t.Helper()
	m, err := unix.IoctlGetTermios(int(p.slave.Fd()), getTermios)
	if err != nil {
		p.t.Fatal(err)
	}
	return *m
}

// Resize 改变窗口尺寸，前台程序会收到 SIGWINCH。
func (p *TTY) Resize(cols, rows int) {
	p.t.Helper()
	if err := unix.IoctlSetWinsize(int(p.slave.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)}); err != nil {
		p.t.Fatal(err)
	}
}

// Output 返回到目前为止的全部输出。
func (p *TTY) Output() string { p.mu.Lock(); defer p.mu.Unlock(); return string(p.all) }

// Send 输入按键。
func (p *TTY) Send(keys string) {
	p.t.Helper()
	if _, err := io.WriteString(p.master, keys); err != nil {
		p.t.Fatal(err)
	}
}

// Signal 向被测程序发信号。
func (p *TTY) Signal(s syscall.Signal) {
	p.t.Helper()
	if err := syscall.Kill(p.PID, s); err != nil {
		p.t.Fatal(err)
	}
}

// Until 等到 check 成立。程序已经退出或超时后仍不成立时失败。
func (p *TTY) Until(what string, check func() bool) {
	p.t.Helper()
	for end := time.Now().Add(30 * time.Second); !check(); time.Sleep(5 * time.Millisecond) {
		select {
		case code := <-p.exited:
			p.exited <- code
			if time.Sleep(200 * time.Millisecond); check() {
				return
			}
			p.t.Fatalf("没有等到 %s，程序已退出 %d，输出 %q", what, code, tail(p.Output()))
		default:
		}
		if time.Now().After(end) {
			p.t.Fatalf("没有等到 %s，输出 %q", what, tail(p.Output()))
		}
	}
}

// See 等到上次读过的内容之后出现 text，返回两者之间的内容。
func (p *TTY) See(text string) (before string) {
	p.t.Helper()
	p.Until(fmt.Sprintf("%q", text), func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		b, _, found := bytes.Cut(p.all[p.seen:], []byte(text))
		if found {
			before, p.seen = string(b), p.seen+len(b)+len(text)
		}
		return found
	})
	return before
}

func tail(s string) string { return s[max(0, len(s)-500):] }

// Finish 等程序以 code 退出，并确认终端已经复原。返回这次启动之后的全部输出，此时输出已经收完。
func (p *TTY) Finish(code int) string {
	p.t.Helper()
	select {
	case got := <-p.exited:
		if p.done = true; got != code {
			p.t.Fatalf("退出码 %d，应为 %d，输出 %q", got, code, tail(p.Output()))
		}
	case <-time.After(30 * time.Second):
		p.t.Fatalf("没有退出，输出 %q", tail(p.Output()))
	}
	if now := p.mode(); now != p.saved {
		p.t.Fatalf("终端状态没有复原 %+v %+v", now, p.saved)
	}
	// 输出经伪终端传回，可能比退出晚到。写入记号，读到它时前面的内容都已收到。
	end := fmt.Sprintf("<end-%d>", p.PID)
	io.WriteString(p.slave, end)
	var out []byte
	for limit := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		p.mu.Lock()
		i := bytes.Index(p.all[p.from:], []byte(end))
		if i >= 0 {
			out, p.all = p.all[p.from:p.from+i:p.from+i], p.all[:p.from+i] // 记号不算输出
		}
		p.mu.Unlock()
		if i >= 0 {
			break
		}
		if time.Now().After(limit) {
			p.t.Fatal("没有读完输出")
		}
	}
	// 全屏和光标显示都要成对复原。
	s := string(out)
	if strings.Count(s, "\x1b[?1049h") != strings.Count(s, "\x1b[?1049l") || strings.Contains(s, "\x1b[?25l") && strings.LastIndex(s, "\x1b[?25h") < strings.LastIndex(s, "\x1b[?25l") {
		p.t.Fatalf("没有退出全屏或恢复光标 %q", tail(s))
	}
	return s
}
