// Package hv 访问其他机器上的 Herdr 终端：菜单、快照、旁观与交互、整组映射，以及经 HC 连接执行命令。
//
// 连接有两种：在 hv.json 登记过的设备经 HC 连接访问，其余经 SSH 访问。
// 连接由独立的 hv 子进程持有，当前进程被强制结束时仍能释放。
package hv

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/tty"
)

// 结束当前操作的原因。它们总是一路返回到入口，不作为提示显示在菜单中。
var (
	errInterrupt = errors.New("interrupt") // Ctrl+C，映射的代理会停在原处
	errEnd       = errors.New("end of input")
	errQuit      = errors.New("quit")
)

// exit 是明确的退出码，不再附加说明。
type exit int

func (e exit) Error() string { return fmt.Sprintf("exit %d", int(e)) }

// final 判断错误是否要求结束程序。其余的错误可以显示后继续。
func final(err error) bool {
	var code exit
	return errors.Is(err, errInterrupt) || errors.Is(err, errEnd) || errors.Is(err, errQuit) || errors.As(err, &code)
}

type app struct {
	*stopper
	home   string
	self   string // 自身程序，用于启动持有连接的子进程和映射的代理
	runner hcrun.Runner
}

// Main 运行 hv 并返回退出码。
func Main(args []string) int {
	self, err := os.Executable()
	home := os.Getenv("HOME")
	if err == nil && !filepath.IsAbs(home) {
		err = errors.New(textNoHome)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "hv: "+err.Error())
		return 1
	}
	a := &app{stopper: newStopper(), home: home, self: self, runner: hcrun.Exec{}}
	err = a.run(args)
	var code exit
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &code):
		return int(code)
	case errors.Is(err, errQuit):
		fmt.Println()
		return 0
	case errors.Is(err, errInterrupt), errors.Is(err, errEnd):
		return 128 + int(syscall.SIGINT)
	case errors.As(err, &usage):
		fmt.Fprint(os.Stderr, string(usage))
		return 2
	}
	fmt.Fprintln(os.Stderr, "hv: "+clean(message(err)))
	return 1
}

// clean 整理来自其他机器或程序的文字，去掉换行、转义和双向控制符，最多 200 个字符。
func clean(s string) string {
	text := []rune(strings.Join(strings.Fields(norm.NFC.String(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, strings.ToValidUTF8(s, "\ufffd")))), " "))
	return string(text[:min(len(text), 200)])
}

// stopper 把信号变成可以等待的状态：子进程经 ctx 取消，等待按键的循环经管道醒来。
// 所有等待都因此以错误返回，终端和连接在返回途中复原，不另设一条清理路径。
type stopper struct {
	mu     sync.Mutex
	err    error
	ctx    context.Context
	cancel context.CancelFunc
	wake   [2]int
}

func newStopper() *stopper {
	s := &stopper{}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	if unix.Pipe(s.wake[:]) != nil {
		s.wake = [2]int{-1, -1}
	}
	for _, fd := range s.wake {
		if fd >= 0 {
			unix.CloseOnExec(fd)
			unix.SetNonblock(fd, true)
		}
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGQUIT)
	go func() {
		for sig := range signals {
			s.mu.Lock()
			if sig != syscall.SIGINT {
				s.err = exit(128 + int(sig.(syscall.Signal)))
			} else if s.err == nil {
				s.err = errInterrupt
			}
			s.cancel()
			s.mu.Unlock()
			unix.Write(s.wake[1], []byte{0})
		}
	}()
	return s
}

// stopped 是收到信号后的结束原因，没有时为空。
func (s *stopper) stopped() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *stopper) context() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctx
}

// resume 在 Ctrl+C 取消了当前操作后继续运行。终止信号不能忽略。
func (s *stopper) resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == errInterrupt {
		s.err = nil
		s.ctx, s.cancel = context.WithCancel(context.Background())
		unix.Read(s.wake[0], make([]byte, 64))
	}
}

// wait 等待描述符可用，收到信号时返回原因。
func (s *stopper) wait(timeout time.Duration, read []int, write ...int) (tty.Ready, error) {
	r, err := tty.Wait(timeout, append(read, s.wake[0]), write)
	if stop := s.stopped(); stop != nil {
		return r, stop
	}
	return r, err
}

