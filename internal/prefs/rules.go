package prefs

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// 决定哪些偏好可以离开本机。只放行明确认识的内容，其余一律不带出，也不接受导入。

// name 是字体、主题、布局和面板名，可含中文，不含路径分隔符。
const name = `[\p{L}\p{N}][\p{L}\p{N}_ .+-]{0,63}`

type rule func(v any) bool

func whole(pattern string) *regexp.Regexp { return regexp.MustCompile(`\A(?:` + pattern + `)\z`) }

func matches(pattern string) rule {
	re := whole(pattern)
	return func(v any) bool {
		s, ok := v.(string)
		return ok && re.MatchString(s)
	}
}

func number(low, high float64) rule {
	return func(v any) bool {
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		f, err := n.Float64()
		return err == nil && low <= f && f <= high
	}
}

func flag(v any) bool { _, ok := v.(bool); return ok }

func oneOf(values ...string) rule {
	return func(v any) bool { s, ok := v.(string); return ok && slices.Contains(values, s) }
}

var (
	isName  = matches(name)
	isColor = matches(`#(?:[0-9A-Fa-f]{6}|[0-9A-Fa-f]{8})`)
	// colorNames 是 App 定义的主题颜色名。
	colorNames = func() []string {
		out := strings.Fields(`background canvas chrome surface popover raised hover selected border input foreground muted dim accent accent_foreground
			solid solid_foreground selection working blocked done idle unknown`)
		for i := range 16 {
			out = append(out, fmt.Sprint("ansi", i))
		}
		return out
	}()
	isColorName = oneOf(colorNames...)
)

func color(v any) bool { return isColor(v) || isColorName(v) }

// each 要求 v 是对象，并且每一项都符合 f。
func each(v any, f func(key string, value any) bool) bool {
	all, ok := v.(map[string]any)
	for k, x := range all {
		ok = ok && f(k, x)
	}
	return ok
}

func theme(v any) bool {
	all, _ := v.(map[string]any)
	return isName(v) || len(all) > 0 && each(v, func(k string, x any) bool { return (k == "light" || k == "dark") && isName(x) })
}

// core、wsl、worktrees、声音文件、更新、遥测与具体机器或本机选择有关，布局选项由各布局自行定义，都不在其中。
var settingRules = map[string]rule{
	"zoom": number(0.5, 3), "font": isName, "ui_font": isName, "font_size": number(4, 100),
	"font_weight": number(100, 900), "font_weight_bold": number(100, 900), "font_ligatures": flag,
	"terminal_line_height": number(0.8, 2), "terminal_cell_width": number(0.8, 2), "terminal_scroll_speed": number(0.1, 5),
	"terminal_rtl": flag, "minimum_contrast": number(0, 21), "pane_scrollbars": flag, "copy_on_select": flag,
	"option_as_alt": func(v any) bool { return flag(v) || oneOf("left", "right", "both", "none")(v) },
	"appearance":    oneOf("light", "dark"), "theme": theme,
}

// nested 中的对象按内部的每一项比较和合并。
var nested = []string{"sounds", "colors"}

// item 是一项偏好的位置：Group 中的 Name，Group 为空时是顶层的 Name。
type item struct{ Group, Name string }

func (i item) path() []string {
	if i.Group == "" {
		return []string{i.Name}
	}
	return []string{i.Group, i.Name}
}

// flatten 把 settings.json 逐项列出。
func flatten(value map[string]any) map[item]any {
	out := map[item]any{}
	for key, v := range value {
		if inner, ok := v.(map[string]any); ok && slices.Contains(nested, key) {
			for k, x := range inner {
				out[item{key, k}] = x
			}
		} else {
			out[item{"", key}] = v
		}
	}
	return out
}

func setting(i item, value any) bool {
	switch i.Group {
	case "":
		r := settingRules[i.Name]
		return r != nil && r(value)
	case "sounds":
		return i.Name == "enabled" && flag(value)
	}
	return i.Group == "colors" && isColorName(i.Name) && color(value)
}

var (
	section   = whole(`global|terminal|(?:layout|mod):` + name)
	combo     = whole(`[\x21-\x7e]{1,40}`)
	direction = oneOf("left", "right", "up", "down")
	index     = number(1, 99)
	pixels    = number(-10000, 10000)
	blocks    = oneOf("sidebar", "tabs", "main") // App 自带布局中的区块
)

// command 是一个 App 命令可以带的参数。short 可用 "命令:值" 简写。
type command struct {
	short string
	args  map[string]rule
}

