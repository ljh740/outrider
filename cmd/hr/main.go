// Command hr 在 Herdr App 中按角色启动、复用和检查 agent 会话。
package main

import (
	"os"

	"github.com/ljh740/outrider/internal/hr"
)

func main() { os.Exit(hr.Main(os.Args[1:])) }
