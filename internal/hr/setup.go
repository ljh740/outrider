package hr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ljh740/outrider/internal/buildinfo"
	"github.com/ljh740/outrider/internal/cmdline"
	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/txn"
)

// hr setup 检查、预览、写入和撤销本机的 agent 规则。
//
// check、plan、apply、undo 返回的内容同时供命令行和菜单（menu.go）使用。
// 本工具只拥有三种内容：技能目录中的文件、带标记的文本段、自己加入 JSON 的那一项。

// 中断

// interrupts 在收到终止信号时先让正在进行的写入还原，再退出。
type interrupts struct {
	context.Context
	writing sync.Mutex  // 写入期间持有
	restore func()      // 复原终端，由菜单设置
	polite  atomic.Bool // 逐行菜单中按 Ctrl+C 时由菜单自己收尾
}

func catchSignals() *interrupts {
	ctx, cancel := context.WithCancel(context.Background())
	s := &interrupts{Context: ctx, restore: func() {}}
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		got := <-c
		cancel()
		if got == syscall.SIGINT && s.polite.Load() {
			return
		}
		s.writing.Lock()
		s.restore()
		os.Exit(128 + int(got.(syscall.Signal)))
	}()
	return s
}

// write 执行不能从中间退出的操作。已收到信号时不再返回，由信号处理退出。
func (s *interrupts) write(f func() error) error {
	s.writing.Lock()
	err := f()
	s.writing.Unlock()
	if s.Err() != nil && !s.polite.Load() {
		select {}
	}
	return err
}

// 客户端与角色

func clientProgram(kind string) string {
	if path := which(kind); path != "" {
		return path
	}
	data, err := os.ReadFile(registryPath())
	if err != nil {
		return ""
	}
	var v struct {
		Clients map[string]any `json:"clients"`
	}
	if exact(data, &v) != nil {
		return ""
	}
	if path := txn.Expand(text(v.Clients, kind)); executable(path) {
		return path
	}
	return ""
}

// launchName 是启动客户端用的程序名。PATH 中没有、只在注册表的 clients 中指定时，用核实过的绝对路径。
func launchName(kind string) string {
	name := clients[kind].command
	if which(name) != "" {
		return name
	}
	if path := clientProgram(kind); filepath.Base(path) == name {
		return path
	}
	return ""
}

func foundClients() map[string]string {
	out := map[string]string{}
	for _, p := range clientPlaces() {
		out[p.name] = clientProgram(p.name)
	}
	return out
}

// solo 让 Codex 角色默认不使用共用的后台进程。确认当前版本没有这个参数时不加，否则无法启动。
func solo(kind string, argv []string) []string {
	if kind != "codex" || slices.Contains(argv, noDaemon) {
		return argv
	}
	program := which(argv[0])
	if program == "" {
		program = argv[0]
	}
	if yes, known := codexSupports(program); known && !yes {
		return argv
	}
	return slices.Insert(slices.Clone(argv), 1, noDaemon)
}

// namedRole 是一个角色及其启动模板。
type namedRole struct {
	name string
	spec roleSpec
}

// commonRoles 是五个通用角色和默认的客户端。
var commonRoles = [][2]string{{"lead", "claude"}, {"dev", "claude"}, {"reviewer", "codex"}, {"designer", "claude"}, {"advisor", "claude"}}

// defaultRoles 返回通用角色和说明。默认的客户端没有安装时，改用已安装的。
func defaultRoles() (out []namedRole, note string) {
	var installed, absent []string
	for _, p := range clientPlaces() {
		if launchName(p.name) != "" {
			installed = append(installed, p.name)
		}
	}
	specs := map[string]roleSpec{} // 每种客户端只询问一次
	spec := func(kind string) roleSpec {
		if _, ok := specs[kind]; !ok {
			name := launchName(kind)
			if name == "" {
				name = clients[kind].command
			}
			specs[kind] = roleSpec{kind, solo(kind, []string{name})}
		}
		return specs[kind]
	}
	for _, r := range commonRoles {
		kind := r[1]
		if !slices.Contains(installed, kind) && len(installed) > 0 {
			if !slices.Contains(absent, kind) {
				absent = append(absent, kind)
			}
			kind = installed[0]
		}
		out = append(out, namedRole{r[0], spec(kind)})
	}
	if len(installed) == 0 {
		return out, textNoClients
	}
	if len(absent) > 0 {
		slices.Sort(absent)
		note = sprintf(textClientsAbsent, strings.Join(absent, "、"), installed[0], registryPath())
	}
	return out, note
}

