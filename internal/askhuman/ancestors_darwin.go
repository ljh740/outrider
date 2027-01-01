package askhuman

import (
	"golang.org/x/sys/unix"
	"os"
)

// 每轮实时读取内核父子关系，避免为每层祖先各启动一次 ps。
func LiveAncestors(_ Runner) func() map[int]bool {
	return func() map[int]bool {
		m := map[int]bool{}
		for pid := os.Getpid(); pid > 1 && !m[pid] && len(m) < 64; {
			k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
			if err != nil || k == nil || int(k.Proc.P_pid) != pid {
				break
			}
			m[pid] = true
			pid = int(k.Eproc.Ppid)
		}
		return m
	}
}
