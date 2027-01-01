// Package txn 对一组文件作整体修改：要么全部生效，要么保持原状。
//
// 只处理调用者列出的文件。目标内容与计划时不同、路径含软链接或不是普通文件时拒绝执行。
// 写入前先备份，用内容摘要判断文件是否仍是本工具写入的样子，不符时停下并保留现状。
package txn

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ljh740/outrider/internal/cmdline"
)

// disk 是全部会改动磁盘的调用，测试由此在任意一步中断或报错。
var disk = struct {
	rename   func(from, to string) error
	remove   func(path string) error
	rmdir    func(path string) error
	mkdirAll func(path string, mode fs.FileMode) error
	sync     func(f *os.File) error
}{os.Rename, os.Remove, unix.Rmdir, os.MkdirAll, (*os.File).Sync}

// beforeWrite 在写入每个文件之前调用。测试用的程序由 pause.go 替换它，停在指定的一步。
var beforeWrite = func(ctx context.Context, path string) {}

// Problem 是可以直接展示给用户的错误。
type Problem string

func (p Problem) Error() string { return string(p) }
func (p Problem) Composed()     {}

// Conflict 表示中断后又有文件被修改，需要先决定是否保留。Hint 是命令行的处理办法。
type Conflict struct{ Reason, Hint string }

func (c Conflict) Error() string { return c.Reason + "\n" + c.Hint }
func (c Conflict) Unwrap() error { return Problem(c.Error()) }
func (c Conflict) Composed()     {}

// Problemf 按格式生成 Problem，参数中的控制字符会转义。
func Problemf(format string, args ...any) error { return Problem(cmdline.Textf(format, args...)) }

// Change 是一个文件的改动。Old、New 为 nil 表示不存在，两者都为 nil 时只确认文件一直不存在。
type Change struct {
	Path     string // 相对根目录的路径
	Old, New []byte
	Mode     fs.FileMode // 仅用于新建的文件，已有文件保留原权限
}

// Digest 返回内容摘要，不存在时为空。
func Digest(data []byte) string {
	if data == nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Store 保存一个根目录的记录和备份。
type Store struct {
	Tool string // 命令名，用于提示
	Root string // 被管理的目录
	Dir  string // 记录和备份的位置
	// Undo 保留每次操作的顺序和之前的数据，供撤销。记录也只对当时的那个根目录有效，原位置换成另一个目录后不再使用。
	Undo bool

	held string // 取得锁时的根目录，见 rootID
}

type file struct {
	Path string      `json:"path"`
	Old  string      `json:"old"`
	New  string      `json:"new"`
	Mode fs.FileMode `json:"mode"`
}

type journal struct {
	Schema int      `json:"schema"`
	Txn    string   `json:"txn"`
	Label  string   `json:"label"`
	Files  []file   `json:"files"`
	Dirs   []string `json:"dirs"`
	// 只在可以撤销时记录。
	Before json.RawMessage `json:"data_before,omitempty"`
	RootID string          `json:"root_id,omitempty"`
}

// step 是历史中的一次操作。Journal 是它的记录的摘要，记录被改动后不能用来撤销。
type step struct {
	Txn     string `json:"txn"`
	Journal string `json:"journal"`
}

// State 是已经生效的最后一次操作和调用者保存的数据。
type State struct {
	Schema  int             `json:"schema"`
	Root    string          `json:"root,omitempty"` // 供用户辨认
	RootID  string          `json:"root_id,omitempty"`
	Txn     string          `json:"txn"`
	History []step          `json:"history,omitempty"` // 可以撤销的操作，由早到晚
	Data    json.RawMessage `json:"data"`
	// Replaced 表示原位置已换成另一个目录，记录属于原来的那个。此时没有历史和数据。
	Replaced bool `json:"-"`
}

// Recovery 是还原的结果。
type Recovery struct {
	Label     string
	Committed bool     // 中断发生在最后一步，改动其实已经生效
	Restored  []string // 相对根目录
	Kept      []string // 中断后又被修改，保留现状
	Left      []string // 内容不符而保留的临时文件
}

// read 返回文件内容，不存在时为 nil。
func read(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, Problemf(textNotRegular, path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(disk.sync(f), f.Close())
}

func unchanged(path, want string) error {
	data, err := read(path)
	if err == nil && Digest(data) != want {
		err = Problemf(textChanged, path)
	}
	return err
}

// write 写好同目录的临时文件，再替换目标。给出 check 时，替换前要通过它。
func write(path string, data []byte, mode fs.FileMode, temp string, check func() error) (err error) {
	temp = filepath.Join(filepath.Dir(path), temp)
	f, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	made, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	defer func() {
		// 所在目录可能已被更换，同名的文件不一定是刚才创建的。无法确认时保留。
		if now, e := os.Lstat(temp); err != nil && e == nil && os.SameFile(made, now) {
			disk.remove(temp)
		}
	}()
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(mode), disk.sync(f), f.Close()); err != nil {
		return err
	}
	if check != nil {
		if err = check(); err != nil {
			return err
		}
	}
	if err = disk.rename(temp, path); err != nil {
		return err
	}
	if synced := syncDir(filepath.Dir(path)); synced != nil {
		return synced
	}
	return nil
}

// path 检查相对路径，并确认途中各级都是普通目录。
func (s *Store) path(rel string) (string, error) {
	if rel == "" || rel == "." || strings.HasPrefix(rel, "/") || filepath.Clean(rel) != rel || rel == ".." || strings.HasPrefix(rel, "../") || strings.ContainsAny(rel, "\\\x00") {
		return "", Problemf(textUnsafe, rel)
	}
	parent := s.Root
	for _, part := range strings.Split("./"+filepath.Dir(rel), "/") {
		parent = filepath.Join(parent, part)
		info, err := os.Lstat(parent)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", Problemf(textNotRegular, parent)
		}
	}
	return filepath.Join(s.Root, rel), nil
}

