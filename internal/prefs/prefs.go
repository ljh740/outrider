// Package prefs 导出和导入 Herdr App 的非敏感偏好。默认只预览，逐项比较后写入，不覆盖本机改动。
package prefs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/ljh740/outrider/internal/buildinfo"
	"github.com/ljh740/outrider/internal/cmdline"
	"github.com/ljh740/outrider/internal/jsonedit"
	"github.com/ljh740/outrider/internal/txn"
)

const (
	tool         = "herdr-prefs"
	settingsFile = "settings.json"
	keysFile     = "keys.json"
)

// parse 读取 JSON 对象，文件不存在时为空对象。数字保留原来的写法。
func parse(data []byte, where string) (map[string]any, error) {
	if data == nil {
		return map[string]any{}, nil
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, txn.Problemf(textNotJSON, where, err)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return nil, txn.Problemf(textNotJSON, where, err)
	}
	all, ok := v.(map[string]any)
	if !ok {
		return nil, txn.Problemf(textNotObject, where)
	}
	return all, nil
}

// label 显示一项的名称。名称可能来自他人的文件，去掉控制字符。
func label(parts ...string) string {
	var out []rune
	for _, r := range strings.Join(parts, " ") {
		if !unicode.IsPrint(r) {
			r = '?'
		}
		if out = append(out, r); len(out) == 200 {
			break
		}
	}
	return string(out)
}

func encode(v any, indent string) []byte {
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	e.SetIndent("", indent)
	if err := e.Encode(v); err != nil {
		panic(err) // 只编码解析过的 JSON
	}
	return out.Bytes()
}

// bindings 把 keys.json 逐项列出。
func bindings(keys map[string]any, where string) (map[item]any, error) {
	out := map[item]any{}
	for group, v := range keys {
		all, ok := v.(map[string]any)
		if !ok {
			return nil, txn.Problemf(textSection, where, label(group))
		}
		for combo, action := range all {
			out[item{group, combo}] = action
		}
	}
	return out, nil
}

func compare(a, b item) int { return slices.Compare(a.path(), b.path()) }

func sorted[V any](m map[item]V) []item { return slices.SortedFunc(maps.Keys(m), compare) }

// nest 是 flatten 和 bindings 的逆操作。
func nest(flat map[item]any) map[string]any {
	out := map[string]any{}
	for i, v := range flat {
		if i.Group == "" {
			out[i.Name] = v
			continue
		}
		inner, ok := out[i.Group].(map[string]any)
		if !ok {
			inner = map[string]any{}
			out[i.Group] = inner
		}
		inner[i.Name] = v
	}
	return out
}

var validName = whole(name)

func themePath(name string) (string, error) {
	if !validName.MatchString(name) {
		return "", txn.Problemf(textBadName, name)
	}
	return "themes/" + name + ".json", nil
}