// parseRole 解析用户写的 名称=命令。
func parseRole(s string) (*roleItem, error) {
	name, command, _ := strings.Cut(s, "=")
	argv, err := splitWords(command)
	if err != nil {
		return nil, txn.Problemf(textRoleCommand, name, err)
	}
	kind := ""
	if len(argv) > 0 {
		kind = kindWhere(func(c client) bool { return c.command == filepath.Base(argv[0]) })
	}
	if !plainRole.MatchString(name) || kind == "" {
		return nil, txn.Problemf(textRoleSyntax, strings.Join(clientKinds, "、"), s)
	}
	if argv[0] == kind {
		if path := launchName(kind); path != "" {
			argv[0] = path
		}
	}
	return newRoleItem(name, roleSpec{kind, solo(kind, argv)}), nil
}

func definedRoles() map[string]any {
	var v struct {
		Roles map[string]any `json:"roles"`
	}
	if data, err := os.ReadFile(registryPath()); err == nil {
		exact(data, &v)
	}
	return v.Roles
}

// Codex 的后台进程

// codexShared 报告 Codex 是否会让多个会话共用一个后台进程。共用时，命令在后台进程里执行，
// 沿用第一个会话的终端身份，交接和登记都会记到别的终端名下。无法确认时 known 为 false。
func codexShared() (shared, known bool) {
	program := clientProgram("codex")
	if program == "" {
		return false, true
	}
	var config struct {
		Features map[string]any `toml:"features"`
	}
	if data, err := os.ReadFile(filepath.Join(codexHome(), "config.toml")); err == nil && toml.Unmarshal(data, &config) == nil {
		if chosen, ok := config.Features["daemon_auto_start"].(bool); ok {
			return chosen, true
		}
	}
	// 默认值随版本变化，直接问程序。
	out, ok := askCodex(program, "features", "list")
	if !ok {
		return false, false
	}
	return daemonOn.MatchString(out), true
}

var daemonOn = regexp.MustCompile(`(?m)^daemon_auto_start\s.*\strue\s*$`)

// warning 是一条需要用户处理或核对的提醒。
type warning struct {
	ID      string `json:"id"`
	Message string `json:"message"`
	warningFix
	Check   string      `json:"check,omitempty"`
	Instead *warningFix `json:"instead,omitempty"`
	Roles   string      `json:"roles,omitempty"`
}

type warningFix struct {
	Before string `json:"before,omitempty"`
	Fix    string `json:"fix,omitempty"`
	After  string `json:"after,omitempty"`
}

func warnings() []warning {
	shared, known := codexShared()
	if known && !shared {
		return []warning{}
	}
	program := "codex"
	if which("codex") == "" {
		program = quote(clientProgram("codex"))
	}
	fill := func(s string) string { return strings.ReplaceAll(s, "{codex}", program) }
	if !known {
		return []warning{{ID: "codex-daemon-unknown", Message: textDaemonUnsure, Check: fill(textDaemonCheck), warningFix: warningFix{After: textDaemonLook}}}
	}
	// 首选只影响当次启动的参数。全局关闭会影响所有 Codex 会话，作为另一种办法。
	global := warningFix{Before: textDaemonBefore, Fix: fill(textDaemonOff), After: fill(textDaemonStop)}
	w := warning{ID: "codex-daemon", Message: textDaemon}
	if yes, known := codexSupports(clientProgram("codex")); known && !yes {
		w.warningFix = global
		return []warning{w}
	}
	w.warningFix, w.Instead = warningFix{Fix: fill(textDaemonSolo), After: textDaemonAlways}, &global
	// 已有的角色不改写，只列出来由用户处理。
	if old := sharedRoles(); len(old) > 0 {
		w.Roles = sprintf(textDaemonRoles, strings.Join(old, "、"), registryPath(), noDaemon)
	}
	return []warning{w}
}

// sharedRoles 列出注册表中没有带 --no-daemon 的 Codex 角色，包括在项目中被覆盖的。
// 写法有误的条目由 badRole 说明，这里跳过。
func sharedRoles() (out []string) {
	data, err := os.ReadFile(registryPath())
	if err != nil {
		return nil
	}
	reg, err := parseRegistry(data)
	if err != nil {
		return nil
	}
	lacking := func(p *project) (names []string, argv map[string][]string) {
		argv = map[string][]string{}
		for _, name := range reg.roles(p).names {
			if s, err := reg.spec(p, name); err == nil && s.Kind == "codex" && !slices.Contains(s.Argv, noDaemon) {
				names, argv[name] = append(names, name), s.Argv
			}
		}
		return names, argv
	}
	out, common := lacking(nil)
	for _, p := range reg.Projects {
		names, argv := lacking(p)
		for _, name := range names {
			if !slices.Equal(common[name], argv[name]) {
				title := p.Name
				if title == "" {
					title = p.Root
				}
				if title == "" {
					title = textUnnamed
				}
				out = append(out, sprintf(textRoleInProject, name, title))
			}
		}
	}
	return out
}

