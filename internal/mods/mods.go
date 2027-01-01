// Package mods 安装、更新和移除 Herdr App 面板。默认只预览，只写入和删除自己登记过的文件。
package mods

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/buildinfo"
	"github.com/ljh740/outrider/internal/cmdline"
	"github.com/ljh740/outrider/internal/txn"
	panels "github.com/ljh740/outrider/mods"
)

const tool = "herdr-mods"

// entry 是面板的入口。安装时最后写入，移除时最先删除，App 不会加载到不完整的面板。
const entry = "main.js"

// App 会在面板目录中生成这些文件，它们不属于安装内容，也不代表用户改动。
var generated = []string{"gpui-kit.d.ts", "herdr.d.ts", "jsconfig.json", ".DS_Store"}

// panel 是清单中的一个面板。
type panel struct {
	Title   string   `json:"title"`
	License string   `json:"license"`
	Access  []string `json:"access"`
	Files   []string `json:"files"`
	content map[string][]byte
}

// source 读取程序中的面板。
func source() (map[string]panel, error) {
	var list struct {
		Panels map[string]panel `json:"panels"`
	}
	data, err := panels.Files.ReadFile("panels.json")
	if err == nil {
		err = json.Unmarshal(data, &list)
	}
	for name, p := range list.Panels {
		p.content = map[string][]byte{}
		for _, f := range p.Files {
			var e error
			p.content[f], e = panels.Files.ReadFile(path.Join(name, f))
			err = errors.Join(err, e)
		}
		list.Panels[name] = p
	}
	if err != nil {
		return nil, txn.Problemf(textNoCatalog, err)
	}
	return list.Panels, nil
}

// record 是已安装的一个面板，Files 的值是内容摘要。
type record struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"`
}

// files 按写入的顺序列出文件。
func (r record) files() []string {
	out := slices.DeleteFunc(slices.Sorted(maps.Keys(r.Files)), func(f string) bool { return f == entry })
	if _, ok := r.Files[entry]; ok {
		out = append(out, entry)
	}
	return out
}

type records struct {
	Panels map[string]record `json:"panels"`
	moved  error             // App 目录已换成另一个，不能按记录删除文件
}

func installed(s *txn.Store) (records, error) {
	r := records{}
	state, err := s.State()
	r.moved = s.SameRoot(state)
	if err == nil && state.Data != nil {
		err = json.Unmarshal(state.Data, &r)
	}
	if r.Panels == nil {
		r.Panels = map[string]record{}
	}
	return r, err
}

// pick 是命令行中选择面板的方式。
type pick struct {
	names     []string
	all       bool
	selection *string
}

