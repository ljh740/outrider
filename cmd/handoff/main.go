// Command handoff 只提供交接台账、路由和协作命令。
package main

import (
	"context"
	"os"
	"time"

	"github.com/ljh740/outrider/internal/cli"
	"github.com/ljh740/outrider/internal/hcrun"
)

func main() {
	host, _ := os.Hostname()
	cwd, _ := os.Getwd()
	os.Exit(cli.Main(context.Background(), cli.Env{
		Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Getenv: os.Getenv, Runner: hcrun.Exec{Timeout: 11 * time.Minute}, Hostname: host, Cwd: cwd, Now: time.Now,
	}))
}