// advice 是一行处理说明，用于预览的提示和 hr doctor。
func (w warning) advice() string {
	if w.Fix == "" {
		return sprintf(textAdviceCheck, w.Check)
	}
	head := textAdviceFix
	if w.Instead != nil {
		head = textAdviceStart
	}
	out := head + w.Fix
	if w.Roles != "" {
		out += "。" + w.Roles
	}
	return out
}

// 检查

// checkRow 是一项设置的状态。最后一行是角色注册表，多出后面几项。
type checkRow struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	State       string   `json:"state"`
	Path        string   `json:"path"`
	Recommended bool     `json:"recommended"`
	Real        string   `json:"real_path,omitempty"`
	Detail      string   `json:"detail,omitempty"`
	Newer       *bool    `json:"newer,omitempty"`
	Impact      string   `json:"impact,omitempty"`
	Select      string   `json:"select,omitempty"`
	Roles       []string `json:"roles,omitzero"` // 注册表可用时总是给出
	Missing     pairs    `json:"missing_roles,omitempty"`
}

func (r *checkRow) slot() string { _, slot, _ := strings.Cut(r.ID, ":"); return slot }

// pairs 是保持顺序的字符串对象。
type pairs [][2]string

func (p pairs) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, kv := range p {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(kv[0])
		v, _ := json.Marshal(kv[1])
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func (p pairs) get(key string) (string, bool) {
	for _, kv := range p {
		if kv[0] == key {
			return kv[1], true
		}
	}
	return "", false
}

type component struct {
	Name    string `json:"name"`
	Use     string `json:"use"`
	State   string `json:"state"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type clientState struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
}

type checkReport struct {
	Schema     int           `json:"schema"`
	Version    string        `json:"version"`
	Unfinished bool          `json:"unfinished"`
	Components []component   `json:"components"`
	Clients    []clientState `json:"clients"`
	Warnings   []warning     `json:"warnings"`
	Items      []*checkRow   `json:"items"`
	Todo       []string      `json:"todo"`
}

func (r *checkReport) registry() *checkRow { return r.Items[len(r.Items)-1] }

func checkComponent(name string) component {
	c := component{Name: name, Use: componentUse[name], State: stateMissing, Path: which(name)}
	if c.Path == "" {
		return c
	}
	c.State = stateCurrent
	if name == "hc" || name == "herdr-app" {
		return c
	}
	var v struct {
		Version      string   `json:"version"`
		Capabilities []string `json:"capabilities"`
	}
	res, err := hcrun.Exec{Timeout: 5 * time.Second}.Run(context.Background(), c.Path, []string{"version"}, nil)
	unknown := err != nil || res.Code != 0 || exact(res.Stdout, &v) != nil
	const need = "task.wait"
	switch own := buildinfo.Current().Version; {
	case name == "handoff" && unknown:
		c.State, c.Detail = stateOutdated, textComponentOld
	case name == "handoff" && !slices.Contains(v.Capabilities, need):
		c.State, c.Detail = stateOutdated, sprintf(textComponentLacks, need)
	case unknown:
		c.Detail = textComponentOld
	case v.Version != own: // 仍能使用，只提醒
		c.Detail = sprintf(textComponentMixed, v.Version, own)
	}
	c.Version = v.Version
	return c
}

// components 列出各命令。没有安装的面板和偏好工具不列出，它们与协作无关。
func components() (out []component) {
	for _, name := range componentNames {
		if c := checkComponent(name); c.Path != "" || !slices.Contains(quietComponents, name) {
			out = append(out, c)
		}
	}
	return out
}

// ruleRows 供 check 和 hr doctor 使用，列出已安装客户端的各项状态。
func ruleRows(s *txn.Store) ([]*checkRow, error) {
	d, _, err := loadSetup(s)
	if err != nil {
		return nil, err
	}
	installed, w := foundClients(), newWork(s, d)
	rows := []*checkRow{}
	for _, i := range catalog() {
		info := i.about()
		if c := info.client(); c != "" && installed[c] == "" {
			continue
		}
		row := &checkRow{ID: info.id(), Kind: info.kind, Path: info.path, Recommended: !info.optional}
		row.State, row.Detail = look(i, w, d.Records)
		if linked(info.path) {
			row.Real = txn.Physical(info.path)
		}
		if c, ok := i.(*card); ok {
			row.Newer = &c.newer
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// badRole 说明注册表中第一个无法使用的角色，没有时为空。
func badRole(reg *registry) string {
	for _, p := range append([]*project{nil}, reg.Projects...) {
		for _, name := range reg.roles(p).names {
			if _, err := reg.spec(p, name); err != nil {
				return sprintf(textRoleUnusable, name, err)
			}
		}
	}
	return ""
}

func checkRegistry() *checkRow {
	path := registryPath()
	row := &checkRow{ID: "roles", Kind: "roles", State: stateMissing, Path: path, Impact: impacts["roles"], Select: textRolesSelect}
	conflict := func(why string) *checkRow {
		row.State, row.Detail, row.Roles, row.Missing = stateConflict, why, nil, nil
		return row
	}
	reg := &registry{}
	if _, err := os.Stat(path); err == nil {
		data, err := os.ReadFile(path)
		if err != nil {
			return conflict(err.Error())
		}
		if len(bytes.TrimSpace(data)) > 0 {
			if reg, err = parseRegistry(data); err != nil {
				return conflict(sprintf(textBadRegistry, path, err))
			}
		}
	} else if isLink(path) {
		return conflict(sprintf(textDeadLink, path))
	}
	if why := badRole(reg); why != "" {
		return conflict(why)
	}
	defaults, note := defaultRoles()
	row.Roles = slices.AppendSeq([]string{}, slices.Values(reg.Roles.names))
	slices.Sort(row.Roles)
	row.Missing = pairs{}
	for _, r := range defaults {
		if !slices.Contains(row.Roles, r.name) {
			row.Missing = append(row.Missing, [2]string{r.name, quoteAll(r.spec.Argv)})
		}
	}
	if len(row.Roles) > 0 || len(reg.Projects) > 0 {
		row.State = stateCurrent
	}
	if len(row.Missing) > 0 {
		row.Detail = note
	}
	return row
}

func setupCheck() (*checkReport, error) {
	s := setupStore()
	rows, err := ruleRows(s)
	if err != nil {
		return nil, err
	}
	out := &checkReport{Schema: 1, Version: buildinfo.Current().Version, Warnings: warnings(), Todo: []string{}}
	if out.Unfinished, err = s.Unfinished(); err != nil {
		return nil, err
	}
	out.Components = components()
	for _, p := range clientPlaces() {
		path := clientProgram(p.name)
		out.Clients = append(out.Clients, clientState{p.name, path != "", path})
	}
	for _, row := range rows {
		row.Impact = impacts[row.Kind]
		if row.Recommended && (row.State == stateMissing || row.State == stateOutdated) {
			out.Todo = append(out.Todo, row.ID)
		}
	}
	out.Items = append(rows, checkRegistry())
	return out, nil
}

// 预览与写入

// planRow 说明一项设置将要怎样处理。
type planRow struct {
	ID      string   `json:"id"`
	State   string   `json:"state"`
	Action  string   `json:"action"`
	Path    string   `json:"path"`
	Clients []string `json:"clients,omitempty"`
	Detail  string   `json:"detail,omitempty"`
	Impact  string   `json:"impact,omitempty"`
}

// 对一项设置的处理。
const (
	actInstall   = "install"
	actUpdate    = "update"
	actOverwrite = "overwrite"
	actNone      = "none"
	actBlocked   = "blocked"
	actRemove    = "remove"
	actGone      = "gone"
	actKept      = "kept"
)

type setupResult struct {
	Schema  int        `json:"schema"`
	Action  string     `json:"action"`
	Digest  string     `json:"digest,omitempty"`
	Changed bool       `json:"changed"`
	Items   []*planRow `json:"items"`
	Files   []*fileRow `json:"files"`
	Notes   []string   `json:"notes,omitzero"` // 预览时总是给出
	Backup  string     `json:"backup,omitempty"`
}

// request 是用户选择的内容。
type request struct {
	Names     []string `json:"names"`
	Roles     []string `json:"roles"`
	Overwrite []string `json:"overwrite"`
}

// choose 把用户给出的名称展开为项目。不给名称和角色时使用推荐项。
func (q request) choose(installed map[string]string) ([]item, []namedRole, string, error) {
	fail := func(err error) ([]item, []namedRole, string, error) { return nil, nil, "", err }
	all := catalog()
	byID, ids := map[string]item{}, slices.Clone(perClient)
	ids = append(ids, "card", "roles")
	for _, i := range all {
		byID[i.about().id()] = i
		ids = append(ids, i.about().id())
	}
	defaults, note := defaultRoles()
	for _, r := range defaults {
		ids = append(ids, "role:"+r.name)
	}
	var chosen, picked []item
	given := map[string]bool{}
	for _, text := range q.Roles {
		r, err := parseRole(text)
		if err != nil {
			return fail(err)
		}
		if given[r.slot] {
			return fail(txn.Problem(textRoleTwice))
		}
		given[r.slot] = true
		picked = append(picked, r)
	}
	names := q.Names
	if len(names) == 0 && len(q.Roles) == 0 {
		names = []string{"skill", "prompt"}
	}
	defined := definedRoles()
	for _, name := range names {
		role := slices.IndexFunc(defaults, func(r namedRole) bool { return "role:"+r.name == name })
		switch {
		case name == "roles": // 只补缺少的，已有的角色不动
			for _, r := range defaults {
				if _, have := defined[r.name]; !have && !given[r.name] {
					picked = append(picked, newRoleItem(r.name, r.spec))
				}
			}
		case role >= 0:
			if r := defaults[role]; !given[r.name] {
				picked = append(picked, newRoleItem(r.name, r.spec))
			}
		case name == "card" || slices.Contains(perClient, name):
			for _, i := range all {
				if info := i.about(); info.kind == name && (name == "card" || installed[info.slot] != "") {
					chosen = append(chosen, i)
				}
			}
		case byID[name] != nil:
			chosen = append(chosen, byID[name])
		default:
			return fail(txn.Problemf(textNoItem, name, strings.Join(ids, "、")))
		}
	}
	if slices.ContainsFunc(chosen, func(i item) bool { return i.about().kind == "card" }) {
		chosen = append(chosen, byID["card:"+commonCard]) // 每张卡都引用它
	}
	if len(chosen)+len(picked) == 0 && !slices.Contains(names, "roles") {
		return fail(txn.Problem(textNothing))
	}
	var out []item
	seen := map[string]bool{}
	for _, i := range append(chosen, picked...) {
		if id := i.about().id(); !seen[id] {
			seen[id] = true
			out = append(out, i)
		}
	}
	return out, defaults, note, nil
}

// draft 是计算好、还没有写入的改动。
type setupDraft struct {
	rows    []*planRow
	work    *work
	records recordList
	notes   []string
}

func (q request) draft(s *txn.Store, d setupData) (*setupDraft, error) {
	installed := foundClients()
	chosen, defaults, note, err := q.choose(installed)
	if err != nil {
		return nil, err
	}
	var unknown []string
	for _, id := range q.Overwrite {
		if !slices.ContainsFunc(chosen, func(i item) bool { return i.about().id() == id }) {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		return nil, txn.Problemf(textOverwrite, strings.Join(unknown, "、"))
	}
	out := &setupDraft{rows: []*planRow{}, work: newWork(s, d), records: d.Records.clone()}
	var wrote []item
	for _, i := range chosen {
		info := i.about()
		row := &planRow{ID: info.id(), Path: info.path, Action: actBlocked}
		row.State, row.Detail = look(i, out.work, out.records)
		switch row.State {
		case stateMissing:
			row.Action = actInstall
		case stateOutdated:
			row.Action = actUpdate
		case stateCurrent:
			row.Action = actNone
		case stateModified:
			if slices.Contains(q.Overwrite, row.ID) {
				row.Action = actOverwrite
			} else {
				row.Detail += sprintf(textAddOverwrite, row.ID)
			}
		}
		if row.Action != actNone && row.Action != actBlocked {
			// 先在副本上改。这一项不能修改时，不影响其他项目。
			trial, kept := out.work.clone(), out.records.clone()
			if err := i.install(trial, &kept, row.State); err != nil {
				row.State, row.Action, row.Detail = stateConflict, actBlocked, err.Error()
			} else {
				out.work, out.records, row.Impact = trial, kept, impacts[info.kind]
				wrote = append(wrote, i)
			}
		}
		out.rows = append(out.rows, row)
	}
	out.notes = out.explain(wrote, defaults, note, installed)
	return out, nil
}

// explain 列出写入后需要用户知道或处理的事。
func (d *setupDraft) explain(wrote []item, defaults []namedRole, note string, installed map[string]string) []string {
	notes := []string{}
	any := func(match func(item) bool) bool { return slices.ContainsFunc(wrote, match) }
	if any(func(i item) bool {
		r, ok := i.(*roleItem)
		return i.about().client() == "codex" || ok && r.spec().Kind == "codex"
	}) {
		for _, w := range warnings() {
			notes = append(notes, w.Message+"。"+w.advice())
		}
	}
	if note != "" && any(func(i item) bool {
		r, ok := i.(*roleItem)
		return ok && slices.ContainsFunc(defaults, func(d namedRole) bool { return d.name == r.slot && equalJSON(d.spec, r.value) })
	}) {
		notes = append(notes, note)
	}
	if any(func(i item) bool { return i.about().kind == "skill" || i.about().kind == "prompt" }) {
		notes = append(notes, textNoteNew)
	}
	if any(func(i item) bool { return i.about().id() == "hook:codex" }) {
		notes = append(notes, textNoteTrust)
	}
	if any(func(i item) bool { return i.about().kind == "zsh" }) {
		notes = append(notes, textNoteZsh)
		var lacking []string
		for _, i := range catalog() {
			if info := i.about(); info.kind == "hook" && installed[info.slot] != "" {
				if state, _ := look(i, d.work, d.records); state != stateCurrent {
					lacking = append(lacking, info.slot)
				}
			}
		}
		if len(lacking) > 0 {
			notes = append(notes, sprintf(textNoteNoHook, strings.Join(lacking, "、")))
		}
	}
	return notes
}

// seal 得出预览的摘要。它覆盖选项、判断结果、读过的全部文件及其权限、记录和备份位置，以及将写入的内容。
func seal(action string, options any, rows []*planRow, w *work, d setupData) string {
	var changes, items [][]any
	for _, r := range rows {
		items = append(items, []any{r.ID, r.Action, r.State})
	}
	for _, c := range w.changes() {
		changes = append(changes, []any{c.Path, txn.Digest(c.Old), txn.Digest(c.New), c.Mode})
	}
	data, err := json.Marshal([]any{action, buildinfo.Current().Version, options, items, w.inputs(), changes, w.store.Dir, d.Records, d.Released})
	if err != nil {
		panic(err)
	}
	return digestOf(string(data))
}

// confirm 核对摘要。用同一摘要重复执行，并且已经没有要做的事时，视为已完成。
func confirm(want, got string, busy bool, d setupData) error {
	if want != got && (busy || want == "" || want != d.Last) {
		return txn.Problem(textNotAsPreviewed)
	}
	return nil
}

func setupPlan(q request) (*setupResult, error) {
	s := setupStore()
	if err := s.EnsureIdle(); err != nil {
		return nil, err
	}
	d, _, err := loadSetup(s)
	if err != nil {
		return nil, err
	}
	// 预览中给出了整份照抄的文件的来源。
	if _, err := writeGuides(); err != nil {
		return nil, err
	}
	p, err := q.draft(s, d)
	if err != nil {
		return nil, err
	}
	files := p.work.report(true)
	return &setupResult{Schema: 1, Action: "apply", Digest: seal("apply", q, p.rows, p.work, d), Changed: len(files) > 0, Items: p.rows, Files: files, Notes: p.notes}, nil
}

func (i *interrupts) setupApply(q request, want string) (out *setupResult, err error) {
	s := setupStore()
	release, err := s.Lock()
	if err != nil {
		return nil, err
	}
	defer release()
	if err := s.EnsureIdle(); err != nil {
		return nil, err
	}
	d, _, err := loadSetup(s)
	if err != nil {
		return nil, err
	}
	p, err := q.draft(s, d)
	if err != nil {
		return nil, err
	}
	busy := slices.ContainsFunc(p.rows, func(r *planRow) bool { return r.Action != actNone })
	if err := confirm(want, seal("apply", q, p.rows, p.work, d), busy, d); err != nil {
		return nil, err
	}
	out = &setupResult{Schema: 1, Action: "apply", Items: p.rows, Files: p.work.report(false), Notes: p.notes}
	changes := p.work.changes()
	if len(changes) == 0 {
		return out, nil
	}
	next := setupData{Records: p.records, Dirs: d.Dirs, Last: want}
	for _, dir := range p.work.madeDirs() {
		if !slices.Contains(next.Dirs, dir) {
			next.Dirs = append(next.Dirs, dir)
		}
	}
	for _, key := range d.Released {
		if p.records.get(key) == nil {
			next.Released = append(next.Released, key)
		}
	}
	var done []string
	for _, r := range p.rows {
		if r.Action != actNone {
			done = append(done, r.ID)
		}
	}
	err = i.write(func() (err error) {
		out.Backup, err = s.Commit(i, changes, next, sprintf(textLabelApply, strings.Join(done, "、")))
		return err
	})
	out.Changed = true
	return out, err
}

// setupUndo 移除自己写入的全部内容，不是退回上一个版本。want 为空时只预览。
func (i *interrupts) setupUndo(names []string, want string, preview bool) (*setupResult, error) {
	s := setupStore()
	if want != "" {
		release, err := s.Lock()
		if err != nil {
			return nil, err
		}
		defer release()
	}
	if err := s.EnsureIdle(); err != nil {
		return nil, err
	}
	d, _, err := loadSetup(s)
	if err != nil {
		return nil, err
	}
	w, records := newWork(s, d), d.Records.clone()

	items := map[string]item{}
	var ids []string
	for _, it := range catalog() {
		ids = append(ids, it.about().id())
		items[it.about().id()] = it
	}
	for _, r := range records {
		if strings.HasPrefix(r.Key, "role|") && items[r.ID] == nil {
			ids = append(ids, r.ID)
			items[r.ID] = newRoleItem(r.Slot, roleSpec{})
		}
	}
	var picked []string
	for _, name := range names {
		n := len(picked)
		for _, id := range ids {
			if id == name || strings.HasPrefix(id, name+":") || name == "roles" && strings.HasPrefix(id, "role:") {
				picked = append(picked, id)
			}
		}
		if len(picked) == n && name != "card" && name != "roles" && !slices.Contains(perClient, name) {
			return nil, txn.Problemf(textNoUndoItem, name, strings.Join(ids, "、"))
		}
	}
	if len(names) == 0 {
		picked = ids
	}

	// 多个客户端可能共用同一位置。位置已失效的只能依据记录处理。
	users, byKey := map[string][]string{}, map[string]string{}
	var keys []string
	for _, id := range ids {
		if key, err := items[id].key(w); err == nil {
			users[key] = append(users[key], items[id].about().slot)
			if slices.Contains(picked, id) {
				if byKey[key] == "" {
					keys = append(keys, key)
				}
				byKey[key] = id
			}
		}
	}
	type step struct {
		item item
		key  string
		rec  *record
	}
	// 以记录为准，按写入的相反顺序撤销。客户端改用其他路径后，旧位置的内容仍能找到。
	var todo []step
	for _, r := range slices.Backward(records.clone()) {
		if items[r.ID] != nil && (slices.Contains(picked, r.ID) || byKey[r.Key] != "") {
			todo = append(todo, step{items[r.ID], r.Key, records.get(r.Key)})
		}
	}
	for _, key := range keys {
		if records.get(key) == nil {
			todo = append(todo, step{items[byKey[key]], key, nil})
		}
	}
	rows, folders, kept := []*planRow{}, []string{}, []string{}
	for _, t := range todo {
		row := &planRow{ID: t.item.about().id(), Path: t.item.about().path}
		if t.rec != nil {
			row.Path = t.rec.Path
		}
		if len(users[t.key]) > 1 {
			row.Clients = users[t.key] // 撤销后这些客户端都读不到
		}
		r, err := t.rec, error(nil)
		if r == nil {
			if r, err = t.item.adopt(w); r == nil && err == nil {
				continue
			}
		}
		gone, trial := false, w.clone()
		if err == nil {
			gone, err = t.item.uninstall(trial, r)
		}
		rows = append(rows, row)
		if err != nil {
			row.State, row.Action, row.Detail = stateModified, actKept, err.Error()
			kept = append(kept, t.key)
			continue
		}
		w = trial
		records.remove(t.key)
		if r.Made != nil { // 同一文件中由它新建的容器，留给最后撤销的一项清理
			for _, other := range records {
				if other.File == r.File {
					other.Made = append(slices.Clone(r.Made), slices.DeleteFunc(other.Made, func(m []string) bool {
						return slices.ContainsFunc(r.Made, func(n []string) bool { return slices.Equal(m, n) })
					})...)
					other.Created = other.Created || r.Created
					break
				}
			}
		}
		if r.Dir != "" {
			folders = append(folders, r.Dir[1:], r.Dir[1:]+"/references")
		}
		row.State, row.Action = "installed", actRemove
		if gone {
			row.State, row.Action, row.Detail = stateMissing, actGone, textGone
		}
		if t.rec == nil {
			row.Detail = textLost
		}
	}
	changes := w.changes()
	out := &setupResult{Schema: 1, Action: "undo", Changed: len(changes) > 0, Items: rows, Files: w.report(preview)}
	sealed := seal("undo", names, rows, w, d)
	if preview {
		out.Digest = sealed
		if len(changes) > 0 {
			_, err = writeGuides()
		}
		return out, err
	}
	if err := confirm(want, sealed, len(rows) > 0, d); err != nil {
		return nil, err
	}
	if len(changes) == 0 && slices.Equal(records.keys(), d.Records.keys()) {
		return out, nil
	}
	next := setupData{Records: records, Last: want, Released: d.Released}
	if len(records) > 0 {
		next.Dirs = d.Dirs
	}
	for _, key := range append(keys, d.Records.keys()...) {
		if records.get(key) == nil && !slices.Contains(kept, key) && !slices.Contains(next.Released, key) {
			next.Released = append(next.Released, key)
		}
	}
	err = i.write(func() error {
		if _, err := s.Commit(i, changes, next, textLabelUndo); err != nil {
			return err
		}
		s.RemoveEmpty(append(slices.Clone(d.Dirs), slices.DeleteFunc(folders, func(f string) bool { return slices.Contains(d.Dirs, f) })...))
		return nil
	})
	return out, err
}

type recoverResult struct {
	Schema    int      `json:"schema"`
	Action    string   `json:"action"`
	Changed   bool     `json:"changed"`
	Committed *bool    `json:"committed,omitempty"`
	Restored  []string `json:"restored,omitzero"`
	Kept      []string `json:"kept,omitzero"`
	Left      []string `json:"left,omitzero"`
}

func (i *interrupts) setupRecover(keepCurrent bool) (*recoverResult, error) {
	s := setupStore()
	release, err := s.Lock()
	if err != nil {
		return nil, err
	}
	defer release()
	var done *txn.Recovery
	err = i.write(func() (err error) { done, err = s.Recover(keepCurrent); return err })
	out := &recoverResult{Schema: 1, Action: "recover"}
	if err != nil || done == nil {
		return out, err
	}
	out.Changed, out.Committed = len(done.Restored) > 0, &done.Committed
	out.Restored, out.Kept, out.Left = []string{}, append([]string{}, done.Kept...), append([]string{}, done.Left...)
	for _, path := range done.Restored {
		out.Restored = append(out.Restored, "/"+path)
	}
	return out, nil
}

// 命令行

func setupCommand(args []string) int {
	stop := catchSignals()
	if len(args) == 0 {
		if interactive() {
			if err := checkPaths(allPaths); err != nil {
				return fail(err)
			}
			return stop.menu()
		}
		note(textSetupPiped)
		args = []string{"check"}
	}
	var out any
	err := checkPaths(allPaths)
	if err == nil {
		out, err = stop.setup(args[0], args[1:])
	}
	var usage cmdline.UsageError
	if errors.As(err, &usage) {
		fmt.Fprintln(os.Stderr, string(usage))
		return 2
	}
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err != nil { // 调用方只解析 JSON，任何错误都按同样的格式返回
		e.Encode(struct {
			Schema int    `json:"schema"`
			Error  string `json:"error"`
		}{1, err.Error()})
		return 1
	}
	e.Encode(out)
	return 0
}

func (i *interrupts) setup(action string, args []string) (any, error) {
	q, digest, keep := request{Names: []string{}, Roles: []string{}, Overwrite: []string{}}, "", false
	p := cmdline.Spec{Usage: textSetupUsage}
	switch action {
	case "check":
	case "plan", "apply":
		p.Lists = map[string]*[]string{"--role": &q.Roles, "--overwrite": &q.Overwrite}
		p.Words = &q.Names
		if action == "apply" {
			p.Texts = map[string]*string{"--digest": &digest}
		}
	case "undo":
		p.Texts, p.Words = map[string]*string{"--digest": &digest}, &q.Names
	case "recover":
		p.Bools = map[string]*bool{"--keep-current": &keep}
	default:
		return nil, cmdline.Unknown(action, textSetupUsage)
	}
	if err := p.Parse(args); err != nil {
		return nil, err
	}
	// 空摘要不算省略，否则脚本中的变量为空时，撤销会变成预览而看不出问题。
	given := slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--digest") })
	switch action {
	case "check":
		return setupCheck()
	case "plan":
		return setupPlan(q)
	case "apply":
		if !given {
			return nil, cmdline.UsageError(textDigestNeeded)
		}
		return i.setupApply(q, digest)
	case "undo":
		return i.setupUndo(q.Names, digest, !given)
	}
	return i.setupRecover(keep)
}
