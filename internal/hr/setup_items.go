package hr

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/ljh740/outrider/internal/buildinfo"
	"github.com/ljh740/outrider/internal/jsonedit"
	"github.com/ljh740/outrider/internal/txn"
)

const (
	ownName  = "outrider"
	manifest = ".outrider.json"
	zshText  = `if [[ -n ${HC_TERMINAL_ID-} ]] && command -v hr >/dev/null; then
  eval "$(hr shell-init zsh)"
fi
`
)

// 一项设置的状态。
const (
	stateMissing     = "missing"
	stateCurrent     = "current"
	stateOutdated    = "outdated"
	stateModified    = "modified"
	stateConflict    = "conflict"
	stateUnavailable = "unavailable"
)

// 设置的种类。前三种按客户端分别设置。
var perClient = []string{"skill", "prompt", "hook"}

// item 是一项可单独选择的设置。
type item interface {
	about() *itemInfo
	// key 是这项设置在记录中的位置，多个客户端共用同一份时相同。
	key(w *work) (string, error)
	inspect(w *work, records recordList) (state, detail string, err error)
	// install 只改 w 和 records。
	install(w *work, records *recordList, state string) error
	// adopt 在记录丢失时认出自己写入且未改动的内容，没有时返回 nil。
	adopt(w *work) (*record, error)
	// uninstall 返回 gone 表示写入的内容已经不在文件中。
	uninstall(w *work, r *record) (gone bool, err error)
}

type itemInfo struct {
	kind, slot, path string
	optional         bool
}

func (i *itemInfo) about() *itemInfo { return i }

func (i *itemInfo) id() string {
	if i.slot == "" {
		return i.kind
	}
	return i.kind + ":" + i.slot
}

// client 是所属的客户端，与客户端无关时为空。
func (i *itemInfo) client() string {
	if slices.Contains(perClient, i.kind) {
		return i.slot
	}
	return ""
}

func (i *itemInfo) key(w *work) (string, error) {
	real, err := w.real(i.path)
	return i.kind + "|" + real, err
}

func (i *itemInfo) adopt(*work) (*record, error) { return nil, nil }

// 带标记的文本段。标记里的摘要用来分辨“旧版”和“被用户改过”。

type style struct{ left, right string }

var markdown, shell = style{"<!-- ", " -->"}, style{"# ", ""}

func (s style) wrap(body string) string {
	return s.left + ownName + ":start sha256=" + digestOf(body)[:16] + s.right + "\n" + body + s.left + ownName + ":end" + s.right
}

type found struct {
	start, stop int
	intact      bool // 保持写入时的内容
}

// find 在文件中找出带标记的一段。没有时返回 nil。
func (s style) find(text, path string) (*found, error) {
	left, right := regexp.QuoteMeta(s.left)+ownName, regexp.QuoteMeta(s.right)
	starts := regexp.MustCompile(`(?m)^`+left+`:start(?: sha256=([0-9a-f]+))?`+right+`[ \t]*\r?\n`).FindAllStringSubmatchIndex(text, -1)
	ends := regexp.MustCompile(`(?m)^`+left+`:end`+right).FindAllStringIndex(text, -1)
	if len(starts) == 0 && len(ends) == 0 && !regexp.MustCompile(`(?m)^`+left+`:(?:start|end)\b`).MatchString(text) {
		return nil, nil
	}
	if len(starts) != 1 || len(ends) != 1 || starts[0][1] > ends[0][0] {
		return nil, txn.Problemf(textMarkers, path, ownName)
	}
	m := starts[0]
	body := strings.ReplaceAll(text[m[1]:ends[0][0]], "\r\n", "\n")
	return &found{m[0], ends[0][1], m[2] >= 0 && digestOf(body)[:16] == text[m[2]:m[3]]}, nil
}

type block struct {
	itemInfo
	body  string
	style style
}

var loadsRecovery = regexp.MustCompile(`shell-init\s+zsh|recovery\.zsh`)

