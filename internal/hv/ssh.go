package hv

import (
	"bufio"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var aliasRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,252}$`)

// 每次都是独立的短连接：不共用、不转发，也不受用户配置中后台保持或自动命令的影响。
var sshOptions = []string{
	"ControlMaster=no", "ControlPersist=no", "BatchMode=yes", "StrictHostKeyChecking=yes", "UpdateHostKeys=no",
	"ForwardAgent=no", "ForwardX11=no", "ClearAllForwardings=yes", "PermitLocalCommand=no", "RemoteCommand=none",
	"ForkAfterAuthentication=no", "ConnectionAttempts=1", "ConnectTimeout=8", "ServerAliveInterval=15", "ServerAliveCountMax=2",
}

// 远端程序见各文件开头的说明。目标机只需要 sh、awk 和 hc。
var (
	//go:embed remote/core.sh
	coreScript string
	//go:embed remote/list.sh
	listScript string
	//go:embed remote/visit.sh
	visitScript string
	//go:embed remote/add.sh
	addScript string
)

// quote 按 POSIX sh 的规则引用一个参数。
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// remoteCommand 把脚本和参数变成一条远端命令。
//
// sshd 用登录 shell 解释收到的命令，它可能是 fish 或 csh，引号内的反斜杠、换行和感叹号含义各不相同。
// 因此除字母数字外全部写成八进制，登录 shell 只看到一个普通的单引号字符串，由 sh 还原后执行。
func remoteCommand(script string, args ...string) string {
	var full strings.Builder
	full.WriteString("set --")
	for _, a := range args {
		full.WriteString(" " + quote(a))
	}
	full.WriteString("\n" + script)
	var b strings.Builder
	b.WriteString(`exec sh -c 'eval "$(printf %b "$1")"' hv '`)
	for _, c := range []byte(full.String()) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(" _-./=,", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, `\0%03o`, c)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// ssh 准备一条连接。terminal 表示在远端分配伪终端。
func (a *app) ssh(host string, terminal bool, script string, args ...string) *exec.Cmd {
	mode := "-T"
	if terminal {
		mode = "-tt"
	}
	argv := []string{mode, "-S", "none", "-e", "none"}
	for _, o := range sshOptions {
		argv = append(argv, "-o", o)
	}
	return exec.Command("ssh", append(argv, "--", host, remoteCommand(script, args...))...)
}

// sshOutput 运行一次不带终端的远端脚本。
func (a *app) sshOutput(limit time.Duration, host, script string, args ...string) ([]byte, error) {
	c := a.ssh(host, false, script, args...)
	return a.capture(limit, c.Args[0], c.Args[1:]...)
}

var hostLine = regexp.MustCompile(`(?i)^\s*(host|include)(?:\s*=\s*|\s+)(.+)`)

// aliases 静态读取 SSH 配置中的主机别名，不运行 Match exec，也不连接任何主机。
func (a *app) aliases() (hosts []string) {
	root := filepath.Join(a.home, ".ssh")
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var read func(string, int)
	read = func(path string, depth int) {
		info, err := os.Stat(path)
		if depth > 8 || seen[path] || err != nil || !info.Mode().IsRegular() {
			return
		}
		seen[path] = true
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer f.Close()
		lines := bufio.NewScanner(f)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			m := hostLine.FindStringSubmatch(lines.Text())
			if m == nil {
				continue
			}
			for _, v := range words(m[2]) {
				if strings.EqualFold(m[1], "host") {
					if aliasRE.MatchString(v) && !slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, v) }) {
						hosts = append(hosts, v)
					}
					continue
				}
				for _, file := range included(root, v) {
					if target, err := filepath.EvalSymlinks(file); err == nil && strings.HasPrefix(target, real+"/") {
						read(file, depth+1)
					}
				}
			}
		}
	}
	read(filepath.Join(root, "config"), 0)
	return hosts
}

// included 展开 Include。只在 ~/.ssh 下查找，顶层只读 .conf，避免 Include * 扫到密钥和 known_hosts。
func included(root, value string) []string {
	path := strings.Replace(value, "~/.ssh/", root+"/", 1)
	if filepath.IsAbs(path) {
		var ok bool
		if path, ok = strings.CutPrefix(path, root+"/"); !ok {
			return nil
		}
	}
	parts := strings.Split(filepath.ToSlash(path), "/")
	if path == "" || slices.Contains(parts, "..") || strings.Contains(path, "**") || len(parts) == 1 && !strings.HasSuffix(path, ".conf") {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(root, path))
	return files
}

// words 按 shell 的规则拆分一行配置，# 之后是注释。引号没有结束时整行忽略。
func words(line string) (all []string) {
	var word strings.Builder
	var quoted rune
	started, escaped := false, false
	for _, c := range line {
		switch {
		case escaped:
			if quoted == '"' && c != '"' && c != '\\' {
				word.WriteByte('\\')
			}
			word.WriteRune(c)
			escaped = false
		case c == '\\' && quoted != '\'':
			escaped, started = true, true
		case quoted != 0:
			if c == quoted {
				quoted = 0
			} else {
				word.WriteRune(c)
			}
		case c == '\'' || c == '"':
			quoted, started = c, true
		case c == ' ' || c == '\t' || c == '\r' || c == '#':
			if started {
				all = append(all, word.String())
				word.Reset()
				started = false
			}
			if c == '#' {
				return all
			}
		default:
			word.WriteRune(c)
			started = true
		}
	}
	if quoted != 0 || escaped {
		return nil
	}
	if started {
		all = append(all, word.String())
	}
	return all
}
