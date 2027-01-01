package identity

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCheckOriginOnlyRejectsConfirmedMismatch(t *testing.T) {
	type proc struct {
		ppid int
		argv []string
	}
	daemon := []string{"/opt/homebrew/bin/codex", "app-server", "--listen", "unix://", "--managed-daemon"}
	for name, c := range map[string]struct {
		tree map[int]proc
		root int64
		want string
	}{
		"终端启动":       {map[int]proc{9: {8, nil}, 8: {5, []string{"codex"}}, 5: {1, []string{"zsh"}}}, 5, ""},
		"共用后台进程":     {map[int]proc{9: {8, nil}, 8: {1, daemon}}, 5, "identity_mismatch"},
		"终端中的共用后台进程": {map[int]proc{9: {8, nil}, 8: {5, daemon}, 5: {1, nil}}, 5, "identity_mismatch"},
		"终端由后台进程启动":  {map[int]proc{9: {5, nil}, 5: {4, nil}, 4: {1, daemon}}, 5, ""},
		"后台 shell":   {map[int]proc{9: {8, nil}, 8: {1, []string{"sh"}}}, 5, ""},
		"读不到进程":      {map[int]proc{}, 5, ""},
		"中途读不到":      {map[int]proc{9: {8, nil}}, 5, ""},
		"旧版 hc":      {map[int]proc{9: {8, nil}, 8: {1, daemon}}, 0, ""},
		"成环":         {map[int]proc{9: {8, nil}, 8: {9, nil}}, 5, ""},
	} {
		err := checkOrigin(func(pid int) (int, []string, bool) { p, ok := c.tree[pid]; return p.ppid, p.argv, ok }, 9, c.root, "t1")
		if code(err) != c.want {
			t.Errorf("%s：%v", name, err)
		}
	}
}

func TestSharedCodex(t *testing.T) {
	for args, want := range map[string]bool{
		"codex app-server --listen unix:// --managed-daemon":                  true,
		"codex -c a=b app-server --listen=unix:///tmp/x":                      true,
		"codex-aarch64-apple-darwin app-server --managed-daemon":              true,
		"codex-x86_64-unknown-linux-musl app-server --managed-daemon":         true,
		"codex app-server --listen unix:// --log-dir /tmp/x --managed-daemon": true,
		"codex-helper app-server --listen unix:///tmp/example":                false,
		"codex exec -- app-server --managed-daemon":                           false,
		"codex -- app-server --managed-daemon":                                false,
		"codex exec app-server --managed-daemon":                              false,
		"codex -m app-server --managed-daemon":                                false,
		"codex app-server daemon stop --managed-daemon":                       false,
		"codex app-server -- --managed-daemon":                                false,
		"codex app-server -c --managed-daemon":                                false,
		"codex app-server --listen":                                           false,
		"codex app-server":                                                    false,
		"codex app-server --listen stdio://":                                  false,
		"codex --model x":                                                     false,
		"sh app-server --managed-daemon":                                      false,
		"codex":                                                               false,
	} {
		if sharedCodex(strings.Fields(args)) != want {
			t.Error(args)
		}
	}
	if sharedCodex(nil) {
		t.Error("空参数")
	}
}

func TestReadProcess(t *testing.T) {
	c := exec.Command("sleep", "30")
	c.Args = []string{"sleep", "30"}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { c.Process.Kill(); c.Wait() }()
	ppid, argv, ok := readProcess(c.Process.Pid)
	for i := 0; i < 100 && !slices.Equal(argv, c.Args); i++ { // 刚启动时内核可能还没有填好参数
		time.Sleep(10 * time.Millisecond)
		ppid, argv, ok = readProcess(c.Process.Pid)
	}
	if !ok || ppid != os.Getpid() || !slices.Equal(argv, c.Args) {
		t.Fatal(ppid, argv, ok)
	}
	if _, _, ok := readProcess(1 << 30); ok {
		t.Fatal("不存在的进程")
	}
}