// open 返回文件的实际路径、内容和其中带标记的一段。
func (b *block) open(w *work) (real, text string, f *found, err error) {
	if real, err = w.real(b.path); err == nil {
		if text, err = w.text(real); err == nil {
			f, err = b.style.find(text, real)
		}
	}
	return real, text, f, err
}

func (b *block) inspect(w *work, records recordList) (string, string, error) {
	_, text, f, err := b.open(w)
	if err != nil {
		return "", "", err
	}
	if b.kind == "zsh" {
		outside := text
		if f != nil {
			outside = text[:f.start] + text[f.stop:]
		}
		loaded := slices.ContainsFunc(splitLines(outside), func(line string) bool {
			code, _, _ := strings.Cut(line, "#")
			return loadsRecovery.MatchString(code)
		})
		if loaded && f != nil {
			return stateConflict, textZshTwice, nil
		}
		if loaded {
			return stateCurrent, textZshOwn, nil
		}
	}
	if f == nil {
		return stateMissing, "", nil
	}
	now := text[f.start:f.stop]
	if strings.ReplaceAll(now, "\r\n", "\n") == b.style.wrap(b.body) {
		return stateCurrent, "", nil
	}
	key, _ := b.key(w)
	// 有记录时以最后写入的内容为准，摘要自洽还不够。
	ours := f.intact && !slices.Contains(w.released, key)
	if r := records.get(key); r != nil {
		ours = strings.Contains(r.Piece, now)
	}
	if ours {
		return stateOutdated, "", nil
	}
	return stateModified, textBlockEdited, nil
}

func (b *block) install(w *work, records *recordList, state string) error {
	real, text, f, err := b.open(w)
	if err != nil {
		return err
	}
	newline := "\n"
	if strings.Contains(text, "\r\n") {
		newline = "\r\n"
	}
	ours := strings.ReplaceAll(b.style.wrap(b.body), "\n", newline)
	key, _ := b.key(w)
	r := &record{Key: key, ID: b.id(), Path: b.path, File: real, Piece: ours + newline}
	if f == nil {
		gap := newline + newline
		if text == "" || strings.HasSuffix(text, newline+newline) {
			gap = ""
		} else if strings.HasSuffix(text, "\n") {
			gap = newline
		}
		data, _ := w.read(real)
		r.Piece, r.Created = gap+ours+newline, data == nil
		records.set(r)
		return w.write(real, []byte(text+r.Piece), "", r.Piece, 0o644)
	}
	old := text[f.start:f.stop]
	if last := records.get(key); state == stateModified { // 用户要求覆盖。撤销时恢复被覆盖的内容
		r.Piece, r.Base = ours, &old
	} else if last != nil {
		if was, err := b.style.find(last.Piece, real); err == nil && was != nil {
			last.Piece = last.Piece[:was.start] + ours + last.Piece[was.stop:]
			r = last
		}
	}
	records.set(r)
	return w.write(real, []byte(text[:f.start]+ours+text[f.stop:]), old, ours, 0o644)
}

func (b *block) adopt(w *work) (*record, error) {
	key, err := b.key(w)
	if err != nil || slices.Contains(w.released, key) {
		return nil, err
	}
	real, text, f, err := b.open(w)
	if err != nil || f == nil {
		return nil, err
	}
	if !f.intact {
		return nil, txn.Problem(textBlockKept)
	}
	return &record{Key: key, ID: b.id(), Path: b.path, File: real, Piece: text[f.start:f.stop] + "\n"}, nil
}

var firstBreak = regexp.MustCompile(`^\r?\n`)

func (b *block) uninstall(w *work, r *record) (bool, error) {
	w.show(r.File, r.Path)
	text, err := w.text(r.File)
	if err != nil {
		return false, err
	}
	var rest string
	if strings.Count(text, r.Piece) == 1 {
		rest = strings.Replace(text, r.Piece, r.base(), 1)
	} else {
		f, err := b.style.find(text, r.File)
		if err != nil || f == nil {
			return f == nil && err == nil, err
		}
		if !strings.Contains(r.Piece, text[f.start:f.stop]) {
			return false, txn.Problem(textBlockChanged)
		}
		tail := text[f.stop:]
		if r.base() == "" {
			tail = firstBreak.ReplaceAllString(tail, "")
		}
		rest = text[:f.start] + r.base() + tail
	}
	data := []byte(rest)
	if r.Created && strings.TrimSpace(rest) == "" {
		data = nil
	}
	return false, w.write(r.File, data, r.Piece, r.base(), 0o644)
}