func (s *stopper) sleep(d time.Duration) error {
	_, err := s.wait(d, nil)
	return err
}

// line 读取一行输入。只在有内容时读取，不多读下一行。
func (s *stopper) line(prompt string) (string, error) {
	fmt.Print(prompt)
	var data []byte
	for {
		if _, err := s.wait(-1, []int{0}); err != nil {
			return "", err
		}
		b := make([]byte, 1)
		n, err := unix.Read(0, b)
		switch {
		case err == unix.EINTR || err == unix.EAGAIN:
			continue
		case err != nil || n == 0 && len(data) == 0:
			return "", errEnd
		case n == 0 || b[0] == '\n':
			return strings.TrimSpace(strings.ToValidUTF8(string(data), "\ufffd")), nil
		}
		data = append(data, b[0])
	}
}

// input 读取标准输入直到结束，最多 limit 字节。等待期间可以被信号打断。
func (s *stopper) input(limit int) (data []byte, err error) {
	buf := make([]byte, 32<<10)
	for len(data) < limit {
		if _, err := s.wait(-1, []int{0}); err != nil {
			return nil, err
		}
		more, err := read(0, buf[:min(len(buf), limit-len(data))])
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		data = append(data, more...)
	}
	return data, nil
}

// capture 运行程序并收集输出。程序以非零码结束时，用它的说明作为错误。
func (a *app) capture(timeout time.Duration, name string, args ...string) ([]byte, error) {
	return a.feed(timeout, nil, name, args...)
}

func (a *app) feed(timeout time.Duration, in []byte, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(a.context(), timeout)
	defer cancel()
	res, err := a.runner.Run(ctx, name, args, in)
	if stop := a.stopped(); stop != nil {
		return nil, stop
	}
	label := name
	if len(args) > 0 {
		label += " " + args[0]
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, fmt.Errorf(textTimeout, label)
	case errors.Is(err, exec.ErrNotFound):
		return nil, fmt.Errorf(textNotFound, name)
	case err != nil:
		return nil, err
	case res.Code != 0:
		if reason := clean(reason(res.Stderr)); reason != "" {
			return nil, errors.New(reason)
		}
		return nil, fmt.Errorf(textExit, label, res.Code)
	}
	return res.Stdout, nil
}

// reason 取出 hc 和 herdr-app 在错误输出中给出的说明，不是约定的格式时用全文。
func reason(stderr []byte) string {
	var reply struct{ Error struct{ Message string } }
	if json.Unmarshal(stderr, &reply) == nil && reply.Error.Message != "" {
		return reply.Error.Message
	}
	return string(stderr)
}

// ask 运行程序，把输出的 JSON 对象解析到 v。
func (a *app) ask(timeout time.Duration, v any, name string, args ...string) error {
	out, err := a.capture(timeout, name, args...)
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(bytes.TrimSpace(out), []byte("{")) || json.Unmarshal(out, v) != nil {
		return fmt.Errorf(textReceipt, name)
	}
	return nil
}

// call 在前台运行程序，返回它的退出码。中断时先等它自己结束，再强制结束。
func (a *app) call(in *os.File, name string, args ...string) error {
	c := exec.CommandContext(a.context(), name, args...)
	c.Stdin, c.Stdout, c.Stderr = in, os.Stdout, os.Stderr
	c.Cancel = func() error {
		if a.stopped() == errInterrupt {
			return nil // 终端已经把 Ctrl+C 发给了它
		}
		return c.Process.Kill()
	}
	c.WaitDelay = 250 * time.Millisecond
	err := c.Run()
	if stop := a.stopped(); stop != nil {
		return stop
	}
	return status(c, err)
}

// status 把子进程的结果转为自己的退出码。
func status(c *exec.Cmd, err error) error {
	if c.ProcessState == nil {
		return err
	}
	code := c.ProcessState.ExitCode()
	if s, ok := c.ProcessState.Sys().(syscall.WaitStatus); ok && s.Signaled() {
		code = 128 + int(s.Signal())
	}
	if code == 0 {
		return nil
	}
	return exit(code)
}

