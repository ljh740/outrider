package proc

import (
	"bytes"
	"os"
	"strconv"
	"strings"
)

// Get 返回一个进程。不存在、已退出或无法读取时 ok 为 false。
func Get(pid int) (p Info, ok bool) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	// 进程名在括号内，可以含空格和括号，从最后一个右括号之后取其余字段。
	open, end := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
	if err != nil || open < 0 || end < open {
		return Info{}, false
	}
	f := strings.Fields(string(stat[end+1:]))
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return Info{}, false
	}
	p = Info{PID: pid, Name: string(stat[open+1 : end]), Terminal: f[4] != "0", Start: f[19]}
	for i, field := range map[int]*int{1: &p.Parent, 2: &p.Group, 5: &p.Foreground} {
		if *field, err = strconv.Atoi(f[i]); err != nil {
			return Info{}, false
		}
	}
	return p, true
}

// List 返回能看到的全部进程。
func List() ([]Info, error) {
	entries, err := os.ReadDir("/proc")
	var out []Info
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			if p, ok := Get(pid); ok {
				out = append(out, p)
			}
		}
	}
	return out, err
}

// Args 返回进程的参数。其他用户的进程读不到，返回空。
func Args(pid int) []string {
	raw, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if len(raw) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}

// Boot 返回本次开机的标识。
func Boot() (string, error) {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(data)), err
}