// entry 是加入 JSON 的一项。
type entry struct {
	itemInfo
	where []string
	slot  string // 为空表示加到数组末尾
	value any
}

// jsonObject 读取文件的文本和顶层对象。文件不存在或为空时对象为空。
func jsonObject(w *work, real string) (text string, doc map[string]any, err error) {
	if text, err = w.text(real); err != nil {
		return "", nil, err
	}
	doc = map[string]any{}
	if strings.TrimSpace(text) == "" {
		return text, doc, nil
	}
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return "", nil, txn.Problemf(textNotStandardJSON, real, err)
	}
	doc, ok := v.(map[string]any)
	if !ok {
		return "", nil, txn.Problemf(textTopNotObject, real)
	}
	return text, doc, nil
}

func (e *entry) add(w *work, records *recordList, key string) error {
	real, err := w.real(e.path)
	if err != nil {
		return err
	}
	data, err := w.read(real)
	if err != nil {
		return err
	}
	text, _, err := jsonObject(w, real)
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		text = "{}\n"
	}
	after, piece, made, err := jsonedit.Insert(text, e.where, e.slot, e.value)
	if err != nil {
		return txn.Problemf(textStructure, real, err)
	}
	value, err := json.Marshal(e.value)
	if err != nil {
		return err
	}
	records.remove(key)
	records.set(&record{Key: key, ID: e.id(), Path: e.path, File: real, Piece: piece, Created: data == nil, Made: made, Where: e.where, Slot: e.slot, Value: value})
	return w.write(real, []byte(after), "", strings.Trim(piece, "\n"), 0o600)
}

// drop 删去写入的一项。similar 判断被改过的内容是否还在。
func (e *entry) drop(w *work, r *record, similar func(doc map[string]any) bool) (gone bool, err error) {
	w.show(r.File, r.Path)
	data, err := w.read(r.File)
	if err != nil || data == nil {
		return err == nil, err
	}
	text, doc, err := jsonObject(w, r.File)
	if err != nil {
		return false, err
	}
	want, ok := jsonedit.Remove(text, r.Where, r.Slot, r.Value)
	if !ok {
		var at any = doc
		for _, name := range r.Where {
			m, _ := at.(map[string]any)
			at = m[name]
		}
		m, _ := at.(map[string]any)
		if _, here := m[r.Slot]; here || similar(doc) {
			return false, txn.Problem(textEntryChanged)
		}
		return true, nil
	}
	want = jsonedit.Prune(want, r.Made)
	// 整段删去可以连同格式还原为写入前的样子。结果与逐项删除不同时，以逐项删除为准。
	if strings.Count(text, r.Piece) == 1 {
		if whole := strings.Replace(text, r.Piece, "", 1); sameJSON(whole, want) {
			want = whole
		}
	}
	out := []byte(want)
	if r.Created && sameJSON(want, "{}") {
		out = nil
	}
	return false, w.write(r.File, out, strings.Trim(r.Piece, "\n"), "", 0o600)
}

func sameJSON(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	p, _ := json.Marshal(x)
	q, _ := json.Marshal(y)
	return string(p) == string(q)
}

// hook 是客户端的 SessionStart hook。
type hook struct {
	entry
	program string
}

type hookCommandEntry struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

func newHook(client, path, program string) *hook {
	h := &hook{entry{itemInfo: itemInfo{"hook", client, path, true}, where: []string{"hooks", "SessionStart"}}, program}
	h.value = map[string]any{"hooks": []hookCommandEntry{{"command", quote(program) + " hook " + client, 10}}}
	return h
}