// commands 是不启动程序、不输入文本、不含本机 ID 的 App 命令。
var commands = func() map[string]command {
	out := map[string]command{}
	for _, c := range strings.Fields(`terminal space.new space.close space.rename space.next space.prev tab.new tab.close tab.rename tab.settle
		tab.unsettle tab.next tab.prev pane.close pane.zoom pane.rename terminal.select_all terminal.clear_selection terminal.copy
		terminal.paste terminal.paste_image terminal.search agent.next agent.prev layout.reset overlay.close app.help app.welcome
		app.whats_new app.palette app.check_updates app.reset app.zoom_in app.zoom_out app.zoom_reset app.restart app.quit app.hide
		app.hide_others app.show_all window.close window.minimize window.maximize`) {
		out[c] = command{}
	}
	add := func(names, short string, args map[string]rule) {
		for _, c := range strings.Fields(names) {
			out[c] = command{short, args}
		}
	}
	add("space.select tab.select agent.select", "index", map[string]rule{"index": index})
	add("tab.move", "index", map[string]rule{"index": index, "by": number(-99, 99)})
	add("pane.split pane.go pane.swap", "direction", map[string]rule{"direction": direction})
	add("pane.resize", "direction", map[string]rule{"direction": direction, "px": pixels})
	add("terminal.adjust_selection", "direction", map[string]rule{
		"direction": oneOf("left", "right", "up", "down", "page_up", "page_down", "home", "end", "line_start", "line_end")})
	add("terminal.scroll", "lines", map[string]rule{"lines": pixels, "pages": number(-100, 100), "to": oneOf("top", "bottom")})
	add("layout.switch app.theme mod.open", "name", map[string]rule{"name": isName})
	add("layout.toggle layout.show layout.hide", "id", map[string]rule{"id": blocks})
	add("layout.resize", "id", map[string]rule{"id": blocks, "px": pixels, "weight": pixels})
	add("app.settings", "section", map[string]rule{"section": oneOf("look", "machines", "alerts", "updates", "privacy", "keyboard")})
	return out
}()

var (
	panelCommand = whole(`[a-z][a-z0-9_-]{0,63}\.[a-z0-9][a-z0-9_-]{0,63}`)
	// appGroups 是 App 自己的命令分组，其中的命令必须在 commands 中。
	appGroups  = strings.Fields("space tab pane terminal agent layout mod overlay app window clipboard machine")
	controlKey = whole(`send:(?:\x1b(?:[@-Za-z\\\]^_\x7f]|[\[O][0-9;]{0,12}[A-Za-z~])|[\x00-\x1a\x1c-\x1f\x7f])`)
	integer    = whole(`-?[0-9]{1,5}`)
)

// binding 判断快捷键能否同步。Group 是它的作用范围，Name 是按键。
func binding(i item, action any) bool {
	if !section.MatchString(i.Group) || !combo.MatchString(i.Name) {
		return false
	}
	var cmd string
	args := map[string]any{}
	switch a := action.(type) {
	case nil:
		return true
	case map[string]any:
		if !each(a, func(k string, _ any) bool { return k == "command" || k == "args" }) {
			return false
		}
		given, has := a["args"]
		var isText, isObject bool
		cmd, isText = a["command"].(string)
		args, isObject = given.(map[string]any)
		if !isText || has && !isObject {
			return false
		}
	case string:
		if strings.HasPrefix(a, "send:") {
			return controlKey.MatchString(a) // 只允许一个控制键，不允许文本
		}
		var value string
		var short bool
		if cmd, value, short = strings.Cut(a, ":"); short {
			key := commands[cmd].short
			if key == "" {
				return false
			}
			args[key] = value
			if integer.MatchString(value) {
				args[key] = json.Number(value)
			}
		}
	default:
		return false
	}
	known, ok := commands[cmd]
	if !ok {
		group, _, _ := strings.Cut(cmd, ".")
		return len(args) == 0 && panelCommand.MatchString(cmd) && !slices.Contains(appGroups, group)
	}
	return each(args, func(k string, v any) bool { return known.args[k] != nil && known.args[k](v) })
}

// themeFile 判断主题是否只有颜色，只有这样的主题才能同步。
func themeFile(v map[string]any) bool {
	ansi, _ := v["ansi"].([]any)
	return v["background"] != nil && v["foreground"] != nil && len(ansi) == 16 && !slices.ContainsFunc(ansi, func(x any) bool { return !isColor(x) }) &&
		each(v, func(k string, x any) bool {
			switch k {
			case "ansi":
				return true
			case "colors":
				return each(x, func(k string, x any) bool { return isColorName(k) && color(x) })
			case "background", "foreground", "selection", "cursor":
				return isColor(x)
			}
			return false
		})
}
