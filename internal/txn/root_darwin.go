package txn

import (
	"fmt"
	"io/fs"
	"syscall"
)

// birth 返回目录的编号和建立时间。设备号重启后可能改变，不能使用。
func birth(path string, info fs.FileInfo) string {
	s := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d-%d.%d", s.Ino, s.Birthtimespec.Sec, s.Birthtimespec.Nsec)
}