// roleHook 在命令确实是运行角色 hook 时，返回其中的程序，否则为空。
func roleHook(command, client string) string {
	words, err := splitWords(command)
	if err != nil {
		return ""
	}
	for len(words) > 0 && (words[0] == "env" || words[0] == "exec" || assignment.MatchString(words[0])) {
		words = words[1:]
	}
	if len(words) == 3 && filepath.Base(words[0]) == "hr" && words[1] == "hook" && words[2] == client {
		return words[0]
	}
	return ""
}

var assignment = regexp.MustCompile(`^\w+=`)

type hookFound struct{ program, problem string }

// sessionHooks 列出与角色核验有关的 SessionStart hook。结构不符时报错，不猜测。
func sessionHooks(doc map[string]any, client, file string) (out []hookFound, err error) {
	object := func(v any, name string) map[string]any {
		m, ok := v.(map[string]any)
		if !ok && v != nil && err == nil {
			err = txn.Problemf(textHookShape, file, name)
		}
		return m
	}
	list := func(v any, name string) []any {
		if tables, ok := v.([]map[string]any); ok { // TOML 的表数组
			var all []any
			for _, t := range tables {
				all = append(all, t)
			}
			return all
		}
		l, ok := v.([]any)
		if !ok && v != nil && err == nil {
			err = txn.Problemf(textHookShape, file, name)
		}
		return l
	}
	const event = "SessionStart"
	mentions := regexp.MustCompile(`\bhr\b.*\bhook\b.*\b` + client + `\b`)
	for _, g := range list(object(doc["hooks"], "hooks")[event], "hooks."+event) {
		group := object(g, event)
		for _, h := range list(group["hooks"], event) {
			one := object(h, event)
			command, _ := one["command"].(string)
			if !mentions.MatchString(command) {
				continue
			}
			f := hookFound{program: roleHook(command, client)}
			if f.program == "" || one["type"] != "command" {
				f.problem = textHookUnclear
			} else if !coversStart(group["matcher"]) {
				f.problem = sprintf(textHookNarrow, group["matcher"])
			}
			out = append(out, f)
		}
	}
	return out, err
}

// coversStart 报告 matcher 是否包括启动和恢复。
func coversStart(matcher any) bool {
	text, ok := matcher.(string)
	if matcher == nil || text == "*" || ok && text == "" {
		return true
	}
	re, err := regexp.Compile(`^(?:` + text + `)$`)
	return ok && err == nil && re.MatchString("startup") && re.MatchString("resume")
}

func (h *hook) inspect(w *work, records recordList) (string, string, error) {
	real, err := w.real(h.path)
	if err != nil {
		return "", "", err
	}
	_, doc, err := jsonObject(w, real)
	if err != nil {
		return "", "", err
	}
	all, err := sessionHooks(doc, h.slotName(), real)
	if err != nil {
		return "", "", err
	}
	if h.slotName() == "codex" { // 也可以写在 config.toml 里
		more, err := codexTomlHooks(w)
		if err != nil {
			return "", "", err
		}
		all = append(all, more...)
	}
	switch {
	case len(all) > 1:
		return stateConflict, textHookMany, nil
	case len(all) == 1 && all[0].problem != "":
		return stateConflict, all[0].problem, nil
	case len(all) == 1:
		program := os.ExpandEnv(txn.Expand(all[0].program))
		if which(program) != "" || isFile(program) {
			return stateCurrent, "", nil
		}
		if key, _ := h.key(w); records.get(key) != nil && h.program != "" {
			return stateOutdated, sprintf(textHookGone, program), nil
		}
		return stateConflict, sprintf(textHookBroken, program), nil
	case h.program == "":
		return stateUnavailable, textNoSelf, nil
	}
	return stateMissing, "", nil
}

func (h *hook) slotName() string { return h.itemInfo.slot }

// codexTomlHooks 读取 config.toml 中的 hook。Codex 自己会改写这个文件，因此只取判断结果，不把它的全文计入摘要。
func codexTomlHooks(w *work) ([]hookFound, error) {
	file := txn.Physical(filepath.Join(codexHome(), "config.toml"))
	data, err := w.store.Read(file[1:])
	if err != nil {
		return nil, err
	}
	text, err := textOf(data, file)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := toml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, txn.Problemf(textTOML, file, err)
	}
	return sessionHooks(doc, "codex", file)
}

