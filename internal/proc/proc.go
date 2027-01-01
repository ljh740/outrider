// Package proc 直接从内核读取进程信息，不启动 ps：ps 带 setuid，在沙箱中不能执行。
package proc

// Info 是一个进程的基本信息。PID 与 Start 合起来才能确定是同一个进程。
type Info struct {
	PID, Parent int
	Group       int  // 进程组
	Foreground  int  // 所在终端的前台进程组，没有终端时不大于 0
	Terminal    bool // 有控制终端
	Start       string
	Name        string // 程序名，不含目录
}