func (p pick) choose(known []string) ([]string, error) {
	given := 0
	for _, used := range []bool{len(p.names) > 0, p.all, p.selection != nil} {
		if used {
			given++
		}
	}
	if given != 1 {
		return nil, txn.Problem(textOneWay)
	}
	names := p.names
	if p.all {
		names = known
	} else if p.selection != nil {
		var err error
		if names, err = readSelection(*p.selection); err != nil {
			return nil, err
		}
	}
	var out, unknown []string
	for _, n := range names {
		if !slices.Contains(known, n) {
			unknown = append(unknown, n)
		} else if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(unknown) > 0 && len(known) == 0 {
		return nil, txn.Problemf(textNoneLeft, strings.Join(unknown, "、"))
	}
	if len(unknown) > 0 {
		return nil, txn.Problemf(textUnknown, strings.Join(unknown, "、"), strings.Join(known, "、"))
	}
	return out, nil
}

// selection 是选择文件，可以放进个人配置仓库。
type selection struct {
	Schema int      `json:"schema"`
	Panels []string `json:"panels"`
}

func readSelection(file string) ([]string, error) {
	data, err := os.ReadFile(txn.Expand(file))
	if err != nil {
		return nil, err
	}
	var all map[string]json.RawMessage
	var s selection
	if !json.Valid(data) {
		return nil, txn.Problemf(textNotJSON, file, json.Unmarshal(data, &all))
	}
	if json.Unmarshal(data, &all) != nil || len(all) != 2 || json.Unmarshal(all["schema"], &s.Schema) != nil || s.Schema != 1 ||
		json.Unmarshal(all["panels"], &s.Panels) != nil || s.Panels == nil {
		return nil, txn.Problemf(textSelection, file)
	}
	return s.Panels, nil
}

// plan 是一次安装或移除的全部改动。
type plan struct {
	names   []string
	changes []txn.Change
	next    records
	adopted []string // 内容相同、但不是本工具写入的文件
}

func same(a, b []byte) bool { return (a == nil) == (b == nil) && bytes.Equal(a, b) }

func refuse(conflicts []string, hint string) error {
	slices.Sort(conflicts)
	return txn.Problemf(textConflicts, cmdline.List(slices.Compact(conflicts)), hint)
}

func planInstall(s *txn.Store, now records, names []string, catalog map[string]panel, replace bool) (*plan, error) {
	p := &plan{names: names, next: records{Panels: maps.Clone(now.Panels)}}
	var conflicts []string
	for _, name := range names {
		have, want := now.Panels[name], catalog[name]
		next := record{buildinfo.Current().Version, map[string]string{}}
		for f, data := range want.content {
			next.Files[f] = txn.Digest(data)
		}
		dropped := slices.DeleteFunc(have.files(), func(f string) bool { return want.content[f] != nil })
		for _, f := range append(next.files(), dropped...) {
			rel, data := path.Join("mods", name, f), want.content[f]
			old, err := s.Read(rel)
			if err != nil {
				return nil, err
			}
			digest, ours := have.Files[f]
			// 内容相同也不擅自接管，否则移除面板时会删掉它。
			if old != nil && (!ours || !same(old, data) && txn.Digest(old) != digest) {
				conflicts = append(conflicts, filepath.Join(s.Root, rel))
			}
			if same(old, data) && data != nil {
				if !ours {
					p.adopted = append(p.adopted, filepath.Join(s.Root, rel))
				}
				continue
			}
			// 新版不再包含且已缺失的也记入，撤销时才能发现后来放入的文件。
			p.changes = append(p.changes, txn.Change{Path: rel, Old: old, New: data, Mode: 0o644})
		}
		p.next.Panels[name] = next
	}
	if len(conflicts) > 0 && !replace {
		return nil, refuse(conflicts, textTakeOver)
	}
	return p, nil
}

func planUninstall(s *txn.Store, now records, names []string, replace bool) (*plan, error) {
	p := &plan{names: names, next: records{Panels: maps.Clone(now.Panels)}}
	var conflicts []string
	for _, name := range names {
		r := now.Panels[name]
		for _, f := range slices.Backward(r.files()) {
			rel := path.Join("mods", name, f)
			old, err := s.Read(rel)
			if err != nil {
				return nil, err
			}
			if old != nil && txn.Digest(old) != r.Files[f] {
				conflicts = append(conflicts, filepath.Join(s.Root, rel))
			}
			p.changes = append(p.changes, txn.Change{Path: rel, Old: old})
		}
		delete(p.next.Panels, name)
	}
	if len(conflicts) > 0 && !replace {
		return nil, refuse(conflicts, textDropAnyway)
	}
	return p, nil
}

// change 执行 install 或 uninstall。
func change(ctx context.Context, s *txn.Store, install bool, choice pick, replace, apply bool) error {
	if info, err := os.Stat(s.Root); err != nil || !info.IsDir() {
		return txn.Problemf(textNoApp, s.Root)
	}
	catalog, err := source()
	if err != nil {
		return err
	}
	var p *plan
	return s.Execute(apply, func() (bool, error) {
		now, err := installed(s)
		if err != nil {
			return false, err
		}
		if !install && now.moved != nil {
			return false, now.moved
		}
		known := slices.Sorted(maps.Keys(now.Panels))
		if install {
			known = slices.Sorted(maps.Keys(catalog))
		}
		names, err := choice.choose(known)
		if err != nil {
			return false, err
		}
		if !install {
			p, err = planUninstall(s, now, names, replace)
		} else {
			p, err = planInstall(s, now, names, catalog, replace)
		}
		if err != nil {
			return false, err
		}
		if len(p.changes) == 0 && reflect.DeepEqual(p.next.Panels, now.Panels) {
			fmt.Println(textNothing)
			return false, nil
		}
		if install {
			for _, name := range names {
				cmdline.Sayf(textAccess, name, strings.Join(catalog[name].Access, "；"))
			}
			for _, file := range p.adopted {
				cmdline.Sayf(textAdopt, file)
			}
		}
		s.Show(p.changes)
		return true, nil
	}, func() error {
		label := textUninstall
		if install {
			label = textInstall
		}
		if _, err := s.Commit(ctx, p.changes, p.next, label+strings.Join(p.names, "、")); err != nil {
			return err
		}
		fmt.Println(textDone)
		if install {
			return nil
		}
		return tidy(s, p.names)
	})
}

// tidy 删除移除面板后留下的空目录，说明不为空的。
func tidy(s *txn.Store, names []string) error {
	for _, name := range names {
		dir := path.Join("mods", name)
		rest, err := s.Tidy(dir)
		if err != nil {
			return err
		}
		if len(rest) == 0 {
			continue
		}
		kind := textRestApp
		if slices.ContainsFunc(rest, func(f string) bool { return !slices.Contains(generated, f) }) {
			kind = textRestOther
		}
		cmdline.Sayf(textRest, filepath.Join(s.Root, dir), kind, strings.Join(rest, "、"))
	}
	return nil
}

const (
	stateAvailable = "available"
	stateUnmanaged = "unmanaged"
	stateInstalled = "installed"
	stateOutdated  = "outdated"
	stateModified  = "modified"
)

type report struct {
	AppHome string               `json:"app_home"`
	Pending bool                 `json:"pending"`
	Panels  map[string]*panelRow `json:"panels"`
}

type panelRow struct {
	Title   *string  `json:"title"` // 这个版本不再包含的面板为 null
	License *string  `json:"license"`
	Access  []string `json:"access"`
	State   string   `json:"state"`
	Version *string  `json:"version"`
	Changed []string `json:"changed"`
}

func status(s *txn.Store) (*report, error) {
	catalog, err := source()
	if err != nil {
		return nil, err
	}
	now, err := installed(s)
	if err != nil {
		return nil, err
	}
	out := &report{AppHome: s.Root, Panels: map[string]*panelRow{}}
	if out.Pending, err = s.Unfinished(); err != nil {
		return nil, err
	}
	for name, p := range catalog {
		out.Panels[name] = &panelRow{Title: &p.Title, License: &p.License, Access: p.Access, State: stateAvailable, Changed: []string{}}
		if _, err := os.Lstat(filepath.Join(s.Root, "mods", name)); err == nil {
			out.Panels[name].State = stateUnmanaged
		}
	}
	for name, r := range now.Panels {
		row := out.Panels[name]
		if row == nil {
			row = &panelRow{Access: []string{}, Changed: []string{}}
			out.Panels[name] = row
		}
		for _, f := range r.files() {
			data, err := s.Read(path.Join("mods", name, f))
			if err != nil {
				return nil, err
			}
			if txn.Digest(data) != r.Files[f] {
				row.Changed = append(row.Changed, f)
			}
		}
		want := map[string]string{}
		for f, data := range catalog[name].content {
			want[f] = txn.Digest(data)
		}
		row.Version, row.State = &r.Version, stateOutdated
		if len(row.Changed) > 0 {
			row.State = stateModified
		} else if maps.Equal(want, r.Files) {
			row.State = stateInstalled
		}
	}
	return out, nil
}

func (r *report) print() {
	cmdline.Sayf(textAppHome, r.AppHome)
	if r.Pending {
		fmt.Println(textPending)
	}
	for _, name := range slices.Sorted(maps.Keys(r.Panels)) {
		p := r.Panels[name]
		state := textStates[p.State]
		if p.Version != nil {
			state += "  " + *p.Version
		}
		cmdline.Sayf(textPanel, name, state)
		if p.Title == nil {
			fmt.Println(textPanelGone)
		} else {
			cmdline.Sayf(textPanelAbout, *p.Title, *p.License)
		}
		for _, line := range p.Access {
			cmdline.Sayf(textPanelAccess, line)
		}
		for _, f := range p.Changed {
			cmdline.Sayf(textPanelEdited, f)
		}
	}
}

// check 用 herdr-app 检查面板，返回退出码。
func check(ctx context.Context, choice pick) (int, error) {
	catalog, err := source()
	if err != nil {
		return 1, err
	}
	names, err := choice.choose(slices.Sorted(maps.Keys(catalog)))
	if err != nil {
		return 1, err
	}
	program, err := exec.LookPath("herdr-app")
	if err != nil {
		return 1, txn.Problem(textNoProgram)
	}
	code := 0
	for _, name := range names {
		why, err := checkOne(ctx, program, name, catalog[name])
		if err != nil {
			return 1, err
		}
		if why == nil {
			cmdline.Sayf(textPassed, name)
			continue
		}
		code = 1
		cmdline.Sayf(textFailed, name, cmdline.List(strings.Split(*why, "\n")))
	}
	return code, nil
}

// checkOne 只检查临时副本，HOME 和 App 目录都是空的，不接触正在使用的 App。没有通过时返回原因。
func checkOne(ctx context.Context, program, name string, p panel) (why *string, err error) {
	tmp, err := os.MkdirTemp("", "herdr-mods-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	dir := filepath.Join(tmp, "app/mods", name)
	err = errors.Join(os.MkdirAll(dir, 0o755), os.Mkdir(filepath.Join(tmp, "home"), 0o755))
	for f, data := range p.content {
		err = errors.Join(err, os.WriteFile(filepath.Join(dir, f), data, 0o644))
	}
	if err != nil {
		return nil, err
	}
	limited, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	c := exec.CommandContext(limited, program, "check", dir)
	c.Dir, c.WaitDelay = tmp, time.Second
	c.Env = []string{"HOME=" + tmp + "/home", "HERDR_APP_HOME=" + tmp + "/app", "PATH=/usr/bin:/bin", "LANG=en_US.UTF-8"}
	out, err := c.CombinedOutput()
	text := strings.TrimSpace(string(out))
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case limited.Err() != nil:
		text = textCheckSlow
	case err == nil:
		return nil, nil
	case !errors.As(err, &exit):
		return nil, err
	}
	return &text, nil
}

func printJSON(v any) error {
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

// Main 执行 herdr-mods，返回退出码。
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
	var asJSON, replace, apply, keep bool
	var choice pick
	var file string
	p := cmdline.Spec{Usage: textUsage, Bools: map[string]*bool{}}
	picks := func() {
		p.Bools["--all"], p.Texts, p.Words = &choice.all, map[string]*string{"--selection": &file}, &choice.names
	}
	switch action {
	case "-V", "--version":
		fmt.Println(tool, buildinfo.Current().Version)
		return 0, nil
	case "version", "selection":
	case "status":
		p.Bools["--json"] = &asJSON
	case "install", "uninstall":
		picks()
		p.Bools["--replace"], p.Bools["--apply"] = &replace, &apply
	case "check":
		picks()
	case "rollback":
		p.Bools["--apply"] = &apply
	case "recover":
		p.Bools["--keep-current"] = &keep
	case "activity":
		p.Words = &choice.names
	default:
		return 2, cmdline.Unknown(action, textUsage)
	}
	if err := p.Parse(args); err != nil {
		return 2, err
	}
	// 脚本中的变量为空时，也算给出了选择文件。
	if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--selection") }) {
		choice.selection = &file
	}
	switch action {
	case "version":
		info, err := buildinfo.Fingerprint()
		if err != nil {
			return 1, err
		}
		return 0, json.NewEncoder(os.Stdout).Encode(info)
	case "activity":
		rows, err := activity(ctx, choice.names)
		if err != nil {
			return 1, err
		}
		return 0, json.NewEncoder(os.Stdout).Encode(rows)
	case "check":
		return check(ctx, choice)
	}
	s, err := txn.OpenApp(tool)
	if err != nil {
		return 1, err
	}
	switch action {
	case "selection":
		now, err := installed(s)
		if err != nil {
			return 1, err
		}
		return 0, printJSON(selection{1, slices.AppendSeq([]string{}, slices.Values(slices.Sorted(maps.Keys(now.Panels))))})
	case "status":
		r, err := status(s)
		if err == nil && asJSON {
			err = printJSON(r)
		} else if err == nil {
			r.print()
		}
		return 0, err
	case "rollback":
		return 0, s.Rollback(ctx, apply)
	case "recover":
		return 0, s.RecoverCommand(keep)
	}
	return 0, change(ctx, s, action == "install", choice, replace, apply)
}
