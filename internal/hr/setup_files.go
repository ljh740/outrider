package hr

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/ljh740/outrider/internal/txn"
)

// setupStore 是以 / 为根的事务。写入位置分散在各客户端目录，都先解析为实际路径。
func setupStore() *txn.Store {
	return &txn.Store{Tool: "hr setup", Root: "/", Dir: filepath.Join(txn.Physical(envPath("XDG_STATE_HOME", "~/.local/state")), ownName, "setup")}
}

// record 说明一项设置写入了什么，撤销以它为准。各类设置只用其中一部分字段。
type record struct {
	Key     string                `json:"-"`
	ID      string                `json:"id"`
	Path    string                `json:"path"`           // 用户看到的路径
	File    string                `json:"file,omitempty"` // 实际写入的文件
	Created bool                  `json:"created,omitempty"`
	Piece   string                `json:"piece,omitempty"` // 写入的片段
	Base    *string               `json:"base,omitempty"`  // 被覆盖的原文
	New     string                `json:"new,omitempty"`   // 整份写入时的摘要
	Made    [][]string            `json:"made,omitempty"`  // 在 JSON 中顺带新建的容器
	Where   []string              `json:"where,omitempty"`
	Slot    string                `json:"slot,omitempty"`
	Value   json.RawMessage       `json:"value,omitempty"`
	Dir     string                `json:"dir,omitempty"` // 技能目录
	Files   map[string]fileRecord `json:"files,omitempty"`
}

type fileRecord struct {
	New  string  `json:"new"` // 为空表示删除了旧版的文件
	Base *string `json:"base,omitempty"`
}

func (r *record) base() string {
	if r.Base == nil {
		return ""
	}
	return *r.Base
}

// recordList 按写入顺序排列。在文件中是以 Key 为键的对象。
type recordList []*record

func (l recordList) MarshalJSON() ([]byte, error) {
	out := []byte{'{'}
	for i, r := range l {
		key, err := json.Marshal(r.Key)
		if err != nil {
			return nil, err
		}
		body, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out = append(out, ',')
		}
		out = append(append(append(out, key...), ':'), body...)
	}
	return append(out, '}'), nil
}

func (l *recordList) UnmarshalJSON(data []byte) error {
	var all map[string]*record
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	names, err := keys(data)
	*l = recordList{}
	for _, name := range names {
		if all[name] == nil {
			return errors.New(textNotObject)
		}
		all[name].Key = name
		*l = append(*l, all[name])
	}
	return err
}

func (l recordList) get(key string) *record {
	for _, r := range l {
		if r.Key == key {
			return r
		}
	}
	return nil
}

func (l *recordList) set(r *record) {
	for i, old := range *l {
		if old.Key == r.Key {
			(*l)[i] = r
			return
		}
	}
	*l = append(*l, r)
}

func (l *recordList) remove(key string) {
	*l = slices.DeleteFunc(*l, func(r *record) bool { return r.Key == key })
}

func (l recordList) keys() []string {
	out := []string{}
	for _, r := range l {
		out = append(out, r.Key)
	}
	return out
}

func (l recordList) clone() (out recordList) {
	data, err := json.Marshal(l)
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil {
		panic(err)
	}
	return out
}

type setupData struct {
	Records  recordList `json:"records"`
	Dirs     []string   `json:"dirs"`     // 由本工具新建的目录，撤销时清理
	Last     string     `json:"last"`     // 最近一次执行的摘要
	Released []string   `json:"released"` // 撤销后归还用户的位置
}

func loadSetup(s *txn.Store) (setupData, txn.State, error) {
	d := setupData{Dirs: []string{}, Released: []string{}}
	state, err := s.State()
	if err == nil && state.Data != nil && json.Unmarshal(state.Data, &d) != nil {
		err = txn.Problemf(textSetupBroken, s.Dir)
	}
	return d, state, err
}

// work 在内存中累积改动。多个项目可以改同一个文件，最后只写一次。
type work struct {
	store    *txn.Store
	order    []string // 按首次读取的顺序
	old, new map[string][]byte
	mode     map[string]fs.FileMode
	shown    map[string]string // 实际路径对应的、用户看到的路径
	diffs    map[string][]string
	sources  map[string]string
	// 撤销后归还用户的位置。留在那里的内容都属于用户，不再凭标记或清单认领。
	released []string
}

func newWork(s *txn.Store, d setupData) *work {
	return &work{store: s, old: map[string][]byte{}, new: map[string][]byte{}, mode: map[string]fs.FileMode{}, shown: map[string]string{},
		diffs: map[string][]string{}, sources: map[string]string{}, released: d.Released}
}

func (w *work) clone() *work {
	c := *w
	c.order, c.old, c.new, c.mode = slices.Clone(w.order), maps.Clone(w.old), maps.Clone(w.new), maps.Clone(w.mode)
	c.shown, c.diffs, c.sources = maps.Clone(w.shown), maps.Clone(w.diffs), maps.Clone(w.sources)
	return &c
}

