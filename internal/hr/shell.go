package hr

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var plainWord = regexp.MustCompile(`^[\w@%+=:,./-]+$`)

// quote 把一个参数写成 shell 中的一个单词。
func quote(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func quoteAll(words []string) string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = quote(w)
	}
	return strings.Join(out, " ")
}

// splitWords 按 shell 的引号规则拆分命令，不展开变量。
func splitWords(s string) (out []string, err error) {
	var word strings.Builder
	open := false // 正在拼一个单词，可能为空
	flush := func() {
		if open {
			out = append(out, word.String())
			word.Reset()
			open = false
		}
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case ' ', '\t', '\r', '\n':
			flush()
		case '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, errors.New(textQuote)
			}
			word.WriteString(s[i+1 : i+1+end])
			i, open = i+1+end, true
		case '"':
			open = true
			for i++; ; i++ {
				if i >= len(s) {
					return nil, errors.New(textQuote)
				}
				if s[i] == '"' {
					break
				}
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte(`"\$`+"`\n", s[i+1]) >= 0 {
					i++
				}
				word.WriteByte(s[i])
			}
		case '\\':
			if i++; i >= len(s) {
				return nil, errors.New(textQuote)
			}
			word.WriteByte(s[i])
			open = true
		default:
			word.WriteByte(c)
			open = true
		}
	}
	flush()
	return out, nil
}

// ownProgram 是 hook 和恢复脚本中使用的 hr 绝对路径。保留安装入口的链接，升级后仍然有效。
func ownProgram() (string, error) {
	path := os.Args[0]
	if filepath.Base(path) != "hr" || !strings.Contains(path, "/") {
		path = which("hr")
	}
	if path == "" {
		return "", problem(textNoSelf)
	}
	return filepath.Abs(path)
}