// child 是自己启动的子进程，结束时先通知，超时再强制结束。
type child struct {
	*exec.Cmd
	done chan struct{}
}

func start(c *exec.Cmd) (*child, error) {
	if err := c.Start(); err != nil {
		return nil, err
	}
	p := &child{c, make(chan struct{})}
	go func() { c.Wait(); close(p.done) }()
	return p, nil
}

func (p *child) wait(limit time.Duration) bool {
	select {
	case <-p.done:
		return true
	case <-time.After(limit):
		return false
	}
}

// stop 等待子进程结束，patience 后发送终止信号，再过 grace 强制结束。
func (p *child) stop(patience, grace time.Duration) {
	if p.wait(patience) {
		return
	}
	p.Process.Signal(syscall.SIGTERM)
	if !p.wait(grace) {
		p.Process.Kill()
		<-p.done
	}
}

// firstLine 限时读取一行。对方结束时返回已收到的内容。
func (a *app) firstLine(r *bufio.Reader, limit time.Duration) (string, error) {
	type reply struct {
		text string
		err  error
	}
	got := make(chan reply, 1)
	go func() { s, err := r.ReadString('\n'); got <- reply{s, err} }()
	select {
	case v := <-got:
		return strings.TrimSpace(v.text), nil
	case <-time.After(limit):
		return "", context.DeadlineExceeded
	case <-a.context().Done():
		return "", a.stopped()
	}
}

// local 取得本机 Core 的身份。不在 Herdr 终端中时允许没有，返回空。
func (a *app) local() (string, error) {
	var reply struct{ Core struct{ ID string } }
	err := a.ask(3*time.Second, &reply, "hc", "server", "status", "--json")
	switch {
	case err == nil && reply.Core.ID != "":
		return reply.Core.ID, nil
	case err != nil && final(err):
		return "", err
	case owner() != "":
		return "", errors.New(textNoOrigin)
	}
	return "", nil
}

// owner 是当前所在的 Herdr 终端。
func owner() string { return os.Getenv("HC_TERMINAL_ID") }

// actor 核验当前终端和本机 Core 的身份。
func (a *app) actor() (identity.Actor, error) {
	host, _ := os.Hostname()
	return identity.Self(a.context(), a.runner, os.Getenv, host)
}

// state 是保存连接、映射和锁的目录。
func (a *app) state() string { return filepath.Join(a.home, ".local/state/hv") }

// coreState 是本机 Core 的状态目录。hc 的任何命令都会启动 Core，这里只读文件。
func (a *app) coreState() string {
	base, session := os.Getenv("XDG_STATE_HOME"), os.Getenv("HC_SESSION")
	if base == "" {
		base = filepath.Join(a.home, ".local/state")
	}
	if session == "" {
		session = "default"
	}
	return filepath.Join(base, "herdr-core", session)
}

// running 判断本机 Core 是否正在运行，不会启动它。
func (a *app) running() bool {
	path, err := os.ReadFile(filepath.Join(a.coreState(), "core.lock"))
	if err != nil {
		return false
	}
	return dial(strings.TrimSpace(string(path)))
}

// replace 以改名方式更新文件，读取方不会看到写了一半的内容。
func replace(file string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	temp := fmt.Sprintf("%s.%d.writing", file, os.Getpid())
	if err := os.WriteFile(temp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(temp, file); err != nil {
		os.Remove(temp)
		return err
	}
	return nil
}

// tryLock 立即取得文件锁，被占用时返回空。
func tryLock(file string, mode int) (*os.File, error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		switch err = syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err {
		case nil:
			return f, nil
		case syscall.EINTR:
			continue
		case syscall.EWOULDBLOCK:
			err = nil
		}
		f.Close()
		return nil, err
	}
}

// lock 等待独占文件锁，可以被信号打断。limit 为零时一直等待。
func (a *app) lock(file string, limit time.Duration) (*os.File, error) {
	for end := time.Now().Add(limit); ; {
		f, err := tryLock(file, syscall.LOCK_EX)
		if f != nil || err != nil {
			return f, err
		}
		if limit > 0 && time.Now().After(end) {
			return nil, context.DeadlineExceeded
		}
		if err := a.sleep(20 * time.Millisecond); err != nil {
			return nil, err
		}
	}
}
