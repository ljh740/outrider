// Package guides 是技能、角色卡和规则的唯一来源，随程序发布。
package guides

import "embed"

//go:embed skill cards
var Files embed.FS
