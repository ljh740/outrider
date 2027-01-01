// Package cmdline 解析命令的参数，供 hr、herdr-mods 和 herdr-prefs 共用。
package cmdline

import (
	"fmt"
	"strings"
)

// 面向用户的文字。
const (
	textUnknown = "不认识的参数 %s"
	textValue   = "%s 后面缺少值"
)

// UsageError 是命令的用法不对，退出码为 2。
type UsageError string

func (u UsageError) Error() string { return string(u) }
func (u UsageError) Composed()     {}

// Unknown 说明 name 不是这个命令的参数。
func Unknown(name, usage string) error {
	return UsageError(Textf(textUnknown, name) + "\n" + usage)
}

// Spec 列出一条命令的参数。选项可以写在任意位置，带值的选项也可写成 --名称=值。
type Spec struct {
	Usage string
	Bools map[string]*bool
	Texts map[string]*string
	Lists map[string]*[]string // 可以重复出现
	Words *[]string            // 其余的参数，nil 表示不接受
}

func (s Spec) Parse(args []string) error {
	for i := 0; i < len(args); i++ {
		name, value, joined := strings.Cut(args[i], "=")
		if b := s.Bools[args[i]]; b != nil {
			*b = true
			continue
		}
		text, list := s.Texts[name], s.Lists[name]
		if text == nil && list == nil {
			if strings.HasPrefix(args[i], "-") || s.Words == nil {
				return Unknown(args[i], s.Usage)
			}
			*s.Words = append(*s.Words, args[i])
			continue
		}
		if !joined {
			if i++; i >= len(args) {
				return UsageError(fmt.Sprintf(textValue, name) + "\n" + s.Usage)
			}
			value = args[i]
		}
		if text != nil {
			*text = value
		} else {
			*list = append(*list, value)
		}
	}
	return nil
}