func (h *hook) install(w *work, records *recordList, _ string) error {
	key, err := h.key(w)
	if err != nil {
		return err
	}
	if old := records.get(key); old != nil { // 路径已变的旧内容
		if _, err := h.uninstall(w, old); err != nil {
			return err
		}
	}
	return h.add(w, records, key)
}

func (h *hook) uninstall(w *work, r *record) (bool, error) {
	return h.drop(w, r, func(doc map[string]any) bool {
		all, err := sessionHooks(doc, h.slotName(), r.File)
		return err != nil || len(all) > 0
	})
}

// roleItem 是注册表中的一个角色。
type roleItem struct{ entry }

type roleSpec struct {
	Kind string   `json:"kind"`
	Argv []string `json:"argv"`
}

func newRoleItem(name string, spec roleSpec) *roleItem {
	return &roleItem{entry{itemInfo: itemInfo{"role", name, registryPath(), false}, where: []string{"roles"}, slot: name, value: spec}}
}

func (r *roleItem) spec() roleSpec { return r.value.(roleSpec) }

func (r *roleItem) key(w *work) (string, error) {
	real, err := w.real(r.path)
	return "role|" + real + "|" + r.slot, err
}

func (r *roleItem) inspect(w *work, _ recordList) (string, string, error) {
	real, err := w.real(r.path)
	if err != nil {
		return "", "", err
	}
	_, doc, err := jsonObject(w, real)
	if err != nil {
		return "", "", err
	}
	all, ok := doc["roles"].(map[string]any)
	if !ok && doc["roles"] != nil {
		return "", "", txn.Problemf(textRolesShape, r.path)
	}
	have, ok := all[r.slot]
	if !ok {
		return stateMissing, "", nil
	}
	solo := r.spec() // 只差后台进程参数时也不改写
	solo.Argv = slices.DeleteFunc(slices.Clone(solo.Argv), func(a string) bool { return a == noDaemon })
	if equalJSON(have, r.value) || equalJSON(have, solo) {
		return stateCurrent, "", nil
	}
	return stateConflict, textRoleExists, nil
}

func equalJSON(a, b any) bool {
	p, _ := json.Marshal(a)
	q, _ := json.Marshal(b)
	return sameJSON(string(p), string(q))
}

func (r *roleItem) install(w *work, records *recordList, _ string) error {
	key, err := r.key(w)
	if err != nil {
		return err
	}
	return r.add(w, records, key)
}

func (r *roleItem) uninstall(w *work, rec *record) (bool, error) {
	return r.drop(w, rec, func(map[string]any) bool { return false })
}

// skill 是安装到客户端技能目录中的 outrider 技能。
type skill struct {
	itemInfo
	files map[string]string
}

func newSkill(client, root string) *skill {
	s := &skill{itemInfo{"skill", client, filepath.Join(root, ownName), false}, map[string]string{"SKILL.md": string(builtin("skill/SKILL.md"))}}
	for _, name := range []string{"handoff", "remote", "roles", "approval"} {
		file := "references/" + name + ".md"
		s.files[file] = string(builtin("skill/" + file))
	}
	return s
}

func (s *skill) source(name string) string {
	if name == manifest {
		return textManifest
	}
	return filepath.Join(guidesDir(), "skill", name)
}

func (s *skill) manifest() string {
	digests := map[string]string{}
	for name, text := range s.files {
		digests[name] = digestOf(text)
	}
	data, err := json.MarshalIndent(map[string]any{"schema": 1, "version": buildinfo.Current().Version, "files": digests}, "", "  ")
	if err != nil {
		panic(err)
	}
	return string(data) + "\n"
}

var skillFile = regexp.MustCompile(`^[\w-]+(?:[./][\w-]+)*$`)