// Read 读取根目录中的文件，不存在时为 nil。
func (s *Store) Read(rel string) ([]byte, error) {
	path, err := s.path(rel)
	if err != nil {
		return nil, err
	}
	return read(path)
}

// 记录

// checkDir 确认状态目录和其中将要使用的各级目录都是本用户的普通目录。
func (s *Store) checkDir(inner ...string) error {
	for _, p := range append([]string{filepath.Dir(s.Dir), s.Dir, filepath.Join(s.Dir, "txn")}, inner...) {
		info, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
			return Problemf(textStateDir, p)
		}
	}
	return nil
}

func (s *Store) load(name string, v any) (data []byte, err error) {
	path := filepath.Join(s.Dir, name)
	if err := s.checkDir(); err != nil {
		return nil, err
	}
	if data, err = read(path); err != nil || data == nil {
		return nil, err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return nil, Problemf(textBroken, path, err)
	}
	return data, nil
}

func (s *Store) save(name string, v any) error {
	return write(filepath.Join(s.Dir, name), encode(v), 0o600, "."+name+"."+token()+".tmp", nil)
}

// State 返回当前记录，没有时为空记录。
func (s *Store) State() (State, error) {
	state := State{Schema: 1}
	data, err := s.load("state.json", &state)
	if err != nil {
		return state, err
	}
	if state.Schema != 1 {
		return state, Problemf(textOtherVersion, s.Dir, s.Tool)
	}
	if data != nil && (state.Txn == "" || state.Data == nil || s.Undo && state.RootID == "") {
		return state, Problemf(textBroken, filepath.Join(s.Dir, "state.json"), textIncomplete)
	}
	if data != nil && s.Undo {
		id, err := s.rootID()
		if err != nil {
			return state, err
		}
		if id != state.RootID {
			return State{Schema: 1, Txn: state.Txn, Replaced: true}, nil
		}
	}
	return state, nil
}

