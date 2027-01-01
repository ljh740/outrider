// Command ask-human 提供宿主 CLI、stdio MCP 与 Telegram 接收器。
// 接收器子进程（本地模式）与容器内调用通过 ASK_HUMAN_ROLE=receiver 进入接收器模式，不会递归回到宿主命令。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/ljh740/outrider/internal/askhuman"
	"github.com/ljh740/outrider/internal/bridgeledger"
	"github.com/ljh740/outrider/internal/bridgewire"
	"github.com/ljh740/outrider/internal/buildinfo"
	"github.com/ljh740/outrider/internal/ledger"
	"github.com/ljh740/outrider/internal/telegram"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	switch {
	case os.Getenv(askhuman.ReceiverRoleEnv) == "receiver":
		return receiver(args)
	case len(args) == 1 && (args[0] == "version" || args[0] == "--version"):
		return printVersion()
	case len(args) == 1 && args[0] == "mcp-watch":
		if err := hostEnv(args).Watch(context.Background()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return askhuman.ExitError
		}
		return 0
	case len(args) == 1 && args[0] == "mcp-health":
		if err := hostEnv(args).PrintHealth(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return askhuman.ExitError
		}
		return 0
	case len(args) == 1 && args[0] == "mcp-worker":
		return hostEnv([]string{"mcp"}).Main()
	case len(args) == 1 && args[0] == "mcp":
		return hostEnv(args).Supervise()
	case len(args) > 0 && args[0] == "receiver":
		return receiver(args[1:])
	}
	return hostEnv(args).Main()
}

func receiver(args []string) int {
	// 帮助只在本地输出，不受 Telegram 开关影响。其他调用仍须先通过开关检查。
	if telegram.IsHelp(args) {
		return telegram.Run(args, nil, os.Stdout)
	}
	if err := hostEnv(args).RequireTelegram(); err != nil {
		json.NewEncoder(os.Stdout).Encode(map[string]string{"status": "error", "error": err.Error()})
		fmt.Fprintln(os.Stderr, err)
		return askhuman.ExitError
	}
	return telegram.Run(args, os.Stdin, os.Stdout)
}

func printVersion() int {
	info, err := buildinfo.Fingerprint()
	if err != nil {
		return commandError(err)
	}
	err = json.NewEncoder(os.Stdout).Encode(struct {
		buildinfo.Info
		ledger.Versions
		Capabilities []string `json:"capabilities"`
	}{info, ledger.CompiledVersions(), []string{"mcp", bridgewire.LinkCapability, bridgewire.RenewCapability, "receiver", "request", "wait"}})
	if err != nil {
		return commandError(err)
	}
	return 0
}

func commandError(err error) int {
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"status": "error", "error": err.Error()})
	fmt.Fprintln(os.Stderr, err)
	return askhuman.ExitError
}

// stty 作用于当前终端（stdin），返回其标准输出。
func stty(args ...string) (string, error) {
	c := exec.Command("stty", args...)
	c.Stdin = os.Stdin
	out, err := c.Output()
	return string(out), err
}

func hostEnv(args []string) *askhuman.Env {
	host, _ := os.Hostname()
	cwd, _ := os.Getwd()
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	// 字符设备（如 /dev/null）不一定是终端：再要求 stty 能读取设置。
	tty := func() bool {
		fi, err := os.Stdin.Stat()
		if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
			return false
		}
		_, err = stty("-g")
		return err == nil
	}
	stdin := bufio.NewReader(os.Stdin)
	readLine := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		s, err := stdin.ReadString('\n')
		if err != nil && s == "" {
			return "", err
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	e := &askhuman.Env{
		Args: args, Stdin: stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Getenv: os.Getenv, Environ: os.Environ, Run: askhuman.ExecRunner,
		Hostname: host, Cwd: cwd, Exe: exe, IsTTY: tty,
		ReadLine: readLine,
		ReadSecret: func(prompt string) (string, error) {
			defer fmt.Fprintln(os.Stderr)
			return askhuman.ReadSecretWith(prompt, stty, readLine)
		},
		Spawn:  askhuman.SpawnForeground,
		Ledger: bridgeledger.Recorder{},
	}
	e.Ancestors = askhuman.LiveAncestors(e.Run)
	return e
}
