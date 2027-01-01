package hv

import (
	"fmt"
	"strconv"
	"strings"
)

// usageError 是用法错误的完整说明，退出码为 2。
type usageError string

func (e usageError) Error() string { return string(e) }

// flags 描述一个命令接受的选项。选项可以出现在任意位置，名称必须完整。
type flags struct {
	usage string
	bools map[string]*bool
	texts map[string]*string
	ints  map[string]*int
}

func (f flags) fail(format string, args ...any) error {
	first, _, _ := strings.Cut(f.usage, "\n")
	return usageError(first + "\nhv: " + fmt.Sprintf(format, args...) + "\n")
}

// parse 返回位置参数，数量须在 least 与 most 之间。遇到帮助时输出说明并以 0 结束。
func (f flags) parse(args []string, least, most int) (rest []string, err error) {
	set := func(name string, value func() (string, bool)) error {
		if name == "-h" || name == "--help" {
			fmt.Println(strings.TrimSpace(f.usage))
			return exit(0)
		}
		if b := f.bools[name]; b != nil {
			*b = true
			return nil
		}
		text, number := f.texts[name], f.ints[name]
		if text == nil && number == nil {
			return f.fail(textUnknownOption, name)
		}
		v, ok := value()
		if !ok {
			return f.fail(textNeedValue, name)
		}
		if text != nil {
			*text = v
		} else if *number, err = strconv.Atoi(v); err != nil {
			return f.fail(textNeedNumber, name)
		}
		return nil
	}
	for i := 0; i < len(args); i++ {
		next := func() (string, bool) {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") && len(args[i+1]) > 1 && !isNumber(args[i+1]) {
				return "", false
			}
			i++
			return args[i], true
		}
		arg := args[i]
		switch {
		case arg == "--":
			rest = append(rest, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(arg, "--"):
			name, value, joined := strings.Cut(arg, "=")
			if joined {
				if f.bools[name] != nil || name == "--help" {
					return nil, f.fail(textNoValue, name)
				}
				next = func() (string, bool) { return value, true }
			}
			if err := set(name, next); err != nil {
				return nil, err
			}
		case len(arg) > 1 && arg[0] == '-': // 单字母选项可以连写，取值的写在最后
			for n := 1; n < len(arg); n++ {
				name := "-" + arg[n:n+1]
				value := next
				if f.bools[name] == nil && name != "-h" && n+1 < len(arg) {
					joined := strings.TrimPrefix(arg[n+1:], "=")
					value, n = func() (string, bool) { return joined, true }, len(arg)
				}
				if err := set(name, value); err != nil {
					return nil, err
				}
			}
		default:
			rest = append(rest, arg)
		}
	}
	if len(rest) < least {
		return nil, f.fail(textTooFew)
	}
	if len(rest) > most {
		return nil, f.fail(textTooMany, rest[most])
	}
	return rest, nil
}

func isNumber(s string) bool { _, err := strconv.ParseFloat(s, 64); return err == nil }
