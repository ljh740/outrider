package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/testkit"
)

// 测试进程被强制结束时，守护进程结束全部残留，包括已脱离的和工作目录在别处的，并删除目录。
// 别人启动的进程即使工作目录在其中也不受影响。
func TestGuardSweepsAfterKill(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	ok(t, err)
	c := exec.Command(self, "-test.run=^TestLeaveProcesses$")
	c.Env = append(os.Environ(), "HV_TEST_LEAVE=1")
	out, err := c.StdoutPipe()
	ok(t, err)
	ok(t, c.Start())
	defer c.Process.Kill()
	dir, mark, away := "", "", 0
	for lines := bufio.NewScanner(out); dir == "" && lines.Scan(); {
		fmt.Sscanf(lines.Text(), "残留 %s %s %d", &dir, &mark, &away)
	}
	left, err := testkit.Running(dir, mark)
	if !regexp.MustCompile(`^/(private/)?tmp/hv-\d+$`).MatchString(dir) || len(mark) < 20 || err != nil || !slices.ContainsFunc(left, func(p testkit.Process) bool { return p.PID == away }) || len(left) < 4 {
		t.Fatal(dir, mark, left, err)
	}
	other := exec.Command("/bin/sleep", "20")
	other.Dir = dir
	ok(t, other.Start())
	ended := make(chan struct{})
	go func() { other.Wait(); close(ended) }()
	defer func() { other.Process.Kill(); <-ended }()

	ok(t, c.Process.Kill())
	c.Wait()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		_, gone := os.Stat(dir)
		// 目录删除后登记也没有了，逐个核对强制结束之前的进程。
		all, err := testkit.Processes()
		ok(t, err)
		alive := slices.DeleteFunc(slices.Clone(left), func(p testkit.Process) bool {
			return !slices.ContainsFunc(all, func(q testkit.Process) bool { return p.PID == q.PID && p.Start == q.Start })
		})
		if os.IsNotExist(gone) && len(alive) == 0 {
			break
		}
		if time.Now().After(end) {
			for _, p := range alive {
				syscall.Kill(p.PID, syscall.SIGKILL)
			}
			t.Fatal("没有收尾", gone, alive)
		}
	}
	select {
	case <-ended:
		t.Fatal("结束了别人的进程")
	default:
	}
}

// TestLeaveProcesses 供上面的用例单独运行：留下后台持有者、等待放行的远端命令，
// 以及一个不带标记、只登记过、工作目录在别处的进程，然后等着被强制结束。
func TestLeaveProcesses(t *testing.T) {
	if os.Getenv("HV_TEST_LEAVE") == "" {
		t.Skip("由 TestGuardSweepsAfterKill 运行")
	}
	w := newWorld(t)
	w.register("core")
	w.good("exec", "lab", "--", "true")
	c := w.command(nil, "exec", "lab", "--", "sh", "-c", w.gate("never"))
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	ok(t, c.Start())
	w.until("命令开始", func() bool {
		left, err := testkit.Running(testkit.Dir, testkit.Mark())
		ok(t, err)
		return slices.ContainsFunc(left, func(p testkit.Process) bool { return strings.HasSuffix(p.Name, "sh") })
	})
	away := exec.Command("/bin/sleep", "20") // 登记之前就被强制结束时，靠时限退出
	away.Dir, away.SysProcAttr = "/", &syscall.SysProcAttr{Setsid: true}
	ok(t, away.Start())
	testkit.Note(filepath.Dir(w.dir), away.Process.Pid)
	fmt.Println("残留", testkit.Dir, testkit.Mark(), away.Process.Pid)
	time.Sleep(time.Minute)
}

// 读不到登记时要报错，不能当作没有残留。
func TestUnreadableNotesAreReported(t *testing.T) {
	t.Parallel()
	root, _ := testkit.NewRoot(t)
	c := exec.Command("/bin/sleep", "20")
	ok(t, c.Start())
	defer c.Wait()
	defer c.Process.Kill()
	testkit.Note(root, c.Process.Pid)
	left, err := testkit.Running(root, testkit.Mark()+"none/")
	if err != nil || len(left) != 1 || left[0].PID != c.Process.Pid {
		t.Fatal(left, err)
	}
	if os.Getuid() == 0 {
		return // root 不受目录权限限制
	}
	ok(t, os.Chmod(root+"/started", 0))
	defer os.Chmod(root+"/started", 0o700)
	if left, err := testkit.Running(root, testkit.Mark()+"none/"); !errors.Is(err, os.ErrPermission) {
		t.Fatal(left, err)
	}
}