// readTheme 核对主题只有颜色，返回统一格式的内容。
func readTheme(data []byte, where string) ([]byte, error) {
	v, err := parse(data, where)
	if err != nil {
		return nil, err
	}
	if !themeFile(v) {
		return nil, txn.Problemf(textBadTheme, where)
	}
	return encode(v, "  "), nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func openApp() (*txn.Store, error) {
	s, err := txn.OpenApp(tool)
	if err == nil && !isDir(s.Root) {
		err = txn.Problemf(textNoApp, s.Root)
	}
	return s, err
}

// 导出

func export(ctx context.Context, to string, themes []string, replace, apply bool) error {
	app, err := openApp()
	if err != nil {
		return err
	}
	out, err := txn.Open(tool, to)
	if err != nil {
		return err
	}
	if txn.Overlaps(out.Root, app.Root) {
		return txn.Problem(textOverlap)
	}
	files, skipped, err := exported(app, themes)
	if err != nil {
		return err
	}
	if len(skipped) > 0 {
		fmt.Println(textSkipped)
		for _, s := range skipped {
			cmdline.Sayf("  %s\n", s)
		}
	}
	var changes []txn.Change
	return out.Execute(apply, func() (bool, error) {
		changes = nil
		var taken []string
		for _, rel := range slices.Sorted(maps.Keys(files)) {
			old, err := out.Read(rel)
			if err != nil {
				return false, err
			}
			if old != nil && bytes.Equal(old, files[rel]) {
				continue
			}
			if old != nil {
				taken = append(taken, filepath.Join(out.Root, rel))
			}
			changes = append(changes, txn.Change{Path: rel, Old: old, New: files[rel], Mode: 0o644})
		}
		if len(taken) > 0 && !replace {
			return false, txn.Problemf(textTaken, cmdline.List(taken))
		}
		if len(changes) == 0 {
			fmt.Println(textNothing)
			return false, nil
		}
		out.Show(changes)
		return true, nil
	}, func() error {
		if _, err := out.Commit(ctx, changes, nil, textExport); err != nil {
			return err
		}
		cmdline.Sayf(textExported, out.Root)
		return nil
	})
}

// exported 返回可以导出的文件，以及不导出的各项的名称。
func exported(app *txn.Store, themes []string) (files map[string][]byte, skipped []string, err error) {
	settings, keys, err := local(app)
	if err != nil {
		return nil, nil, err
	}
	files = map[string][]byte{}
	for _, part := range []struct {
		file string
		all  map[item]any
		ok   func(item, any) bool
	}{{settingsFile, settings.items, setting}, {keysFile, keys.items, binding}} {
		kept := map[item]any{}
		for _, i := range sorted(part.all) {
			if part.ok(i, part.all[i]) {
				kept[i] = part.all[i]
			} else {
				skipped = append(skipped, label(append([]string{part.file}, i.path()...)...))
			}
		}
		if len(kept) > 0 {
			files[part.file] = encode(nest(kept), "  ")
		}
	}
	for _, name := range themes {
		rel, err := themePath(name)
		if err != nil {
			return nil, nil, err
		}
		data, err := app.Read(rel)
		if err != nil {
			return nil, nil, err
		}
		if data == nil {
			return nil, nil, txn.Problemf(textNoFile, filepath.Join(app.Root, rel))
		}
		if files[rel], err = readTheme(data, rel); err != nil {
			return nil, nil, err
		}
	}
	return files, skipped, nil
}

// prefs 是 settings.json 或 keys.json 的原文和其中的各项。
type prefs struct {
	text  []byte
	items map[item]any
}

// local 读取目录中的 settings.json 和 keys.json。
func local(s *txn.Store) (settings, keys prefs, err error) {
	for _, part := range []struct {
		to   *prefs
		file string
	}{{&settings, settingsFile}, {&keys, keysFile}} {
		if part.to.text, err = s.Read(part.file); err != nil {
			return
		}
		var all map[string]any
		if all, err = parse(part.to.text, part.file); err != nil {
			return
		}
		if part.file == settingsFile {
			part.to.items = flatten(all)
		} else if part.to.items, err = bindings(all, part.file); err != nil {
			return
		}
	}
	return
}

// 导入

// wanted 是各目录合并后的内容，后面的目录覆盖前面的。
type wanted struct {
	settings, keys map[item]any
	themes         map[string][]byte
}

// load 依次读取各目录。任何不认识或不安全的内容都会使整个导入失败。
func load(folders []string) (*wanted, error) {
	w := &wanted{map[item]any{}, map[item]any{}, map[string][]byte{}}
	var bad []string
	for _, folder := range folders {
		src, err := txn.Open(tool, folder)
		if err != nil {
			return nil, err
		}
		if !isDir(src.Root) {
			return nil, txn.Problemf(textNoFolder, folder)
		}
		settings, keys, err := local(src)
		if err != nil {
			return nil, fmt.Errorf("%s：%w", folder, err)
		}
		for _, part := range []struct {
			file  string
			found map[item]any
			all   map[item]any
			ok    func(item, any) bool
		}{{settingsFile, settings.items, w.settings, setting}, {keysFile, keys.items, w.keys, binding}} {
			for _, i := range sorted(part.found) {
				part.all[i] = part.found[i]
				if !part.ok(i, part.found[i]) {
					bad = append(bad, label(append([]string{folder + "/" + part.file}, i.path()...)...))
				}
			}
		}
		themes, err := os.ReadDir(filepath.Join(src.Root, "themes"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		found := len(settings.items) + len(keys.items)
		for _, t := range themes {
			name, ok := strings.CutSuffix(t.Name(), ".json")
			if !ok {
				continue
			}
			found++
			rel, err := themePath(name)
			if err != nil {
				return nil, err
			}
			data, err := src.Read(rel)
			if err != nil {
				return nil, err
			}
			if w.themes[rel], err = readTheme(data, folder+"/"+rel); err != nil {
				return nil, err
			}
		}
		if _, err := os.Lstat(filepath.Join(src.Root, "layouts")); err == nil {
			cmdline.Sayf(textLayouts, label(folder))
		}
		if found == 0 {
			return nil, txn.Problemf(textNoPrefs, folder)
		}
	}
	if len(bad) > 0 {
		return nil, txn.Problemf(textRejected, cmdline.List(bad))
	}
	return w, nil
}

// imported 是历次导入的值，用来判断本机后来有没有改过。
type imported struct {
	Settings []saved `json:"settings"`
	Keys     []saved `json:"keys"`
	Themes   []saved `json:"themes"`
}

type saved struct {
	Path  []string `json:"path"`
	Value any      `json:"value"`
}

func load1(list []saved) map[item]any {
	out := map[item]any{}
	for _, s := range list {
		if len(s.Path) == 1 {
			out[item{"", s.Path[0]}] = s.Value
		} else if len(s.Path) == 2 {
			out[item{s.Path[0], s.Path[1]}] = s.Value
		}
	}
	return out
}

// add 把这次导入的值并入记录。
func add(list []saved, now map[item]any) []saved {
	all := load1(list)
	maps.Copy(all, now)
	out := []saved{}
	for _, i := range sorted(all) {
		out = append(out, saved{i.path(), all[i]})
	}
	return out
}

func history(s *txn.Store) (h imported, err error) {
	state, err := s.State()
	if err == nil && state.Data != nil {
		d := json.NewDecoder(bytes.NewReader(state.Data))
		d.UseNumber()
		err = d.Decode(&h)
	}
	return h, err
}

// plain 把数字换成数值，14 和 14.0 是同一个值。
func plain(v any) any {
	var out any
	if err := json.Unmarshal(encode(v, ""), &out); err != nil {
		return v
	}
	return out
}

func same(a, b any) bool { return reflect.DeepEqual(plain(a), plain(b)) }

// merge 逐项三方比较：本机值等于上次导入的值时才算没有改动。返回需要写入的项，以及本机改过的项。
func merge(want, now, before map[item]any) (updates, conflicts []item) {
	for _, i := range sorted(want) {
		have, exists := now[i]
		if exists && same(have, want[i]) {
			continue
		}
		base, recorded := before[i]
		// 本机从未有过，或仍是上次导入的样子，才算没有改动。
		if exists != recorded || exists && !same(have, base) {
			conflicts = append(conflicts, i)
		}
		updates = append(updates, i)
	}
	return updates, conflicts
}

// plan 是一次导入的改动、新的记录和逐项说明。
type plan struct {
	changes []txn.Change
	next    imported
	notes   []string
}

func planImport(s *txn.Store, folders []string, replace bool) (*plan, error) {
	want, err := load(folders)
	if err != nil {
		return nil, err
	}
	before, err := history(s)
	if err != nil {
		return nil, err
	}
	settings, keys, err := local(s)
	if err != nil {
		return nil, err
	}
	p := &plan{next: before}
	var conflicts []string
	for _, part := range []struct {
		file string
		want map[item]any
		now  prefs
		base *[]saved
	}{{settingsFile, want.settings, settings, &p.next.Settings}, {keysFile, want.keys, keys, &p.next.Keys}} {
		updates, changed := merge(part.want, part.now.items, load1(*part.base))
		for _, i := range changed {
			conflicts = append(conflicts, label(append([]string{part.file}, i.path()...)...))
		}
		*part.base = add(*part.base, part.want)
		if len(updates) == 0 {
			continue
		}
		// 只改这几项，文件的其余内容不动。
		text := "{}\n"
		if part.now.text != nil {
			text = string(part.now.text)
		}
		for _, i := range updates {
			if text, err = jsonedit.Set(text, i.path(), part.want[i]); err != nil {
				return nil, txn.Problemf(textStructure, part.file, err)
			}
			p.notes = append(p.notes, fmt.Sprintf(textAssignment, label(append([]string{part.file}, i.path()...)...), bytes.TrimSpace(encode(part.want[i], ""))))
		}
		p.changes = append(p.changes, txn.Change{Path: part.file, Old: part.now.text, New: []byte(text), Mode: 0o644})
	}
	if err := p.themes(s, want.themes, &conflicts); err != nil {
		return nil, err
	}
	if len(conflicts) > 0 && !replace {
		return nil, txn.Problemf(textConflicts, cmdline.List(conflicts))
	}
	return p, nil
}

// themes 按整份内容比较主题，格式差异不算改动。比较和写入使用同一次读取的内容。
func (p *plan) themes(s *txn.Store, files map[string][]byte, conflicts *[]string) error {
	want, now, raw := map[item]any{}, map[item]any{}, map[string][]byte{}
	for rel, data := range files {
		v, err := parse(data, rel)
		if err != nil {
			return err
		}
		want[item{"", rel}] = v
		if raw[rel], err = s.Read(rel); err != nil {
			return err
		}
		if raw[rel] != nil {
			if now[item{"", rel}], err = parse(raw[rel], rel); err != nil {
				return err
			}
		}
	}
	updates, changed := merge(want, now, load1(p.next.Themes))
	for _, i := range changed {
		*conflicts = append(*conflicts, label(i.Name))
	}
	for _, i := range updates {
		p.changes = append(p.changes, txn.Change{Path: i.Name, Old: raw[i.Name], New: files[i.Name], Mode: 0o644})
	}
	p.next.Themes = add(p.next.Themes, want)
	return nil
}

func importPrefs(ctx context.Context, folders []string, replace, apply bool) error {
	s, err := openApp()
	if err != nil {
		return err
	}
	var p *plan
	return s.Execute(apply, func() (_ bool, err error) {
		if p, err = planImport(s, folders, replace); err != nil {
			return false, err
		}
		before, err := history(s)
		if err != nil {
			return false, err
		}
		if len(p.changes) == 0 && same(p.next, before) {
			fmt.Println(textNothing)
			return false, nil
		}
		for _, line := range p.notes {
			cmdline.Sayf("%s", cmdline.Keep(line))
		}
		s.Show(p.changes)
		return true, nil
	}, func() error {
		if _, err := s.Commit(ctx, p.changes, p.next, textImport); err != nil {
			return err
		}
		fmt.Println(textImported)
		return nil
	})
}

// Main 执行 herdr-prefs，返回退出码。
func Main() int { return txn.Main(tool, run) }

func run(ctx context.Context, args []string) (int, error) {
	if len(args) == 0 {
		return 2, cmdline.UsageError(textUsage)
	}
	if slices.Contains(args, "-h") || slices.Contains(args, "--help") {
		fmt.Print(textUsage)
		return 0, nil
	}
	action, args := args[0], args[1:]
	var to string
	var themes, from []string
	var replace, apply, keep bool
	p := cmdline.Spec{Usage: textUsage, Bools: map[string]*bool{}, Texts: map[string]*string{}, Lists: map[string]*[]string{}}
	need := ""
	switch action {
	case "-V", "--version":
		fmt.Println(tool, buildinfo.Current().Version)
		return 0, nil
	case "version":
	case "export":
		need = "--to"
		p.Texts["--to"], p.Lists["--theme"] = &to, &themes
		p.Bools["--replace"], p.Bools["--apply"] = &replace, &apply
	case "import":
		need = "--from"
		p.Lists["--from"] = &from
		p.Bools["--replace"], p.Bools["--apply"] = &replace, &apply
	case "rollback":
		p.Texts["--to"], p.Bools["--apply"] = &to, &apply
	case "recover":
		p.Texts["--to"], p.Bools["--keep-current"] = &to, &keep
	default:
		return 2, cmdline.Unknown(action, textUsage)
	}
	if err := p.Parse(args); err != nil {
		return 2, err
	}
	given := func(name string) bool {
		return slices.ContainsFunc(args, func(a string) bool { return a == name || strings.HasPrefix(a, name+"=") })
	}
	if need != "" && !given(need) {
		return 2, cmdline.UsageError(fmt.Sprintf(textNeeds, need) + "\n" + textUsage)
	}
	// 空路径会被当作当前目录。脚本中的变量为空时应当停下。
	if given("--to") && to == "" || slices.Contains(from, "") {
		return 2, cmdline.UsageError(fmt.Sprintf(textEmpty, cmp.Or(need, "--to")))
	}
	switch action {
	case "version":
		info, err := buildinfo.Fingerprint()
		if err != nil {
			return 1, err
		}
		return 0, json.NewEncoder(os.Stdout).Encode(info)
	case "export":
		return 0, export(ctx, to, themes, replace, apply)
	case "import":
		return 0, importPrefs(ctx, from, replace, apply)
	}
	s, err := txn.OpenApp(tool)
	if to != "" {
		s, err = txn.Open(tool, to)
	}
	if err != nil {
		return 1, err
	}
	if action == "rollback" {
		return 0, s.Rollback(ctx, apply)
	}
	return 0, s.RecoverCommand(keep)
}
