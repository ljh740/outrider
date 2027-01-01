// Package jsonedit 在 JSON 文本中加入或删去一项，其余字节保持不变，因此不会重排用户的配置。
package jsonedit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
)

// 面向用户的文字。
const (
	textTop       = "顶层"
	textNotObject = "%s 不是对象"
	textRepeated  = "%s 重复出现"
	textType      = "%s 的类型不符"
)

// Mismatch 说明已有内容的结构与预期不同，不能修改。
type Mismatch string

func (m Mismatch) Error() string { return string(m) }

type child struct {
	key             string
	start, at, stop int // 成员起点、值的起点、终点
}

func skip(text string, i int) int {
	for strings.IndexByte(" \t\r\n", text[i]) >= 0 {
		i++
	}
	return i
}

// end 返回 i 处的值的终点。文本已确认是合法的 JSON。
func end(text string, i int, v any) int {
	d := json.NewDecoder(strings.NewReader(text[i:]))
	if err := d.Decode(v); err != nil {
		panic(err)
	}
	return i + int(d.InputOffset())
}

// children 列出 i 处对象或数组的成员，并返回右括号的位置。
func children(text string, i int) (out []child, last int) {
	object := text[i] == '{'
	for i = skip(text, i+1); text[i] != '}' && text[i] != ']'; {
		c := child{start: i, at: i}
		if object {
			c.at = skip(text, skip(text, end(text, i, &c.key))+1)
		}
		var raw json.RawMessage
		c.stop = end(text, c.at, &raw)
		out = append(out, c)
		if i = skip(text, c.stop); text[i] == ',' {
			i = skip(text, i+1)
		}
	}
	return out, i
}

func name(path []string) string {
	if len(path) == 0 {
		return textTop
	}
	return strings.Join(path, ".")
}

// descend 沿已有的键向下走，返回容器位置和尚不存在的键。
func descend(text string, path []string) (pos int, left []string, err error) {
	if !json.Valid([]byte(text)) {
		return 0, nil, Mismatch(fmt.Sprintf(textType, textTop))
	}
	pos, left = skip(text, 0), path
	for len(left) > 0 {
		if text[pos] != '{' {
			return 0, nil, Mismatch(fmt.Sprintf(textNotObject, name(path[:len(path)-len(left)])))
		}
		found, at := 0, 0
		list, _ := children(text, pos)
		for _, c := range list {
			if c.key == left[0] {
				found, at = found+1, c.at
			}
		}
		if found > 1 {
			return 0, nil, Mismatch(fmt.Sprintf(textRepeated, left[0]))
		}
		if found == 0 {
			break
		}
		pos, left = at, left[1:]
	}
	return pos, left, nil
}

func opening(key string) byte {
	if key == "" {
		return '['
	}
	return '{'
}

func marshal(v any, indent string) string {
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	e.SetIndent("", indent)
	if err := e.Encode(v); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(out.String(), "\n")
}

var indented = regexp.MustCompile(`\n([ \t]+)\S`)

// Insert 在 path 处的对象中加入 key。key 为空时加到该处数组的末尾。
// 返回新文本、加入的片段，以及顺带新建的容器路径，由外到内排列。
func Insert(text string, path []string, key string, value any) (out, piece string, made [][]string, err error) {
	pos, left, err := descend(text, path)
	if err != nil {
		return "", "", nil, err
	}
	depth := len(path) - len(left) + 1
	made = [][]string{}
	for n := range left {
		made = append(made, path[:depth+n])
	}
	if len(left) > 0 {
		if key == "" {
			value = []any{value}
		} else {
			value = map[string]any{key: value}
		}
		for i := len(left) - 1; i > 0; i-- {
			value = map[string]any{left[i]: value}
		}
		key = left[0]
	}
	if text[pos] != opening(key) {
		return "", "", nil, Mismatch(fmt.Sprintf(textType, name(path)))
	}
	unit := "  "
	if m := indented.FindStringSubmatch(text); m != nil {
		unit = m[1]
	}
	inner := "\n" + strings.Repeat(unit, depth)
	body := strings.ReplaceAll(marshal(value, unit), "\n", inner)
	if key != "" {
		body = marshal(key, "") + ": " + body
	}
	at := pos + 1
	if items, _ := children(text, pos); len(items) > 0 {
		at, piece = items[len(items)-1].stop, ","+inner+body
	} else {
		piece = inner + body + "\n" + strings.Repeat(unit, depth-1)
	}
	return text[:at] + piece + text[at:], piece, made, nil
}

// Set 把 path 处的值设为 value，没有时加入。途中缺少的对象一并建立。
func Set(text string, path []string, value any) (string, error) {
	pos, left, err := descend(text, path)
	if err != nil {
		return "", err
	}
	if len(left) > 0 {
		text, _, _, err = Insert(text, path[:len(path)-1], path[len(path)-1], value)
		return text, err
	}
	var old json.RawMessage
	stop := end(text, pos, &old)
	// 新值的缩进与所在的行一致。
	line := text[strings.LastIndexByte(text[:pos], '\n')+1 : pos]
	indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	unit := "  "
	if m := indented.FindStringSubmatch(text); m != nil {
		unit = m[1]
	}
	return text[:pos] + strings.ReplaceAll(marshal(value, unit), "\n", "\n"+indent) + text[stop:], nil
}

// Remove 删去 path 处内容相同的一项。找不到时第二个返回值为 false。
func Remove(text string, path []string, key string, value any) (string, bool) {
	pos, left, err := descend(text, path)
	if err != nil || len(left) > 0 || text[pos] != opening(key) {
		return text, false
	}
	var want any
	if err := json.Unmarshal([]byte(marshal(value, "")), &want); err != nil {
		return text, false
	}
	items, last := children(text, pos)
	for n, c := range items {
		var have any
		if c.key != key || json.Unmarshal([]byte(text[c.at:c.stop]), &have) != nil || !reflect.DeepEqual(have, want) {
			continue
		}
		switch {
		case n+1 < len(items):
			return text[:c.start] + text[items[n+1].start:], true
		case n > 0:
			return text[:items[n-1].stop] + text[c.stop:], true
		default:
			return text[:pos+1] + text[last:], true
		}
	}
	return text, false
}

// Prune 由内到外删去仍为空的容器。只处理 made 中列出的，用户自己的空配置不动。
func Prune(text string, made [][]string) string {
	for i := len(made) - 1; i >= 0; i-- {
		path := made[i]
		for _, empty := range []any{map[string]any{}, []any{}} {
			text, _ = Remove(text, path[:len(path)-1], path[len(path)-1], empty)
		}
	}
	return text
}