func (w *work) show(real, path string) {
	if _, ok := w.shown[real]; !ok {
		w.shown[real] = path
	}
}

// real 解析软链接。链接本身不动，改写它指向的文件。
func (w *work) real(path string) (string, error) {
	for p := path; ; p = filepath.Dir(p) {
		if isLink(p) {
			if _, err := os.Stat(p); err != nil {
				return "", txn.Problemf(textDeadLink, p)
			}
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	real := txn.Physical(path)
	w.show(real, path)
	return real, nil
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

func (w *work) read(real string) ([]byte, error) {
	if data, ok := w.new[real]; ok {
		return data, nil
	}
	data, err := w.store.Read(real[1:])
	if err != nil {
		return nil, err
	}
	w.old[real], w.new[real], w.order = data, data, append(w.order, real)
	return data, nil
}

func (w *work) text(real string) (string, error) {
	data, err := w.read(real)
	if err != nil {
		return "", err
	}
	return textOf(data, real)
}

func textOf(data []byte, path string) (string, error) {
	if !utf8.Valid(data) {
		return "", txn.Problemf(textNotUTF8, path)
	}
	return string(data), nil
}

// write 记下一处改动。before 和 after 是本工具自己的片段，预览只展示它们，不带出文件里的其他内容。
func (w *work) write(real string, data []byte, before, after string, mode fs.FileMode) error {
	if _, err := w.read(real); err != nil {
		return err
	}
	w.new[real] = data
	if _, ok := w.mode[real]; !ok {
		w.mode[real] = mode
	}
	w.diffs[real] = append(slices.Clone(w.diffs[real]), diff(before, after)...)
	return nil
}

func (w *work) changes() []txn.Change {
	out := []txn.Change{}
	for _, p := range w.order {
		if before, after := w.old[p], w.new[p]; (before == nil) != (after == nil) || string(before) != string(after) {
			mode := w.mode[p]
			if mode == 0 {
				mode = 0o644
			}
			out = append(out, txn.Change{Path: p[1:], Old: before, New: after, Mode: mode})
		}
	}
	return out
}

// inputs 列出读过的每个文件：显示路径、实际路径、内容、权限和属主。
func (w *work) inputs() (out [][]any) {
	for _, p := range slices.Sorted(maps.Keys(w.old)) {
		var owner any
		if info, err := os.Lstat(p); err == nil {
			owner = []any{info.Mode().Perm(), info.Sys().(*syscall.Stat_t).Uid}
		}
		out = append(out, []any{w.shown[p], p, txn.Digest(w.old[p]), owner})
	}
	return out
}

// fileRow 说明一个文件将要怎样改动。
type fileRow struct {
	Path   string  `json:"path"`
	Diff   *string `json:"diff,omitempty"`
	Change string  `json:"change"` // create、update、delete
	Source string  `json:"source,omitempty"`
	Real   string  `json:"real_path,omitempty"`
	Link   string  `json:"link,omitempty"`
}

func (f *fileRow) target() string {
	if f.Real != "" {
		return f.Real
	}
	return f.Path
}

func (w *work) report(withDiff bool) []*fileRow {
	rows := []*fileRow{}
	for _, c := range w.changes() {
		real := "/" + c.Path
		row := &fileRow{Path: w.shown[real], Change: "update"}
		if row.Path == "" {
			row.Path = real
		}
		if c.Old == nil {
			row.Change = "create"
		} else if c.New == nil {
			row.Change = "delete"
		}
		text := strings.Join(w.diffs[real], "\n")
		if source := w.sources[real]; row.Change != "update" && source != "" { // 整份照抄的文件不重复列出全文
			text, row.Source = "", source
		}
		if withDiff {
			row.Diff = &text
		}
		if linked(row.Path) {
			row.Real, row.Link = real, textThroughLink
		}
		rows = append(rows, row)
	}
	return rows
}

// linked 报告路径是否经过软链接。主目录以上的各级不算。
func linked(path string) bool {
	home := homeDir()
	if !strings.HasPrefix(path, home+"/") {
		return isLink(path) || isLink(filepath.Dir(path))
	}
	for p := path; p != home; p = filepath.Dir(p) {
		if isLink(p) {
			return true
		}
	}
	return false
}

// madeDirs 列出本次会新建的目录，由外到内。
func (w *work) madeDirs() (out []string) {
	for _, c := range w.changes() {
		if c.New == nil {
			continue
		}
		for _, parent := range txn.Parents(c.Path) {
			if _, err := os.Stat("/" + parent); errors.Is(err, fs.ErrNotExist) && !slices.Contains(out, parent) {
				out = append(out, parent)
			}
		}
	}
	return out
}
