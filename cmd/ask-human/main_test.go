package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/bridgewire"
)

// 构建独立的命令，在隔离目录中经 unix socket 驱动离线接收器替身（不访问 Telegram、不读真实配置）。
func buildBinary(t *testing.T, both bool) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "ask-human")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	if both {
		cmd = exec.Command("go", "build", "-o", filepath.Join(dir, "handoff"), "../handoff")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build handoff: %v %s", err, out)
		}
	}
	return bin
}

type fakeReceiver struct {
	mu     sync.Mutex
	status string
	srv    *http.Server
}

func startReceiver(t *testing.T, dir string) *fakeReceiver {
	f := &fakeReceiver{status: "pending"}
	l, err := net.Listen("unix", filepath.Join(dir, "control.sock"))
	if err != nil {
		t.Fatal(err)
	}
	f.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/health":
			json.NewEncoder(w).Encode(map[string]any{"status": "ok", "protocol": bridgewire.Protocol})
		case "/request":
			if !strings.Contains(in["source"].(string), "目录：") {
				w.WriteHeader(400)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"status": "pending", "request_id": "tg_123456789abc", "title": in["title"]})
		case "/list":
			json.NewEncoder(w).Encode(map[string]any{"status": "ok", "requests": []any{}})
		default:
			json.NewEncoder(w).Encode(map[string]any{"status": f.status, "request_id": in["request_id"]})
		}
	})}
	go f.srv.Serve(l)
	return f
}

func TestSeparateBinariesLocalModeAndRouting(t *testing.T) {
	bin := buildBinary(t, true)
	dir, err := os.MkdirTemp("", "ahi-") // unix socket 路径需短
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	recv := startReceiver(t, dir)
	env := []string{"HOME=" + dir, "PATH=/no-docker-or-other-tools", "ASK_HUMAN_RUNTIME=local", "ASK_HUMAN_DATA=" + dir,
		"ASK_HUMAN_TELEGRAM_CONFIG_DIR=" + dir, "HANDOFF_STATE_DIR=" + filepath.Join(dir, "handoff")}
	invoke := func(bin string, args ...string) (int, map[string]any) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		out, err := cmd.Output()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if e := json.Unmarshal(out, &v); e != nil {
			t.Fatalf("%v: %q", args, out)
		}
		return code, v
	}
	if code, v := invoke(bin, "telegram-health"); code != 0 || v["status"] != "ok" {
		t.Fatal(code, v)
	}
	code, v := invoke(bin, "request", "--title", "本地离线测试")
	if code != 0 || v["status"] != "pending" {
		t.Fatal(code, v)
	}
	for _, tc := range []struct {
		status string
		code   int
	}{{"pending", 2}, {"error", 3}, {"approved", 0}, {"denied", 1}, {"expired", 3}} {
		recv.mu.Lock()
		recv.status = tc.status
		recv.mu.Unlock()
		if got, v := invoke(bin, "wait", "tg_123456789abc", "--timeout", "0"); got != tc.code || v["status"] != tc.status {
			t.Fatalf("%s: %d %v", tc.status, got, v)
		}
	}
	if code, v := invoke(bin, "approvals"); code != 0 || v["status"] != "ok" {
		t.Fatal(code, v)
	}
	if code, v := invoke(bin, "receiver", "health"); code != 0 || v["status"] != "ok" {
		t.Fatal(code, v)
	}
	// 两个程序各自报告组件与能力。ask-human 不代理台账命令。
	standalone := filepath.Join(filepath.Dir(bin), "handoff")
	_, reference := invoke(standalone, "version")
	if reference["component"] != "handoff" || reference["binary_sha256"] == nil {
		t.Fatal(reference)
	}
	for _, flag := range []string{"version", "--version"} {
		code, ask := invoke(bin, flag)
		if code != 0 || ask["component"] != "ask-human" || ask["binary_sha256"] == nil || ask["binary_sha256"] == reference["binary_sha256"] || !slices.Contains(ask["capabilities"].([]any), "mcp.lease.renew") {
			t.Fatal(ask)
		}
		code, got := invoke(standalone, flag)
		if code != 0 || got["component"] != "handoff" || got["binary_sha256"] != reference["binary_sha256"] || slices.Contains(got["capabilities"].([]any), "mcp.lease.renew") {
			t.Fatal(got)
		}
	}
	if code, v := invoke(bin, "handoff", "version"); code != 3 || v["status"] != "error" {
		t.Fatal(code, v)
	}
	recv.srv.Close()
	if code, v := invoke(bin, "telegram-health"); code != 3 || v["status"] != "error" {
		t.Fatal(code, v)
	}
	if code, v := invoke(bin, "wait", "tg_123456789abc", "--timeout", "0"); code != 3 || v["status"] != "error" {
		t.Fatal(code, v)
	}
	// 未知命令不会递归、不会当作批准
	if code, v := invoke(bin, "serve"); code != 3 || v["status"] != "error" {
		t.Fatal(code, v)
	}
}

