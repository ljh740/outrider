package txn

import (
	"fmt"
	"io/fs"
	"syscall"

	"golang.org/x/sys/unix"
)

// birth 返回目录的编号和建立时间。设备号重启后可能改变，不能使用。文件系统不提供建立时间时只有编号。
func birth(path string, info fs.FileInfo) string {
	var x unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &x) != nil || x.Mask&unix.STATX_BTIME == 0 {
		x.Btime = unix.StatxTimestamp{}
	}
	return fmt.Sprintf("%d-%d.%d", info.Sys().(*syscall.Stat_t).Ino, x.Btime.Sec, x.Btime.Nsec)
}
