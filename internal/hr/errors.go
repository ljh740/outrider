package hr

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// problem 是可以直接展示给用户的错误。
type problem string

func (p problem) Error() string { return string(p) }

func sprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func problemf(format string, args ...any) error { return problem(sprintf(format, args...)) }

// failure 是需要区别处理的错误。
type failure struct {
	kind failureKind
	problem
}

func (f failure) Unwrap() error { return f.problem }

type failureKind int

const (
	stopped   failureKind = iota // 角色已退出，原 Tab 的登录 Shell 仍在运行
	elsewhere                    // 按模板启动的角色，位于另一个仓库或 worktree
	starting                     // 终端存活，但客户端的类型或前台程序还没有识别出来
)

func is(err error, kind failureKind) bool {
	var f failure
	return errors.As(err, &f) && f.kind == kind
}

// warn 在标准错误中提醒用户，不影响命令的结果。
func warn(format string, args ...any) { fmt.Fprintln(os.Stderr, "hr: "+sprintf(format, args...)) }

// lock 取得文件锁。wait 为 false 且锁被占用时返回 nil。
func lock(path string, wait bool) (release func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	how := unix.LOCK_EX
	if !wait {
		how |= unix.LOCK_NB
	}
	for {
		err = unix.Flock(int(f.Fd()), how)
		if err != unix.EINTR {
			break
		}
	}
	if err == nil {
		return func() { f.Close() }, nil
	}
	f.Close()
	if err == unix.EWOULDBLOCK {
		err = nil
	}
	return nil, err
}

func tryLock(path string) (release func(), err error) { return lock(path, false) }
