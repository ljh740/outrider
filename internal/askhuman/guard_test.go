package askhuman

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type badStream struct{}

func (badStream) Read([]byte) (int, error)  { return 0, errors.New("read failure") }
func (badStream) Write([]byte) (int, error) { return 0, errors.New("write failure") }

func TestStreamFaults(t *testing.T) {
	e := newTestEnv(t, nil)
	e.Stdin = badStream{}
	if e.ServeMCP() != ExitError || e.errb.Len() == 0 {
		t.Fatal("输入异常未上报")
	}
	e.Stdin = strings.NewReader("{\"id\":1,\"method\":\"ping\"}\n")
	e.Stdout = badStream{}
	if e.ServeMCP() != ExitError {
		t.Fatal("输出异常未上报")
	}
}

func TestOldCoreConsistentLocation(t *testing.T) {
	te := hcEnv(t, "claude-code", 4242)
	te.runner.fn = func(c Cmd) (Result, error) {
		if c.Name == "herdr-app" {
			return Result{Stdout: []byte(`{"spaces":[{"id":"space","name":"Demo","tabs":[{"id":"tab","name":"3","terminals":[{"terminal":"t1d"}]}]}]}`)}, nil
		}
		j := hcTerminalJSON("claude-code", 4242)
		j["labels"] = map[string]any{"where": "Demo / 3"}
		return jsonResult(j), nil
	}
	s, err := te.agentSnapshot()
	if err != nil || s.TabID != "tab" || s.WorkspaceID != "space" {
		t.Fatal(s, err)
	}
}

func TestGuardChild(t *testing.T) {
	if os.Getenv("TEST_GUARD_CHILD") != "yes" {
		return
	}
	ready := false
	initialized := false
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		var msg map[string]any
		if json.Unmarshal(scan.Bytes(), &msg) != nil {
			os.Exit(9)
		}
		switch msg["method"] {
		case "initialize":
			initialized = true
		case "notifications/initialized":
			ready = initialized
			continue
		case "tools/call":
			f, err := os.OpenFile("calls", os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0600)
			if err != nil {
				os.Exit(8)
			}
			fmt.Fprintln(f, "call")
			f.Close()
			os.Exit(17)
		case "tools/list":
			if !ready {
				os.Exit(7)
			}
		}
		fmt.Printf("{\"id\":%v,\"result\":{}}\n", msg["id"])
	}
	os.Exit(0)
}

func TestGuardRestartsWithoutReplay(t *testing.T) {
	t.Run("无终端", func(t *testing.T) { guardRestarts(t, newTestEnv(t, nil), new(atomic.Int32)) })
	// 首次启动时 Core 仍把外层 shell 当作前台程序，不能据此固定身份。
	t.Run("终端刚启动", func(t *testing.T) {
		e, count := hcEnv(t, "claude-code", 4242), new(atomic.Int32)
		get := e.runner.fn
		e.runner.fn = func(c Cmd) (Result, error) {
			if c.Name == "hc" && count.Load() == 0 {
				return jsonResult(hcShellJSON("claude-code")), nil
			}
			return get(c)
		}
		guardRestarts(t, e, count)
	})
}

func guardRestarts(t *testing.T, e *testEnv, count *atomic.Int32) {
	in, send := io.Pipe()
	read, out := io.Pipe()
	e.Stdin = in
	e.Stdout = out
	done := make(chan int, 1)
	go func() {
		done <- e.supervise(func() *exec.Cmd {
			count.Add(1)
			cmd := exec.Command(os.Args[0], "-test.run=^TestGuardChild$")
			cmd.Dir = e.dir
			cmd.Env = []string{"TEST_GUARD_CHILD=yes", "HOME=" + e.dir, "GORACE=atexit_sleep_ms=0"}
			return cmd
		})
	}()
	defer send.Close()
	defer read.Close()
	replies := make(chan string, 8)
	go func() {
		s := bufio.NewScanner(read)
		for s.Scan() {
			replies <- s.Text()
		}
	}()
	recv := func(expected string) {
		t.Helper()
		select {
		case l := <-replies:
			if !strings.Contains(l, expected) {
				t.Fatal(l)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("响应超时")
		}
	}
	fmt.Fprintln(send, `{"id":1,"method":"initialize"}`)
	recv(`"result"`)
	fmt.Fprintln(send, `{"method":"notifications/initialized"}`)
	fmt.Fprintln(send, `{"id":2,"method":"tools/call","METHOD":"initialize"}`)
	recv(`"error"`)
	deadline := time.Now().Add(5 * time.Second)
	for count.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	fmt.Fprintln(send, `{"id":3,"method":"tools/list"}`)
	recv(`"result"`)
	send.Close()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatal(code)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("未关闭")
	}
	if data, err := os.ReadFile(e.dir + "/calls"); err != nil || string(data) != "call\n" || count.Load() != 2 {
		t.Fatal(err, string(data), count.Load())
	}
}

func TestWatchPrivateSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ah-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	e := newTestEnv(t, map[string]string{"HOME": dir})
	newMockHub(t, e)
	e.runner.fn = func(c Cmd) (Result, error) {
		return Result{Stdout: []byte("2 1 launchd\n3 2 claude\n4 3 /self/ask-human\n5 4 /self/ask-human\n")}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- e.Watch(ctx) }()
	for i := 0; i < 100; i++ {
		if st, err := os.Stat(e.watchPath()); err == nil && st.Mode().Perm() == 0600 {
			break // 套接字建立后才收紧权限，所在目录始终只有本人可进
		}
		time.Sleep(10 * time.Millisecond)
	}
	st, err := os.Stat(e.watchPath())
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal(err)
	}
	// 套接字先于首次扫描可用，机器繁忙时最初的结果可能为空。
	for i := 0; i < 100 && !strings.Contains(e.out.String(), "unregistered"); i++ {
		if e.PrintHealth() == nil {
			t.Fatal("未注册的链路应报告异常")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(e.out.String(), "unregistered") {
		t.Fatal(e.out.String())
	}
	cancel()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}
