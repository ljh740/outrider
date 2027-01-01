package txn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/ljh740/outrider/internal/cmdline"
)

// Open 返回管理 root 的 Store，可以撤销。记录和备份放在用户状态目录，按 root 分开。
func Open(tool, root string) (*Store, error) {
	home := os.Getenv("XDG_STATE_HOME")
	if home == "" {
		home = "~/.local/state"
	}
	if err := errors.Join(Check(root), Check(home)); err != nil {
		return nil, err
	}
	root = Physical(root)
	base := filepath.Join(Physical(home), tool)
	if Overlaps(base, root) {
		return nil, Problemf(textOverlap, root, base)
	}
	sum := sha256.Sum256([]byte(root))
	return &Store{Tool: tool, Root: root, Dir: filepath.Join(base, hex.EncodeToString(sum[:])[:16]), Undo: true}, nil
}

// OpenApp 返回管理 Herdr App 目录的 Store。
func OpenApp(tool string) (*Store, error) {
	home := os.Getenv("HERDR_APP_HOME")
	if home == "" {
		home = "~/.config/herdr-app"
	}
	return Open(tool, home)
}

// Overlaps 报告两个目录是否相同或互相包含。按文件身份比较已存在的各级目录，不受名称写法影响。
func Overlaps(a, b string) bool {
	inside := func(child, parent string) bool {
		if child == parent || strings.HasPrefix(child, strings.TrimSuffix(parent, "/")+"/") {
			return true
		}
		want, err := os.Stat(parent)
		if err != nil {
			return false
		}
		for ; ; child = filepath.Dir(child) {
			if info, err := os.Stat(child); err == nil && os.SameFile(info, want) {
				return true
			}
			if child == filepath.Dir(child) {
				return false
			}
		}
	}
	return inside(a, b) || inside(b, a)
}

// SameRoot 在原位置已换成另一个目录时返回错误。记录中的文件不在这个目录里，不能据此撤销或删除。
func (s *Store) SameRoot(state State) error {
	if state.Replaced {
		return Problemf(textReplaced, s.Root, filepath.Join(s.Dir, "state.json"))
	}
	return nil
}

// undoable 是最近一次操作，以及撤销它所需的改动。
type undoable struct {
	journal
	changes []Change
}

// undoPlan 核对最近一次操作之后没有人修改过那些文件。
func (s *Store) undoPlan() (*undoable, error) {
	if err := s.EnsureIdle(); err != nil {
		return nil, err
	}
	state, err := s.State()
	if err != nil {
		return nil, err
	}
	if err := s.SameRoot(state); err != nil {
		return nil, err
	}
	if len(state.History) == 0 {
		return nil, Problem(textNothingToUndo)
	}
	last := state.History[len(state.History)-1]
	folder := filepath.Join(s.Dir, "txn", last.Txn)
	if last.Txn == "" || filepath.Base(last.Txn) != last.Txn {
		return nil, Problemf(textBroken, filepath.Join(s.Dir, "state.json"), textIncomplete)
	}
	if err := s.checkDir(folder); err != nil {
		return nil, err
	}
	u := &undoable{}
	if data, err := s.load(filepath.Join("txn", last.Txn, "journal.json"), &u.journal); err != nil {
		return nil, err
	} else if data == nil {
		return nil, Problemf(textBackup, folder)
	} else if Digest(data) != last.Journal {
		return nil, Problemf(textBroken, filepath.Join(folder, "journal.json"), textIncomplete)
	}
	var changed []string
	for i, f := range u.Files {
		now, err := s.Read(f.Path)
		if err != nil {
			return nil, err
		}
		if Digest(now) != f.New {
			changed = append(changed, filepath.Join(s.Root, f.Path))
			continue
		}
		old, err := s.backup(&u.journal, i)
		if err != nil {
			return nil, err
		}
		u.changes = append(u.changes, Change{f.Path, now, old, f.Mode})
	}
	if len(changed) > 0 {
		return nil, Problemf(textChangedSince, cmdline.List(changed), folder)
	}
	slices.Reverse(u.changes)
	return u, nil
}

// undo 执行 undoPlan 的结果，两者须在同一次 Lock 内。
func (s *Store) undo(ctx context.Context, u *undoable) error {
	before := u.Before
	if before == nil {
		before = json.RawMessage("null")
	}
	_, err := s.commit(ctx, u.changes, before, textUndoLabel+u.Label, u.Txn)
	if err == nil {
		s.RemoveEmpty(u.Dirs)
	}
	return err
}

// Tidy 在持有锁时删除空目录，返回仍留在其中的名称。
func (s *Store) Tidy(rel string) ([]string, error) {
	path, err := s.path(rel + "/x")
	if err != nil {
		return nil, err
	}
	if err := s.sameRoot(s.held); err != nil {
		return nil, err
	}
	path = filepath.Dir(path)
	if err := disk.rmdir(path); err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	names, err := readNames(path)
	slices.Sort(names)
	return names, err
}