// installed 返回确认由本工具写入的文件及摘要，没有时为 nil。检查、更新和撤销都以此为准。
//
// 有安装记录时只认记录，目录里的清单可能被改过。记录意外丢失时才依据清单，主动撤销后不再依据它。
func (s *skill) installed(w *work, real string, records recordList) (map[string]string, error) {
	key, err := s.key(w)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	if r := records.get(key); r != nil {
		for name, f := range r.Files {
			if f.New != "" {
				out[name] = f.New
			}
		}
		return out, nil
	}
	if slices.Contains(w.released, key) {
		return nil, nil
	}
	data, err := w.read(filepath.Join(real, manifest))
	if err != nil || data == nil {
		return nil, err
	}
	var v struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(data, &v); err != nil || v.Files == nil {
		return nil, txn.Problemf(textManifestBroken, filepath.Join(real, manifest))
	}
	for name, sum := range v.Files {
		if !skillFile.MatchString(name) {
			return nil, txn.Problemf(textManifestBroken, filepath.Join(real, manifest))
		}
		out[name] = sum
	}
	out[manifest] = txn.Digest(data)
	return out, nil
}

func (s *skill) inspect(w *work, records recordList) (string, string, error) {
	real, err := w.real(s.path)
	if err != nil {
		return "", "", err
	}
	if info, err := os.Stat(real); err == nil && !info.IsDir() {
		return "", "", txn.Problemf(textNotDir, real)
	}
	now, same, any := map[string]string{}, true, false
	for _, name := range slices.Sorted(maps.Keys(s.files)) {
		data, err := w.read(filepath.Join(real, name))
		if err != nil {
			return "", "", err
		}
		now[name] = txn.Digest(data)
		same = same && now[name] == digestOf(s.files[name])
		any = any || data != nil
	}
	listed, err := s.installed(w, real, records)
	if err != nil {
		return "", "", err
	}
	if same {
		return stateCurrent, "", nil
	}
	if isLink(s.path) && !slices.ContainsFunc(clientPlaces(), func(p clientPlace) bool {
		other := filepath.Join(p.skills, ownName)
		return !isLink(other) && txn.Physical(other) == real
	}) {
		return stateConflict, textSkillLink, nil
	}
	if !any {
		return stateMissing, "", nil
	}
	if listed == nil {
		return stateModified, textSkillForeign, nil
	}
	var changed []string
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		data, err := w.read(filepath.Join(real, name))
		if err != nil {
			return "", "", err
		}
		if txn.Digest(data) != listed[name] {
			changed = append(changed, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.files)) {
		if _, ok := listed[name]; !ok && now[name] != "" {
			changed = append(changed, name)
		}
	}
	if len(changed) > 0 {
		return stateModified, sprintf(textSkillEdited, strings.Join(changed, "、")), nil
	}
	return stateOutdated, "", nil
}

func (s *skill) install(w *work, records *recordList, _ string) error {
	real, err := w.real(s.path)
	if err != nil {
		return err
	}
	listed, err := s.installed(w, real, *records)
	if err != nil {
		return err
	}
	key, _ := s.key(w)
	before := map[string]fileRecord{}
	if r := records.get(key); r != nil {
		before = r.Files
	}
	wanted := maps.Clone(s.files)
	wanted[manifest] = s.manifest()
	names := slices.Sorted(maps.Keys(wanted))
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		if _, ok := wanted[name]; !ok {
			names = append(names, name)
		}
	}
	files := map[string]fileRecord{}
	for _, name := range names {
		file := filepath.Join(real, name)
		old, err := w.read(file)
		if err != nil {
			return err
		}
		had, err := textOf(old, file)
		if err != nil {
			return err
		}
		w.show(file, filepath.Join(s.path, name))
		known := txn.Digest(old) == listed[name]
		text, keep := wanted[name]
		if !keep && !known {
			continue // 旧版的文件被用户改过，留给用户
		}
		f := fileRecord{Base: before[name].Base}
		if !known && old != nil {
			f.Base = &had
		}
		var data []byte
		if keep {
			f.New, data = digestOf(text), []byte(text)
		}
		files[name] = f
		w.sources[file] = s.source(name)
		if txn.Digest(old) != txn.Digest(data) {
			if err := w.write(file, data, had, text, 0o644); err != nil {
				return err
			}
		}
	}
	records.set(&record{Key: key, ID: s.id(), Path: s.path, Dir: real, Files: files})
	return nil
}

