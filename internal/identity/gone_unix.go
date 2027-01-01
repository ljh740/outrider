//go:build darwin || linux

package identity

import "syscall"

// processGone 报告进程号是否已不存在。没有权限说明它存在。
func processGone(pid int) (bool, error) {
	switch err := syscall.Kill(pid, 0); err {
	case nil, syscall.EPERM:
		return false, nil
	case syscall.ESRCH:
		return true, nil
	default:
		return false, err
	}
}
