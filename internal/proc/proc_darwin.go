package proc

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const zombie = 5 // SZOMB

// Get 返回一个进程。不存在、已退出或无法读取时 ok 为 false。
func Get(pid int) (p Info, ok bool) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || k == nil || int(k.Proc.P_pid) != pid || k.Proc.P_stat == zombie {
		return Info{}, false
	}
	return describe(k), true
}

// List 返回本用户的全部进程。
func List() ([]Info, error) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Getuid())
	out := make([]Info, 0, len(all))
	for i := range all {
		if all[i].Proc.P_stat != zombie {
			out = append(out, describe(&all[i]))
		}
	}
	return out, err
}

func describe(k *unix.KinfoProc) Info {
	p := Info{PID: int(k.Proc.P_pid), Parent: int(k.Eproc.Ppid), Group: int(k.Eproc.Pgid), Foreground: int(k.Eproc.Tpgid),
		Terminal: k.Eproc.Tdev != -1, Start: fmt.Sprint(k.Proc.P_starttime.Sec, ".", k.Proc.P_starttime.Usec),
		Name: unix.ByteSliceToString(k.Proc.P_comm[:])}
	// 内核记录的名称取自可执行文件，包装器会改写参数中的名称，以后者为准。
	if args := Args(p.PID); len(args) > 0 && args[0] != "" {
		p.Name = filepath.Base(args[0])
	}
	return p
}

// Args 返回进程的参数。其他用户的进程读不到，返回空。
func Args(pid int) []string {
	raw, _ := unix.SysctlRaw("kern.procargs2", pid)
	return parseArgs(raw)
}

// parseArgs 解析 argc、程序路径、若干 NUL、argv。其后的环境变量不读取。
func parseArgs(raw []byte) []string {
	if len(raw) < 4 {
		return nil
	}
	argc := int(binary.LittleEndian.Uint32(raw))
	_, rest, ok := bytes.Cut(raw[4:], []byte{0})
	if !ok {
		return nil
	}
	rest = bytes.TrimLeft(rest, "\x00")
	var argv []string
	for len(argv) < argc {
		arg, next, ok := bytes.Cut(rest, []byte{0})
		if !ok {
			break
		}
		argv, rest = append(argv, string(arg)), next
	}
	return argv
}

// Boot 返回本次开机的标识。
func Boot() (string, error) { return unix.Sysctl("kern.bootsessionuuid") }
