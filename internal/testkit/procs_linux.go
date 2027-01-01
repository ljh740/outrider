package testkit

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Processes 列出全部进程，不含已经结束、等待回收的。
func Processes() (all []Process, err error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if gone(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// 程序名在括号中，可能含空格和括号。
		text := string(data)
		end := strings.LastIndexByte(text, ')')
		f := strings.Fields(text[end+1:])
		if f[0] == "Z" || f[0] == "X" {
			continue
		}
		parent, err := strconv.Atoi(f[1])
		if err != nil {
			return nil, err
		}
		start, err := strconv.ParseInt(f[19], 10, 64)
		if err != nil {
			return nil, err
		}
		all = append(all, Process{pid, parent, start, text[strings.IndexByte(text, '(')+1 : end]})
	}
	return all, nil
}

// environment 返回进程的环境，各项以 NUL 分隔。其他用户的进程不可读，也不会由测试启动。
func environment(pid int) ([]byte, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if gone(err) || errors.Is(err, fs.ErrPermission) {
		return nil, nil
	}
	return data, err
}

func gone(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) }
