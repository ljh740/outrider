package identity

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/proc"
)

// processReader 读取一个进程的父进程与参数。沙箱或不支持的平台上读不到时 ok 为 false。
type processReader func(pid int) (ppid int, argv []string, ok bool)

func readProcess(pid int) (int, []string, bool) {
	p, ok := proc.Get(pid)
	if !ok {
		return 0, nil, false
	}
	// 其他用户的进程读不到参数，仍可继续向上走。
	return p.Parent, proc.Args(pid), true
}

// checkOrigin 在能确认本命令不是由 root 所在终端直接启动时返回错误。
//
// 只凭“祖先中没有该终端”不能下结论：后台 shell 的父进程退出后、沙箱隔离进程号后都会这样。
// 因此只认一种反证：走到终端之前先遇到多个会话共用的 Codex 后台进程，它的环境变量来自最早启动它的会话。
// 其余情况都属于无法判断，返回 nil，沿用继承的身份。
func checkOrigin(read processReader, self int, root int64, terminal string) error {
	if root <= 1 {
		return nil // 旧版 hc 不报告终端的根进程
	}
	for pid, n := self, 0; pid > 1 && int64(pid) != root && n < 64; n++ {
		ppid, argv, ok := read(pid)
		if !ok {
			return nil
		}
		if sharedCodex(argv) {
			return apperr.New(apperr.ExitIdentity, "identity_mismatch",
				"this command was started by the Codex background process (pid %d), not by terminal %s. Codex sessions share that process, so the inherited HC_TERMINAL_ID may belong to another session. Nothing was written. "+
					"To fix it: ask the user to close this Codex session and reopen it with `codex --no-daemon`. To turn the background process off for every session instead, run `codex features disable daemon_auto_start`, then `codex app-server daemon stop`; that stops running Codex background tasks, so ask the user first", pid, terminal)
		}
		pid = ppid
	}
	return nil
}

var (
	// 程序名是 codex，或官方发行包中带平台后缀的名称，例如 codex-aarch64-apple-darwin。
	codexRe = regexp.MustCompile(`^codex(-(aarch64|x86_64)-[a-z0-9]+-[a-z0-9]+(-[a-z0-9]+)?)?$`)
	// app-server 之前可以出现的、值写在下一个参数中的全局选项。遇到不认识的写法时不下结论。
	codexValued = map[string]bool{"-c": true, "--config": true, "--enable": true, "--disable": true, "-p": true, "--profile": true, "-m": true, "--model": true}
)

// sharedCodex 识别监听本机 socket、供多个会话连接的 codex app-server。编辑器使用的 stdio 方式只服务一个客户端，不算。
func sharedCodex(argv []string) bool {
	if len(argv) < 2 || !codexRe.MatchString(filepath.Base(argv[0])) {
		return false
	}
	args := argv[1:]
	for len(args) > 1 && strings.HasPrefix(args[0], "-") && args[0] != "--" {
		if codexValued[args[0]] {
			args = args[1:]
		}
		args = args[1:]
	}
	// 紧跟子命令的是 daemon、proxy 等管理命令，不是服务本身。
	if len(args) < 2 || args[0] != "app-server" || !strings.HasPrefix(args[1], "-") {
		return false
	}
	for i := 1; i < len(args) && args[i] != "--"; i++ {
		switch arg := args[i]; {
		case arg == "--managed-daemon" || strings.HasPrefix(arg, "--listen=unix:"):
			return true
		case arg == "--listen" && i+1 < len(args) && strings.HasPrefix(args[i+1], "unix:"):
			return true
		case arg == "--listen" || codexValued[arg]:
			i++ // 跳过它的值
		}
	}
	return false
}
