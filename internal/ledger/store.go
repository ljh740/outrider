package ledger

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"time"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/project"
)

// Store 是状态根目录：registry.sqlite + projects/<project_id>/ledger.sqlite。
type Store struct {
	Root     string
	Hostname string
	Now      func() time.Time
}

// DefaultRoot 是没有指定 --state-dir 时的状态根目录。
func DefaultRoot(getenv func(string) string) (string, error) {
	if x := getenv("HANDOFF_STATE_DIR"); x != "" {
		return filepath.Abs(x)
	}
	if x := getenv("XDG_STATE_HOME"); x != "" && filepath.IsAbs(x) {
		return filepath.Join(x, "herdr-handoff"), nil
	}
	home := getenv("HOME")
	if home == "" {
		return "", apperr.New(apperr.ExitInternal, "state_dir_unknown", "HOME is not set; pass --state-dir")
	}
	return filepath.Join(home, ".local", "state", "herdr-handoff"), nil
}

func (s *Store) now() string {
	n := time.Now
	if s.Now != nil {
		n = s.Now
	}
	return n().UTC().Format(time.RFC3339Nano)
}

func (s *Store) registryPath() string { return filepath.Join(s.Root, "registry.sqlite") }

// LedgerPath 返回项目台账文件路径。
func (s *Store) LedgerPath(projectID string) string {
	return filepath.Join(s.Root, "projects", projectID, "ledger.sqlite")
}

// ProjectRecord 是注册表中的项目条目。
type ProjectRecord struct {
	project.Project
	AuthorityMachine string `json:"authority_machine"`
	RegisteredAt     string `json:"registered_at"`
	LastSeenAt       string `json:"last_seen_at"`
}

func (s *Store) openRegistry(ctx context.Context, readOnly bool) (*sql.DB, error) {
	db, err := openDB(s.registryPath(), readOnly)
	if err != nil {
		return nil, err
	}
	if readOnly {
		if err := checkMeta(ctx, db, map[string]string{"schema_version": "1", "kind": "registry"}); err != nil {
			db.Close()
			return nil, err
		}
		return db, nil
	}
	if err := migrate(ctx, db, registryDDL, map[string]string{"kind": "registry"}); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// Register 写入或刷新项目注册；同一 project_id 的 git dir 必须一致。
func (s *Store) Register(ctx context.Context, p project.Project) (ProjectRecord, error) {
	db, err := s.openRegistry(ctx, false)
	if err != nil {
		return ProjectRecord{}, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectRecord{}, err
	}
	defer tx.Rollback()
	now := s.now()
	rec, err := getProject(ctx, tx, p.ID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		rec = ProjectRecord{Project: p, AuthorityMachine: s.Hostname, RegisteredAt: now, LastSeenAt: now}
		_, err = tx.ExecContext(ctx, `INSERT INTO projects(project_id, name, git_common_dir, authority_machine, registered_at, last_seen_at) VALUES(?,?,?,?,?,?)`,
			p.ID, p.Name, p.GitCommonDir, s.Hostname, now, now)
	case err != nil:
		return ProjectRecord{}, err
	default:
		if rec.GitCommonDir != p.GitCommonDir {
			return ProjectRecord{}, apperr.New(apperr.ExitProject, "project_mismatch", "project %s is registered for %s", p.ID, rec.GitCommonDir)
		}
		rec.LastSeenAt = now
		_, err = tx.ExecContext(ctx, `UPDATE projects SET last_seen_at=? WHERE project_id=?`, now, p.ID)
	}
	if err != nil {
		return ProjectRecord{}, err
	}
	return rec, tx.Commit()
}

// Lookup 按 project_id 读取注册条目（只读）。
func (s *Store) Lookup(ctx context.Context, id string) (ProjectRecord, error) {
	db, err := s.openRegistry(ctx, true)
	if errors.Is(err, ErrNoLedger) {
		return ProjectRecord{}, apperr.New(apperr.ExitProject, "project_not_found", "project %s is not registered in %s", id, s.Root)
	}
	if err != nil {
		return ProjectRecord{}, err
	}
	defer db.Close()
	rec, err := getProject(ctx, db, id)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectRecord{}, apperr.New(apperr.ExitProject, "project_not_found", "project %s is not registered in %s", id, s.Root)
	}
	return rec, err
}

// Projects 列出所有已注册项目（只读，无注册表时为空）。
func (s *Store) Projects(ctx context.Context) ([]ProjectRecord, error) {
	db, err := s.openRegistry(ctx, true)
	if errors.Is(err, ErrNoLedger) {
		return []ProjectRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT project_id, name, git_common_dir, authority_machine, registered_at, last_seen_at FROM projects ORDER BY last_seen_at DESC, project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProjectRecord{}
	for rows.Next() {
		var r ProjectRecord
		if err := rows.Scan(&r.ID, &r.Name, &r.GitCommonDir, &r.AuthorityMachine, &r.RegisteredAt, &r.LastSeenAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func getProject(ctx context.Context, q rowQuerier, id string) (ProjectRecord, error) {
	var r ProjectRecord
	err := q.QueryRowContext(ctx, `SELECT project_id, name, git_common_dir, authority_machine, registered_at, last_seen_at FROM projects WHERE project_id=?`, id).
		Scan(&r.ID, &r.Name, &r.GitCommonDir, &r.AuthorityMachine, &r.RegisteredAt, &r.LastSeenAt)
	return r, err
}

// Ledger 是单个项目的台账连接。
type Ledger struct {
	db        *sql.DB
	store     *Store
	ProjectID string
}

// OpenLedger 打开项目台账；readOnly 时不创建文件，文件不存在返回 ErrNoLedger。
func (s *Store) OpenLedger(ctx context.Context, projectID string, readOnly bool) (*Ledger, error) {
	db, err := openDB(s.LedgerPath(projectID), readOnly)
	if err != nil {
		return nil, err
	}
	meta := map[string]string{"kind": "ledger", "project_id": projectID}
	if readOnly {
		meta["schema_version"] = "1"
		err = checkMeta(ctx, db, meta)
	} else {
		err = migrate(ctx, db, ledgerDDL, meta)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Ledger{db: db, store: s, ProjectID: projectID}, nil
}

func (l *Ledger) Close() error { return l.db.Close() }
