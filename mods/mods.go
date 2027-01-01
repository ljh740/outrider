// Package panels 是 Herdr App 面板，随 herdr-mods 发布。panels.json 列出每个面板的文件。
package panels

import "embed"

//go:embed panels.json */*.js */mod.json */README.md */LICENSE*
var Files embed.FS