// rootID 识别根目录本身。同一位置换成另一个目录后结果不同，不存在时为空。
func (s *Store) rootID() (string, error) {
	info, err := os.Lstat(s.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return birth(s.Root, info), nil
}

func (s *Store) pending() (*journal, error) {
	var p journal
	have, err := s.load("pending.json", &p)
	if err != nil || have == nil {
		return nil, err
	}
	// 备份中有同样的一份，在 pending.json 之前写好。缺少或改动了内容的记录不能用来还原，也不能当作已经完成而清掉。
	path := filepath.Join(s.Dir, "pending.json")
	if p.Schema != 1 || p.Txn == "" || s.Undo && p.RootID == "" || filepath.Base(p.Txn) != p.Txn {
		return nil, Problemf(textBroken, path, textIncomplete)
	}
	backup := filepath.Join(s.Dir, "txn", p.Txn)
	if err := s.checkDir(backup); err != nil {
		return nil, err
	}
	want, err := read(filepath.Join(backup, "journal.json"))
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(have, want) {
		return nil, Problemf(textBroken, path, textIncomplete)
	}
	return &p, nil
}

// Unfinished 报告上次操作是否被中断。
func (s *Store) Unfinished() (bool, error) {
	p, err := s.pending()
	return p != nil, err
}

// EnsureIdle 在上次操作没有完成时返回错误。
func (s *Store) EnsureIdle() error {
	p, err := s.pending()
	if err == nil && p != nil {
		err = Problemf(textUnfinished, s.Tool)
	}
	return err
}

// Lock 取得修改权，不等待。
func (s *Store) Lock() (release func(), err error) {
	if err := s.checkDir(); err != nil {
		return nil, err
	}
	if err := disk.mkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(s.Dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, "lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if err == unix.EWOULDBLOCK {
			err = Problemf(textBusy, s.Tool)
		}
		return nil, err
	}
	// 取得锁之前目录可能被换掉，记录就不再对应它。
	if Physical(s.Root) != s.Root {
		f.Close()
		return nil, Problemf(textMoved, s.Root)
	}
	if s.held, err = s.rootID(); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// sameRoot 确认根目录仍是 id 那一个。计划和备份都针对它，换成别的目录后不能再写。
func (s *Store) sameRoot(id string) error {
	if !s.Undo {
		return nil
	}
	now, err := s.rootID()
	if err == nil && now != id {
		err = Problemf(textRootChanged, s.Root)
	}
	return err
}

// 执行

// Commit 在持有锁时执行改动，并保存调用者的数据。中途失败或 ctx 取消时自动还原。返回备份所在目录。
func (s *Store) Commit(ctx context.Context, changes []Change, data any, label string) (string, error) {
	return s.commit(ctx, changes, data, label, "")
}

// commit 执行改动。undo 是要撤销的操作号，它必须仍是最近的一次。
func (s *Store) commit(ctx context.Context, changes []Change, data any, label string, undo string) (_ string, err error) {
	if err := s.sameRoot(s.held); err != nil {
		return "", err
	}
	if err := s.EnsureIdle(); err != nil {
		return "", err
	}
	state, err := s.State()
	if err != nil {
		return "", err
	}
	saved, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	j := journal{Schema: 1, Txn: time.Now().Format("20060102-150405") + "-" + token(), Label: label, Files: []file{}, Dirs: []string{}}
	next := State{Schema: 1, Txn: j.Txn, Data: saved}
	if s.Undo {
		// 先建好根目录，才能记下是哪一个。没有成功时不留下空目录。
		if s.held == "" {
			defer func() {
				if err != nil && j.RootID != "" && s.sameRoot(j.RootID) == nil {
					disk.rmdir(s.Root)
				}
			}()
		}
		if err := disk.mkdirAll(s.Root, 0o777); err != nil {
			return "", err
		}
		if j.RootID, err = s.rootID(); err != nil {
			return "", err
		}
		if s.held == "" {
			s.held = j.RootID
		} else if err := s.sameRoot(s.held); err != nil {
			return "", err
		}
		j.Before, next.Root, next.RootID = state.Data, s.Root, j.RootID
		if state.Replaced { // 原来那个目录的记录另存一份
			old, err := read(filepath.Join(s.Dir, "state.json"))
			if err != nil {
				return "", err
			}
			if err := write(filepath.Join(s.Dir, "state-"+state.Txn+".json"), old, 0o600, ".state."+token()+".tmp", nil); err != nil {
				return "", err
			}
		}
	}
	backup := filepath.Join(s.Dir, "txn", j.Txn)
	if err := disk.mkdirAll(backup, 0o700); err != nil {
		return "", err
	}
	for i, c := range changes {
		path, err := s.path(c.Path)
		if err != nil {
			return "", err
		}
		now, err := read(path)
		if err != nil {
			return "", err
		}
		if (now == nil) != (c.Old == nil) || !bytes.Equal(now, c.Old) {
			return "", Problemf(textStale, path)
		}
		f := file{Path: c.Path, Old: Digest(c.Old), New: Digest(c.New), Mode: c.Mode}
		if c.Old != nil {
			if err := write(filepath.Join(backup, fmt.Sprint(i, ".old")), c.Old, 0o600, fmt.Sprint(i, ".tmp"), nil); err != nil {
				return "", err
			}
			info, err := os.Lstat(path)
			if err != nil {
				return "", err
			}
			f.Mode = info.Mode().Perm()
		}
		j.Files = append(j.Files, f)
		if c.New != nil {
			for _, parent := range Parents(c.Path) {
				if _, err := os.Lstat(filepath.Join(s.Root, parent)); errors.Is(err, fs.ErrNotExist) && !slices.Contains(j.Dirs, parent) {
					j.Dirs = append(j.Dirs, parent)
				}
			}
		}
	}
	text := encode(j)
	if err := write(filepath.Join(backup, "journal.json"), text, 0o600, "journal.tmp", nil); err != nil {
		return "", err
	}
	if undo != "" { // 撤销不改变更早的历史，因此可以继续向前撤销
		n := len(state.History) - 1
		if n < 0 || state.History[n].Txn != undo {
			return "", Problemf(textStale, filepath.Join(s.Dir, "state.json"))
		}
		next.History = state.History[:n]
	} else if s.Undo {
		next.History = append(state.History, step{j.Txn, Digest(text)})
	}
	if err := s.run(ctx, changes, j, next); err != nil {
		return "", s.abort(j.Txn, err)
	}
	return backup, nil
}

func (s *Store) run(ctx context.Context, changes []Change, j journal, next State) error {
	if err := s.save("pending.json", j); err != nil {
		return err
	}
	for i, f := range j.Files {
		beforeWrite(ctx, filepath.Join(s.Root, f.Path))
		if ctx.Err() != nil {
			return Problem(textInterrupted)
		}
		if err := s.put(&j, f, f.Old, changes[i].New); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return Problem(textInterrupted)
	}
	if err := s.sameRoot(j.RootID); err != nil {
		return err
	}
	if err := s.save("state.json", next); err != nil {
		return err
	}
	_, err := s.finish(j)
	return err
}

// put 把一个文件从摘要为 old 的内容改为 data。每次改动之前都确认根目录仍是 j 开始时的那个。
func (s *Store) put(j *journal, f file, old string, data []byte) error {
	check := func() error { return s.sameRoot(j.RootID) }
	if err := check(); err != nil {
		return err
	}
	path, err := s.path(f.Path)
	if err != nil {
		return err
	}
	if data != nil {
		if err := disk.mkdirAll(filepath.Dir(path), 0o777); err != nil {
			return err
		}
		return write(path, data, f.Mode, filepath.Base(path)+"."+j.Txn+"."+token()+".tmp", func() error {
			if err := check(); err != nil {
				return err
			}
			return unchanged(path, old)
		})
	}
	if err := unchanged(path, old); err != nil || old == "" {
		return err
	}
	if err := disk.remove(path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func (s *Store) abort(txn string, cause error) error {
	state, err := s.State()
	if err == nil {
		_, err = s.Recover(false)
	}
	if err != nil {
		return Problemf(textNotRestored, cause, err, s.Tool)
	}
	if _, known := errors.AsType[Problem](cause); known {
		return cause
	}
	if state.Txn == txn {
		return Problemf(textNotSynced, cause)
	}
	return Problemf(textRestored, cause)
}

// finish 删除强制中断遗留的临时文件，最后清除未完成标记。根目录换过时不碰其中的文件。返回内容不符而保留的临时文件。
func (s *Store) finish(j journal) (left []string, err error) {
	for _, f := range j.Files {
		if s.sameRoot(j.RootID) != nil {
			break
		}
		path, err := s.path(f.Path)
		if err != nil {
			continue // 所在目录已不可用
		}
		names, _ := readNames(filepath.Dir(path))
		for _, name := range names {
			if !strings.HasPrefix(name, filepath.Base(path)+"."+j.Txn+".") || !strings.HasSuffix(name, ".tmp") {
				continue
			}
			temp := filepath.Join(filepath.Dir(path), name)
			data, err := read(temp)
			// 刚建好还没写入的没有保留价值。写了一半或之后被改过的，由用户核对。
			if err != nil || data == nil || len(data) > 0 && Digest(data) != f.Old && Digest(data) != f.New {
				left = append(left, temp)
			} else if err := disk.remove(temp); err != nil {
				return left, err
			}
		}
	}
	if err := disk.remove(filepath.Join(s.Dir, "pending.json")); err != nil {
		return left, err
	}
	return left, syncDir(s.Dir)
}

// Recover 在持有锁时还原没有完成的操作。没有需要处理的内容时返回 nil。
// 有文件在中断后又被修改时不还原任何文件，除非 keepCurrent 要求保留它们。
func (s *Store) Recover(keepCurrent bool) (*Recovery, error) {
	j, err := s.pending()
	if err != nil || j == nil {
		return nil, err
	}
	state, err := s.State()
	if err != nil {
		return nil, err
	}
	done := &Recovery{Label: j.Label, Committed: state.Txn == j.Txn}
	id, err := s.rootID()
	if err != nil {
		return nil, err
	}
	other := s.Undo && id != j.RootID // 中断后换成了另一个目录，里面的文件都不是这次写入的
	if !done.Committed {
		kept := map[string]bool{}
		for _, f := range j.Files {
			// 既不是操作前也不是操作后的内容，说明中断后又被修改。
			if data, err := s.Read(f.Path); err != nil || other || Digest(data) != f.Old && Digest(data) != f.New {
				kept[f.Path] = true
				done.Kept = append(done.Kept, filepath.Join(s.Root, f.Path))
			}
		}
		if len(kept) > 0 && !keepCurrent {
			return nil, Conflict{cmdline.Textf(textKept, cmdline.List(done.Kept)), cmdline.Textf(textKeptHint, s.Tool, filepath.Join(s.Dir, "txn", j.Txn))}
		}
		for i, f := range slices.Backward(j.Files) {
			if kept[f.Path] {
				continue
			}
			if data, err := s.Read(f.Path); err != nil {
				return nil, err
			} else if Digest(data) == f.Old {
				continue
			}
			old, err := s.backup(j, i)
			if err != nil {
				return nil, err
			}
			if err := s.put(j, f, f.New, old); err != nil {
				return nil, err
			}
			done.Restored = append(done.Restored, f.Path)
		}
	}
	if !done.Committed && !other {
		if err := s.sameRoot(j.RootID); err != nil {
			return nil, err
		}
	}
	if done.Left, err = s.finish(*j); err != nil {
		return nil, err
	}
	if !done.Committed && !other {
		s.RemoveEmpty(j.Dirs)
	}
	return done, nil
}

func (s *Store) backup(j *journal, i int) ([]byte, error) {
	want := j.Files[i].Old
	if want == "" {
		return nil, nil
	}
	path := filepath.Join(s.Dir, "txn", j.Txn, fmt.Sprint(i, ".old"))
	if err := s.checkDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	data, err := read(path)
	if err == nil && Digest(data) != want {
		err = Problemf(textBackup, path)
	}
	return data, err
}

// RemoveEmpty 在持有锁时由内到外删除空目录，dirs 由外到内排列。不为空的保留，根目录换过时停下。
func (s *Store) RemoveEmpty(dirs []string) {
	for _, dir := range slices.Backward(dirs) {
		if s.sameRoot(s.held) != nil {
			return
		}
		if path, err := s.path(dir); err == nil {
			disk.rmdir(path)
		}
	}
}

// Parents 由外到内列出相对路径的各级上层目录，不含根目录。
func Parents(rel string) (out []string) {
	for dir := filepath.Dir(rel); dir != "."; dir = filepath.Dir(dir) {
		out = append(out, dir)
	}
	slices.Reverse(out)
	return out
}

func token() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func encode(v any) []byte {
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		panic(err)
	}
	return out.Bytes()
}
