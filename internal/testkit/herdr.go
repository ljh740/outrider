package testkit

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Herdr 核对替身的输出：每个字段在真实程序中都存在，并且类型相同。替身与真实程序不一致时，用例通过不了真实环境。
// kind 是 shapes 中的一项。没有给出的字段不算错，null 表示没有。
func Herdr(kind string, v any) error {
	shape, ok := shapes[kind]
	if !ok {
		return fmt.Errorf("没有登记 %s 的类型", kind)
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var plain any
	if err := json.Unmarshal(data, &plain); err != nil {
		return err
	}
	return conform(kind, shape, plain)
}

type (
	object map[string]any // 字段与类型
	list   struct{ of any }
	dict   struct{ of any } // 键由用户决定
)

const (
	str  = "字符串"
	num  = "整数"
	flag = "布尔值"
	some = "任意"
)

// shapes 取自 hc 0.1.23 的 hc schema，以及隔离 Core 和 Herdr App 的实际输出。testdata/hc.json 是录下的样本。
var shapes = func() map[string]any {
	status := object{"app": str, "state": str, "msg": str, "title": str, "kind": str, "progress": num}
	terminal := object{"address": str, "argv": list{str}, "cols": num, "created_ms": num, "cwd": str, "die_with_parent": flag, "exit_code": num,
		"finished_ms": num, "first_message": some, "foreground": object{"argv": list{str}, "cwd": str, "name": str, "pid": num}, "identity": str, "keep": flag,
		"labels": dict{str}, "name": str, "notify": flag, "parent": str, "paste_gap_ms": num, "pid": num, "reason": str, "records": dict{status},
		"reported": flag, "rm": flag, "rows": num, "screen": str, "signal": num, "state": str, "status": status, "status_ms": num, "stop": str,
		"submit": str, "template": str, "title": str, "turn": num}
	machines := list{object{"id": str, "name": str, "host": str, "target": str, "session": str, "temporary": flag, "via": flag, "version": str,
		"state": str, "why": str, "since_ms": num, "keeps_running_after_logout": flag, "logout_linger_user": str}}
	return map[string]any{
		"hc get": terminal,
		// 与 hc get 不同，status 只是状态的名称。
		"hc ls": object{"hidden_finished": num, "terminals": list{object{"address": str, "agent": str, "cwd": str, "exit_code": num, "reason": str,
			"signal": num, "state": str, "status": str, "turn": num, "where": str}}},
		"hc machine ls": object{"machines": machines},
		"hc server status": object{"core": object{"id": str, "name": str}, "finished": num, "holder": some, "holders": list{some}, "installed_by": str,
			"keeps_running_after_logout": flag, "live": num, "logout_linger_user": str, "pid": num, "uptime_ms": num, "version": str},
		"terminal.list": object{"hidden_finished": num, "terminals": list{terminal}, "machines": machines},
		"herdr-app ls": object{"recent": list{object{"name": str, "folder": str}}, "spaces": list{object{"id": str, "name": str, "folder": str, "machine": str,
			"active": flag, "tabs": list{object{"id": str, "name": str, "active": flag, "settled": flag, "terminals": list{object{"terminal": str, "pane": str,
				"status": str, "app": str, "name": str, "sub_agents": list{some}}}}}}}},
	}
}()

// HCList 把 hc get 的结果换成 hc ls 中的一行。
func HCList(terminal map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"address", "cwd", "exit_code", "reason", "signal", "state", "turn"} {
		if v := terminal[k]; v != nil {
			out[k] = v
		}
	}
	if status, ok := terminal["status"].(map[string]any); ok && status["state"] != nil {
		out["status"] = status["state"]
	}
	return out
}

func conform(at string, shape, v any) error {
	if v == nil || shape == some {
		return nil
	}
	ok := false
	switch shape := shape.(type) {
	case string:
		switch x := v.(type) {
		case string:
			ok = shape == str
		case bool:
			ok = shape == flag
		case float64:
			ok = shape == num && x == math.Trunc(x)
		}
	case list:
		var all []any
		if all, ok = v.([]any); ok {
			for i, x := range all {
				if err := conform(fmt.Sprintf("%s[%d]", at, i), shape.of, x); err != nil {
					return err
				}
			}
		}
	case object, dict:
		var all map[string]any
		if all, ok = v.(map[string]any); ok {
			for k, x := range all {
				var of any
				if d, isDict := shape.(dict); isDict {
					of = d.of
				} else if of = shape.(object)[k]; of == nil {
					return fmt.Errorf("%s 中没有字段 %s", at, k)
				}
				if err := conform(at+"."+k, of, x); err != nil {
					return err
				}
			}
		}
	}
	if !ok {
		return fmt.Errorf("%s 的类型与真实程序不同：%s", at, strings.TrimSpace(fmt.Sprintf("%.80v", v)))
	}
	return nil
}