// 标准输入保持打开且无数据，模拟无人值守会话。帮助和错误参数都不能等待输入、
// 连接接收器或启动服务。
func TestReceiverHelpAndUnknownArgumentsNeverWait(t *testing.T) {
	bin := buildBinary(t, false)
	dir, err := os.MkdirTemp("", "ahh-") // unix socket 路径需短
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	data, home := filepath.Join(dir, "data"), filepath.Join(dir, "home")
	for _, d := range []string{data, home, filepath.Join(dir, "dist")} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	var hits atomic.Int32
	l, err := net.Listen("unix", filepath.Join(data, "control.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			c.Close()
		}
	}()
	// 经软链接启动时行为相同。
	copyFile(t, bin, filepath.Join(dir, "dist", "ask-human"))
	link(t, "dist/ask-human", filepath.Join(dir, "ask-human"))
	env := []string{"HOME=" + home, "PATH=/usr/bin:/bin", "ASK_HUMAN_DATA=" + data, "ASK_HUMAN_RUNTIME=local",
		"ASK_HUMAN_TOKEN_FILE=" + dir + "/none", "ASK_HUMAN_IDENTITY_FILE=" + dir + "/none"}
	run := func(entry, args, extraEnv []string) (int, string) {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		argv := append(slices.Clone(entry), args...)
		c := exec.CommandContext(ctx, argv[0], argv[1:]...)
		c.Env, c.Stdin = append(slices.Clone(env), extraEnv...), r
		out, _ := c.Output()
		if ctx.Err() != nil || c.ProcessState == nil {
			t.Fatalf("%v 没有立即返回", argv)
		}
		return c.ProcessState.ExitCode(), string(out)
	}
	entries := []struct{ argv, env []string }{
		{[]string{dir + "/dist/ask-human", "receiver"}, nil},
		{[]string{dir + "/ask-human", "receiver"}, nil},
		{[]string{dir + "/dist/ask-human"}, []string{"ASK_HUMAN_ROLE=receiver"}},
	}
	help := [][]string{{"--help"}, {"-h"}, {"serve", "--help"}, {"request", "-h"}, {"wait", "3", "--help"}}
	bad := [][]string{{}, {"unknown"}, {"--unknown"}, {"../health"}, {"serve", "--bogus"}, {"request", "x"}, {"health", "x"}, {"wait", "x"}, {"wait", "-1"}, {"wait", "9223372037"}, {"wait", "9223372036854775808"}, {"wait", "1", "2"}}
	check := func() {
		t.Helper()
		for _, e := range entries {
			for _, args := range help {
				if code, out := run(e.argv, args, e.env); code != 0 || !strings.HasPrefix(out, "用法：") {
					t.Fatal(e.argv, args, code, out)
				}
			}
			for _, args := range bad {
				code, out := run(e.argv, args, e.env)
				var v map[string]any
				if code != 3 || json.Unmarshal([]byte(out), &v) != nil || v["status"] != "error" {
					t.Fatal(e.argv, args, code, out)
				}
			}
		}
	}
	check()
	// 关闭 Telegram 后帮助仍可查看，其他命令继续被开关拦截。
	if code, out := run([]string{dir + "/dist/ask-human"}, []string{"telegram", "off"}, nil); code != 0 {
		t.Fatal(code, out)
	}
	check()
	for _, e := range entries {
		for _, args := range [][]string{{"serve"}, {"health"}, {"request"}, {"wait", "0"}} {
			if code, out := run(e.argv, args, e.env); code != 3 || !strings.Contains(out, "Telegram 功能已关闭") {
				t.Fatal(e.argv, args, code, out)
			}
		}
	}
	if code, out := run([]string{dir + "/dist/ask-human"}, []string{"mcp"}, nil); code != 3 || !strings.Contains(out, "Telegram 功能已关闭") {
		t.Fatal("mcp", code, out)
	}
	if n := hits.Load(); n != 0 {
		t.Fatal("访问了接收器", n)
	}
	if entries, _ := os.ReadDir(data); len(entries) != 1 {
		t.Fatal("启动服务留下了状态文件", entries)
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()
	os.Remove(name)
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(to)
	if err := os.WriteFile(to, b, 0700); err != nil {
		t.Fatal(err)
	}
}

func TestVersionsAreComparableAcrossComponents(t *testing.T) {
	bin := buildBinary(t, true)
	report := func(name string) map[string]any {
		c := exec.Command(name, "version")
		c.Env = []string{"HOME=" + t.TempDir()}
		out, err := c.Output()
		var v map[string]any
		if err != nil || json.Unmarshal(out, &v) != nil {
			t.Fatal(name, err, string(out))
		}
		return v
	}
	ask, ledger := report(bin), report(filepath.Join(filepath.Dir(bin), "handoff"))
	for _, k := range []string{"schema_version", "input_schema"} {
		if n, ok := ask[k].(float64); !ok || n < 1 || ask[k] != ledger[k] {
			t.Fatal(k, ask[k], ledger[k])
		}
	}
	// 数据版本相同不代表能力相同。
	for _, c := range ask["capabilities"].([]any) {
		if slices.Contains(ledger["capabilities"].([]any), c) {
			t.Fatal("能力串入另一组件", c)
		}
	}
	if ask["forward_protocol"] != nil {
		t.Fatal("ask-human 不提供 --on 转发")
	}
}
