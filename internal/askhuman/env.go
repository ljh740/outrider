// Package askhuman 是 ask-human 宿主 CLI 与 stdio MCP。
//
// 退出码契约：0 approved，1 denied，2 pending，3 expired/error（任何错误都不视为批准）。
package askhuman

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	DefaultTTL  = 7200
	DefaultWait = 480
	ExitError   = 3
)

// Error 是面向用户的错误；文本直接作为 {"status":"error","error":...} 输出。
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(msg string) error { return &Error{Msg: msg} }

// Cmd 描述一次外部程序调用；argv 直接传递，不经过 shell。
type Cmd struct {
	Name    string
	Args    []string
	Stdin   []byte
	Env     []string // nil 表示继承
	Timeout time.Duration
}

// Result 是外部程序结果；程序无法启动或超时时 Run 返回 error。
type Result struct {
	Stdout []byte
	Stderr []byte
	Code   int
}

var (
	errNotFound = errors.New("program not found")
	errTimeout  = errors.New("program timed out")
)

// Runner 运行外部程序（hc、herdr、ps、docker、本地接收器）。测试可替换。
type Runner func(ctx context.Context, c Cmd) (Result, error)

// Env 是一次调用的全部外部依赖。
type Env struct {
	Args      []string
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	Getenv    func(string) string
	Environ   func() []string
	Run       Runner
	Hostname  string
	Cwd       string
	Exe       string              // 当前程序路径，本地接收器默认使用它
	Ancestors func() map[int]bool // 当前进程及祖先 pid
	IsTTY     func() bool         // stdin 是否为交互终端（仅 telegram-setup 使用）
	// ReadSecret 隐藏输入一行（telegram-setup）。
	ReadSecret func(prompt string) (string, error)
	ReadLine   func(prompt string) (string, error)
	// Spawn 前台运行并继承 stdio（telegram-serve）。
	Spawn  func(c Cmd) (int, error)
	Ledger Ledger
	// HTTPTimeout 覆盖消息 API 超时（测试用）。
	HTTPTimeout time.Duration
	// Tick 覆盖 MCP 投递循环间隔（测试用）。
	Tick time.Duration
}

func (e *Env) home() string {
	if h := e.Getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

// ExecRunner 是基于 os/exec 的真实 Runner。
func ExecRunner(ctx context.Context, c Cmd) (Result, error) {
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Env = c.Env
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if c.Stdin != nil {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	err := cmd.Run()
	res := Result{Stdout: out.Bytes(), Stderr: errb.Bytes()}
	if ctx.Err() != nil {
		return res, errTimeout
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		res.Code = exitErr.ExitCode()
		return res, nil
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
		return res, errNotFound
	}
	return res, err
}

// SpawnForeground 运行程序并继承 stdio。
func SpawnForeground(c Cmd) (int, error) {
	cmd := exec.Command(c.Name, c.Args...)
	cmd.Env = c.Env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return 0, errNotFound
	}
	if err != nil {
		return 0, err
	}
	return 0, nil
}

// PsAncestors 通过 ps 逐级读取父进程，最多 64 层。
func PsAncestors(run Runner) func() map[int]bool {
	return func() map[int]bool {
		pids := map[int]bool{}
		pid := os.Getpid()
		for pid > 1 && !pids[pid] && len(pids) < 64 {
			pids[pid] = true
			res, err := run(context.Background(), Cmd{Name: "ps", Args: []string{"-o", "ppid=", "-p", strconv.Itoa(pid)}, Timeout: 2 * time.Second})
			if err != nil {
				break
			}
			n, err := strconv.Atoi(strings.TrimSpace(string(res.Stdout)))
			if err != nil {
				break
			}
			pid = n
		}
		return pids
	}
}
