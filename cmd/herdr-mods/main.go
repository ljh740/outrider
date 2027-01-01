// Command herdr-mods 安装、更新和移除 Herdr App 面板。
package main

import (
	"os"

	"github.com/ljh740/outrider/internal/mods"
)

func main() { os.Exit(mods.Main()) }