func (s *skill) adopt(w *work) (*record, error) {
	real, err := w.real(s.path)
	if err != nil {
		return nil, err
	}
	listed, err := s.installed(w, real, nil)
	if err != nil || listed == nil {
		return nil, err
	}
	key, _ := s.key(w)
	files := map[string]fileRecord{}
	for name, sum := range listed {
		files[name] = fileRecord{New: sum}
	}
	return &record{Key: key, ID: s.id(), Path: s.path, Dir: real, Files: files}, nil
}

func (s *skill) uninstall(w *work, r *record) (bool, error) {
	names, now, any := slices.Sorted(maps.Keys(r.Files)), map[string][]byte{}, false
	var changed []string
	for _, name := range names {
		data, err := w.read(filepath.Join(r.Dir, name))
		if err != nil {
			return false, err
		}
		now[name] = data
		any = any || data != nil
		if data != nil && txn.Digest(data) != r.Files[name].New {
			changed = append(changed, name)
		}
	}
	if !any {
		return true, nil
	}
	if len(changed) > 0 {
		return false, txn.Problemf(textSkillKept, strings.Join(changed, "、"))
	}
	for _, name := range names {
		file, f := filepath.Join(r.Dir, name), r.Files[name]
		w.show(file, filepath.Join(r.Path, name))
		w.sources[file] = s.source(name)
		if now[name] == nil && (f.Base == nil || f.New != "") {
			continue
		}
		had, err := textOf(now[name], file)
		if err != nil {
			return false, err
		}
		var data []byte
		base := ""
		if f.Base != nil {
			base, data = *f.Base, []byte(*f.Base)
		}
		if err := w.write(file, data, had, base, 0o644); err != nil {
			return false, err
		}
	}
	return false, nil
}

// card 是放到本机供用户修改的一张角色卡。每张单独处理，用户可以只改其中一张。
type card struct {
	itemInfo
	text  string
	newer bool // 用户改过，内置的卡又有新版
}

func newCard(name string) *card {
	return &card{itemInfo: itemInfo{"card", name, filepath.Join(beside("cards"), name+".md"), true}, text: string(builtin("cards/" + name + ".md"))}
}

func cardKey(name, real string) string { return "card|" + real + "|" + name }

// allCards 是可以放到本机的卡，包括介绍。
func allCards() []string { return append([]string{"README"}, cardNames()...) }

func (c *card) source() string { return filepath.Join(guidesDir(), "cards", c.slot+".md") }

func (c *card) key(w *work) (string, error) {
	real, err := w.real(c.path)
	return cardKey(c.slot, real), err
}

// separate 确认将要改动的文件不是另一张卡。不同的卡通过软链接指向同一个文件时，改一张就会改到另一张，因此都不处理。
func (c *card) separate(real string) error {
	for _, name := range allCards() {
		if name != c.slot && txn.Physical(filepath.Join(filepath.Dir(c.path), name+".md")) == real {
			return txn.Problemf(textCardShared, c.slot+".md", name+".md", real)
		}
	}
	return nil
}

func (c *card) inspect(w *work, records recordList) (string, string, error) {
	real, err := w.real(c.path)
	if err != nil {
		return "", "", err
	}
	if err := c.separate(real); err != nil {
		return "", "", err
	}
	data, err := w.read(real)
	if err != nil {
		return "", "", err
	}
	r, now := records.get(cardKey(c.slot, real)), txn.Digest(data)
	switch {
	case data == nil:
		return stateMissing, "", nil
	case now == digestOf(c.text):
		return stateCurrent, "", nil
	case r == nil:
		return stateModified, textCardForeign, nil
	case now == r.New:
		return stateOutdated, "", nil
	case r.New == digestOf(c.text):
		return stateModified, textCardEdited, nil
	}
	c.newer = true
	// 说明中给出了内置卡的路径。
	if _, err := writeGuides(); err != nil {
		return "", "", err
	}
	return stateModified, sprintf(textCardNewer, c.source()), nil
}

