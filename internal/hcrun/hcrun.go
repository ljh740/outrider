// Package hcrun 封装对外部程序（hc、git）的调用，便于测试替换。
package hcrun

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

// Result 是一次外部进程调用的结果。
type Result struct {
	Stdout []byte
	Stderr []byte
	Code   int
}

// Runner 运行程序：argv 直接传递，不经过 shell。
// 程序无法启动时返回 error；以非零码退出时 error 为 nil，Code 非零。
type Runner interface {
	Run(ctx context.Context, name string, args []string, stdin []byte) (Result, error)
}

// Exec 是基于 os/exec 的真实实现。
type Exec struct {
	Timeout time.Duration
}

// HoldingRunner 让子进程额外继承 held（描述符 3）。调用者被强制结束后，
// 只要子进程仍在运行，held 上的 flock 就不会释放。
type HoldingRunner interface {
	RunHolding(ctx context.Context, name string, args []string, held *os.File) (Result, error)
}

func (e Exec) Run(ctx context.Context, name string, args []string, stdin []byte) (Result, error) {
	return e.run(ctx, name, args, stdin, nil)
}

func (e Exec) RunHolding(ctx context.Context, name string, args []string, held *os.File) (Result, error) {
	return e.run(ctx, name, args, nil, []*os.File{held})
}

func (e Exec) run(ctx context.Context, name string, args []string, stdin []byte, extra []*os.File) (Result, error) {
	if e.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, e.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	cmd.ExtraFiles = extra
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	err := cmd.Run()
	res := Result{Stdout: out.Bytes(), Stderr: errBuf.Bytes()}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && ctx.Err() == nil {
		res.Code = exitErr.ExitCode()
		return res, nil
	}
	if err != nil {
		return res, err
	}
	return res, nil
}
