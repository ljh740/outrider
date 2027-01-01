package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// 测试程序以 hc 为名启动时充当假 hc：状态只在 FAKE_HC 目录，不连接任何真实 core。
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "hc" {
		os.Exit(fakeHC(os.Getenv("FAKE_HC"), os.Args[1:]))
	}
	if name := filepath.Base(os.Args[0]); name == "agent-client" || name == "codex" {
		os.Exit(fakeClient())
	}
	code := m.Run()
	if builtDir != "" {
		os.RemoveAll(builtDir)
	}
	os.Exit(code)
}

const (
	localCore = "aaaaaaaaaaaaaaaa"
)

func fakeHC(dir string, args []string) int {
	has := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	put := func(v any) int { json.NewEncoder(os.Stdout).Encode(v); return 0 }
	call := strings.Join(args, " ")
	if has("terminals") { // 等待测试使用的终端表
		if code, ok := fakeTerminals(dir, args); ok {
			return code
		}
	}
	switch {
	case strings.HasPrefix(call, "get t1"):
		return put(map[string]any{"address": "t1", "state": "live", "created_ms": 1000})
	case strings.HasPrefix(call, "server status"):
		return put(map[string]any{"core": map[string]string{"id": localCore, "name": "local"}})
	}
	fmt.Fprintln(os.Stderr, "unexpected hc call:", call)
	return 64
}

type world struct {
	t               *testing.T
	root, fake, bin string
	env             []string
}

func newWorld(t *testing.T, bin string) *world {
	t.Helper()
	w := &world{t: t, root: t.TempDir(), bin: bin}
	w.fake = w.root + "/fake"
	for _, d := range []string{w.fake, w.root + "/bin", w.root + "/home/.config/outrider"} {
		check(t, os.MkdirAll(d, 0o700))
	}
	self, err := os.Executable()
	check(t, err)
	check(t, os.Symlink(self, w.root+"/bin/hc"))
	w.env = []string{"HOME=" + w.root + "/home", "PATH=" + w.root + "/bin:/usr/bin:/bin", "HC_TERMINAL_ID=t1", "FAKE_HC=" + w.fake,
		"GORACE=atexit_sleep_ms=0"} // 假 hc 也带竞态检测，免去每次退出的一秒停顿
	return w
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

var buildOnce = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "handoff-test-")
	if err != nil {
		return "", err
	}
	builtDir = dir
	c := exec.Command("go", "build", "-o", dir+"/handoff", ".")
	c.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := c.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w %s", err, out)
	}
	return dir + "/handoff", nil
})

var builtDir string

// 全部用例共用一次构建，由 TestMain 清理。
func buildHandoff(t *testing.T) string {
	t.Helper()
	bin, err := buildOnce()
	check(t, err)
	return bin
}

func (w *world) flag(name string) {
	w.t.Helper()
	check(w.t, os.WriteFile(w.fake+"/"+name, nil, 0o600))
}
func (w *world) unflag(name string) { w.t.Helper(); check(w.t, os.Remove(w.fake+"/"+name)) }

func (w *world) run(args ...string) (int, map[string]any, string) {
	w.t.Helper()
	c := exec.Command(w.bin, args...)
	c.Env = w.env
	stdin, err := c.StdinPipe()
	check(w.t, err)
	defer stdin.Close()
	var buf bytes.Buffer
	c.Stdout = &buf
	check(w.t, c.Start())
	timer := time.AfterFunc(20*time.Second, func() { c.Process.Kill() })
	c.Wait()
	timer.Stop()
	out := buf.Bytes()
	var v map[string]any
	json.Unmarshal(out, &v)
	return c.ProcessState.ExitCode(), v, string(out)
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatal("没有等到", path)
}