func (c *card) install(w *work, records *recordList, state string) error {
	real, err := w.real(c.path)
	if err != nil {
		return err
	}
	data, err := w.read(real)
	if err != nil {
		return err
	}
	old, err := textOf(data, real)
	if err != nil {
		return err
	}
	r := &record{Key: cardKey(c.slot, real), ID: c.id(), Path: c.path, File: real, New: digestOf(c.text)}
	if last := records.get(r.Key); state == stateModified {
		r.Base = &old
	} else if last != nil {
		r.Base = last.Base
	}
	records.set(r)
	w.sources[real] = c.source()
	return w.write(real, []byte(c.text), old, c.text, 0o644)
}

func (c *card) adopt(w *work) (*record, error) {
	key, err := c.key(w)
	if err != nil {
		return nil, err
	}
	data, err := w.read(txn.Physical(c.path))
	if err == nil && txn.Digest(data) == digestOf(c.text) && !slices.Contains(w.released, key) {
		err = txn.Problem(textCardNoRecord)
	}
	return nil, err
}

func (c *card) uninstall(w *work, r *record) (bool, error) {
	// 链接可能已改指别处，以写入时的文件为准。
	if err := c.separate(r.File); err != nil {
		return false, err
	}
	w.show(r.File, r.Path)
	w.sources[r.File] = c.source()
	now, err := w.read(r.File)
	if err != nil || now == nil {
		return err == nil, err
	}
	if txn.Digest(now) != r.New {
		return false, txn.Problem(textCardKept)
	}
	var data []byte
	if r.Base != nil {
		data = []byte(*r.Base)
	}
	return false, w.write(r.File, data, string(now), r.base(), 0o644)
}

// 各客户端读取技能、全局规则和 hook 的位置。

type clientPlace struct{ name, skills, rules, hooks string }

func claudeHome() string { return envPath("CLAUDE_CONFIG_DIR", "~/.claude") }
func codexHome() string  { return envPath("CODEX_HOME", "~/.codex") }

// codexRules 是 Codex 实际读取的规则文件。它只读其中一个，override 非空时优先。
func codexRules() string {
	override := filepath.Join(codexHome(), "AGENTS.override.md")
	if data, err := os.ReadFile(override); err == nil && strings.TrimSpace(string(data)) != "" {
		return override
	}
	return filepath.Join(codexHome(), "AGENTS.md")
}

func clientPlaces() []clientPlace {
	home := homeDir()
	shared := filepath.Join(home, ".agents/skills")
	return []clientPlace{
		{"claude", filepath.Join(claudeHome(), "skills"), filepath.Join(claudeHome(), "CLAUDE.md"), filepath.Join(claudeHome(), "settings.json")},
		{"codex", shared, codexRules(), filepath.Join(codexHome(), "hooks.json")},
		{"devin", shared, filepath.Join(home, ".config/devin/AGENTS.md"), filepath.Join(home, ".config/devin/config.json")},
		{"agy", filepath.Join(home, ".gemini/config/skills"), filepath.Join(home, ".gemini/GEMINI.md"), ""},
	}
}

func catalog() (out []item) {
	self, _ := ownProgram()
	for _, p := range clientPlaces() {
		out = append(out, newSkill(p.name, p.skills), &block{itemInfo{"prompt", p.name, p.rules, false}, string(builtin("skill/prompt.md")), markdown})
		if p.hooks != "" {
			out = append(out, newHook(p.name, p.hooks, self))
		}
	}
	if runtime.GOOS == "darwin" {
		out = append(out, &block{itemInfo{"zsh", "", filepath.Join(envPath("ZDOTDIR", "~"), ".zshrc"), true}, zshText, shell})
	}
	for _, name := range allCards() {
		out = append(out, newCard(name))
	}
	return out
}

// look 检查一项设置，把错误也当作无法处理的状态。
func look(i item, w *work, records recordList) (state, detail string) {
	state, detail, err := i.inspect(w, records)
	if err != nil {
		return stateConflict, err.Error()
	}
	return state, detail
}
