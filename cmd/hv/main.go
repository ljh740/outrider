// Command hv 访问其他机器上的 Herdr 终端，并经 HC 连接执行命令。
package main

import (
	"os"

	"github.com/ljh740/outrider/internal/hv"
)

func main() { os.Exit(hv.Main(os.Args[1:])) }
