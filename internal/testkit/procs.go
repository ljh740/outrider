// Package testkit 供各命令的黑盒测试使用：启动真实程序，并保证测试结束后不留下进程和目录。
package testkit

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// 一次测试的文件都在 Dir 中，它启动的进程都带环境变量 MarkEnv，值以 mark 开头。
// 两者由守护进程随机生成，不会指向已有的目录或进程。后台进程可能脱离进程组，
// 父进程退出后由系统接管，标记仍随环境继承。工作目录不能说明进程是谁启动的，不作依据。
var Dir, mark string

const (
	MarkEnv   = "OUTRIDER_TEST_MARK"
	guardName = "outrider-test-guard"
)

// Main 运行全部用例，name 用于目录名称。在 TestMain 中调用，替身程序的分支放在它前面。测试进程自己可能超时或被强制结束，收尾由独立的守护进程负责：
// 它建立目录并回传，标准输入的另一端随测试进程关闭后，结束带标记的进程，删除目录。
// 检查或清理没有成功时，测试按失败处理。
func Main(m *testing.M, name string) int {
	switch filepath.Base(os.Args[0]) {
	case guardName:
		return guard(os.Args[1])
	case leaderName:
		return leader(os.Args[1:])
	}
	self, err := os.Executable()
	must(err)
	guard := exec.Command(self, name)
	guard.Args[0], guard.Dir, guard.Stderr, guard.SysProcAttr = guardName, "/", os.Stderr, &syscall.SysProcAttr{Setsid: true}
	alive, err := guard.StdinPipe()
	must(err)
	out, err := guard.StdoutPipe()
	must(err)
	must(guard.Start())
	_, err = fmt.Fscanln(out, &Dir, &mark)
	must(err)
	code := m.Run()
	if err := Settled(Dir, mark); err != nil {
		fmt.Fprintln(os.Stderr, "测试结束后：", err)
		code = 1
	}
	alive.Close()
	if err := guard.Wait(); err != nil {
		fmt.Fprintln(os.Stderr, "收尾失败：", err)
		code = 1
	}
	return code
}

// guard 是守护进程。它只清理自己建立的目录和自己生成的标记。
func guard(name string) int {
	signal.Ignore(syscall.SIGINT, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	dir, err := os.MkdirTemp("/tmp", name+"-") // socket 路径有长度限制
	must(err)
	dir, err = filepath.EvalSymlinks(dir)
	must(err)
	mark := rand.Text() + "/"
	fmt.Println(dir, mark)
	io.Copy(io.Discard, os.Stdin)
	// 清扫没有成功时保留目录，其中的登记还能用来找出残留。
	if err = sweep(dir, mark); err == nil {
		err = os.RemoveAll(dir)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, dir, err)
		return 1
	}
	return 0
}

// Process 是一个进程。start 与 pid 合起来才能确定是同一个进程。
type Process struct {
	PID, Parent int
	Start       int64
	Name        string
}

func (p Process) String() string { return fmt.Sprint(p.PID, " ", p.Name) }

// Note 登记进程。macOS 开启系统完整性保护时，读不到 /bin/sh 等系统程序的环境，只能靠登记认出它们。
func Note(root string, pid int) {
	all, err := Processes()
	must(err)
	for _, p := range all {
		if p.PID == pid {
			must(os.MkdirAll(root+"/started", 0o700))
			must(os.WriteFile(root+"/started/"+strconv.Itoa(pid), []byte(strconv.FormatInt(p.Start, 10)), 0o600))
		}
	}
}

// noted 读取 dir 本身和其中各用例目录的登记。
func noted(dir string) (map[int]string, error) {
	found := map[int]string{}
	cases, err := entries(dir)
	for _, c := range append(cases, ".") {
		started := filepath.Join(dir, c, "started")
		pids, e := entries(started)
		err = errors.Join(err, e)
		for _, name := range pids {
			start, e := os.ReadFile(filepath.Join(started, name))
			pid, bad := strconv.Atoi(name)
			if !os.IsNotExist(e) {
				err = errors.Join(err, e, bad)
			}
			found[pid] = string(start)
		}
	}
	return found, err
}

// entries 列出目录中的名称。目录不存在，或者这一项是文件时为空。
func entries(dir string) (names []string, err error) {
	list, err := os.ReadDir(dir)
	if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names, err
}

// Running 列出带标记的进程、dir 中登记的进程，以及它们的子孙，不含自己。
func Running(dir, mark string) (found []Process, err error) {
	all, err := Processes()
	if err != nil {
		return nil, fmt.Errorf("不能列出进程：%w", err)
	}
	started, err := noted(dir)
	if err != nil {
		return nil, fmt.Errorf("不能读取登记：%w", err)
	}
	self := slices.IndexFunc(all, func(p Process) bool { return p.PID == os.Getpid() })
	if self < 0 {
		return nil, errors.New("进程列表中没有自己")
	}
	owned := map[int]bool{}
	for _, p := range all {
		// 测试启动的进程都比自己晚。更早的与测试无关，不读它们的环境。
		if p.Start < all[self].Start {
			continue
		}
		if started[p.PID] == strconv.FormatInt(p.Start, 10) {
			owned[p.PID] = true
			continue
		}
		env, err := environment(p.PID)
		if err != nil {
			return nil, fmt.Errorf("不能读取进程 %v：%w", p, err)
		}
		owned[p.PID] = bytes.Contains(append([]byte{0}, env...), []byte("\x00"+MarkEnv+"="+mark))
	}
	for more := true; more; {
		more = false
		for _, p := range all {
			if !owned[p.PID] && owned[p.Parent] {
				owned[p.PID], more = true, true
			}
		}
	}
	for _, p := range all {
		if owned[p.PID] && p.PID != os.Getpid() {
			found = append(found, p)
		}
	}
	return found, nil
}

// sweep 结束全部残留。结束期间可能又有新的，直到连续两次都没有为止。
func sweep(dir, mark string) error {
	var left []Process
	for quiet, n := 0, 0; n < 100; n++ {
		var err error
		if left, err = Running(dir, mark); err != nil {
			return err
		}
		for _, p := range left {
			if err := syscall.Kill(p.PID, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
				return fmt.Errorf("不能结束进程 %v：%w", p, err)
			}
		}
		if quiet++; len(left) > 0 {
			quiet = 0
		}
		if quiet == 2 {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("进程没有结束 %v", left)
}

// Settled 等进程自行退出。到时仍有的结束掉，并返回错误。
func Settled(dir, mark string) error {
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		left, err := Running(dir, mark)
		if err != nil || len(left) == 0 {
			return err
		}
		if time.Now().After(end) {
			return errors.Join(fmt.Errorf("仍有进程 %v", left), sweep(dir, mark))
		}
	}
}

// Env 是整个测试共用的标记，用于编译被测程序等不属于某个用例的进程。
func Env() string { return MarkEnv + "=" + mark }

// Mark 返回整个测试的标记。
func Mark() string { return mark }

// NewRoot 为一个用例建立目录，并返回它启动进程时要带的环境变量。
// 用例结束时不能留下进程，无论它是否已经失败。
func NewRoot(t *testing.T) (root, env string) {
	t.Helper()
	root, err := os.MkdirTemp(Dir, "")
	if err != nil {
		t.Fatal(err)
	}
	own := mark + filepath.Base(root) + "/"
	t.Cleanup(func() {
		// 有问题时保留目录和登记，由守护进程再清理一次。
		err := Settled(root, own)
		if err == nil {
			err = os.RemoveAll(root)
		}
		if err != nil {
			t.Error("用例结束后：", err)
		}
	})
	return root, MarkEnv + "=" + own
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
