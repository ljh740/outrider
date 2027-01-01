package testkit

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// Processes 列出当前用户的进程，不含已经结束、等待回收的。
func Processes() (all []Process, err error) {
	list, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	for _, k := range list {
		if p := k.Proc; p.P_stat != 5 { // SZOMB
			all = append(all, Process{int(p.P_pid), int(k.Eproc.Ppid), p.P_starttime.Nano(), unix.ByteSliceToString(p.P_comm[:])})
		}
	}
	return all, err
}

// environment 返回进程的参数和环境，各项以 NUL 分隔。正在退出的进程没有这些内容。
func environment(pid int) ([]byte, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ESRCH) || errors.Is(err, unix.EIO) {
		return nil, nil
	}
	return data, err
}
