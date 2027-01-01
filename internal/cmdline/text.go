package cmdline

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// Clean 把不可打印的字符写成 \x1b 这样的转义。文件名和文件内容可能来自他人，不能让它们控制终端。
func Clean(s string) string {
	var out strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			out.WriteRune(r)
		} else {
			q := strconv.QuoteRune(r)
			out.WriteString(q[1 : len(q)-1])
		}
	}
	return out.String()
}

// Lines 是已经处理好、可以包含换行的文字。
type Lines string

// Keep 保留 s 的换行，逐行处理其余内容。
func Keep(s string) Lines {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = Clean(lines[i])
	}
	return Lines(strings.Join(lines, "\n"))
}

// Composed 标记由程序自己排版的错误，其中的换行保留。其他错误可能含有文件名，换行也要转义。
type Composed interface{ Composed() }

// Failure 返回可以显示的错误说明。
func Failure(err error) Lines {
	if _, own := err.(Composed); own {
		return Keep(err.Error())
	}
	if all, ok := err.(interface{ Unwrap() []error }); ok {
		var out []string
		for _, e := range all.Unwrap() {
			out = append(out, string(Failure(e)))
		}
		return Lines(strings.Join(out, "\n"))
	}
	return Lines(Clean(err.Error()))
}

// List 把各项分行列出，接在缩进两格的第一项之后。
func List(items []string) Lines {
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = Clean(s)
	}
	return Lines(strings.Join(out, "\n  "))
}

// Textf 与 fmt.Sprintf 相同，但会处理参数中的控制字符。format 中的换行和 Lines 保持不变。
func Textf(format string, args ...any) string {
	clean := make([]any, len(args))
	for i, a := range args {
		switch a := a.(type) {
		case string:
			clean[i] = Clean(a)
		case error:
			clean[i] = Failure(a)
		default:
			clean[i] = a
		}
	}
	return fmt.Sprintf(format, clean...)
}

// Sayf 输出 Textf 的结果。
func Sayf(format string, args ...any) { fmt.Print(Textf(format, args...)) }
