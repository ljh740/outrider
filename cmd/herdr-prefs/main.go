// Command herdr-prefs 导出和导入 Herdr App 的非敏感偏好。
package main

import (
	"os"

	"github.com/ljh740/outrider/internal/prefs"
)

func main() { os.Exit(prefs.Main()) }
