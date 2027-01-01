// Package tty 处理终端的原始模式、尺寸和等待。
package tty

import (
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

// 窗口还没有就绪时可能报告零尺寸。
const (
	defaultCols = 80
	defaultRows = 24
)

// Is 判断 fd 是否为终端。
func Is(fd int) bool {
	_, err := unix.IoctlGetTermios(fd, getTermios)
	return err == nil
}

// Raw 把终端切换到原始模式，返回复原的方法。两次切换都丢弃尚未读取的按键，
// 避免上一个界面中多敲的内容被当作下一个界面的输入。
func Raw(fd int) (restore func(), err error) {
	saved, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		return nil, err
	}
	raw := *saved
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag = raw.Cflag&^(unix.CSIZE|unix.PARENB) | unix.CS8
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 1, 0
	if err := set(fd, &raw); err != nil {
		return nil, err
	}
	return func() { set(fd, saved) }, nil
}

func set(fd int, t *unix.Termios) error {
	for {
		if err := unix.IoctlSetTermios(fd, setTermiosFlush, t); err != unix.EINTR {
			return err
		}
	}
}

// Winsize 读取尺寸。还不知道尺寸时为零。
func Winsize(fd int) unix.Winsize {
	w, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil {
		return unix.Winsize{}
	}
	return *w
}

// Usable 用默认值补上缺少的尺寸。
func Usable(w unix.Winsize) unix.Winsize {
	if w.Col == 0 {
		w.Col = defaultCols
	}
	if w.Row == 0 {
		w.Row = defaultRows
	}
	return w
}

// Resize 设置尺寸，终端中的前台程序随之收到 SIGWINCH。
func Resize(fd int, w unix.Winsize) { unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &w) }

// Ready 是 Wait 中可以读写的描述符。
type Ready struct{ read, write unix.FdSet }

func (r *Ready) Read(fd int) bool  { return r.read.IsSet(fd) }
func (r *Ready) Write(fd int) bool { return r.write.IsSet(fd) }

// Wait 等到任一描述符可读或可写，或超时。timeout 为负时一直等待。负的描述符忽略。
//
// 键盘只在这样等到之后才读取：读取一旦开始就无法取消，留在后台的读取会吞掉属于下一个界面的按键。
func Wait(timeout time.Duration, read, write []int) (Ready, error) {
	end := time.Now().Add(timeout)
	for {
		var r Ready
		top := 0
		for _, set := range []struct {
			fds []int
			set *unix.FdSet
		}{{read, &r.read}, {write, &r.write}} {
			for _, fd := range set.fds {
				if fd >= unix.FD_SETSIZE {
					return r, unix.EINVAL
				}
				if fd >= 0 {
					set.set.Set(fd)
					top = max(top, fd+1)
				}
			}
		}
		var limit *unix.Timeval
		if timeout >= 0 {
			t := unix.NsecToTimeval(max(0, time.Until(end)).Nanoseconds())
			limit = &t
		}
		n, err := unix.Select(top, &r.read, &r.write, nil, limit)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n == 0 {
			return Ready{}, err
		}
		return r, nil
	}
}
