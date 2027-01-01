// Package ledger 是 SQLite 协作台账：任务投影 + append-only 事件。
package ledger

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	_ "modernc.org/sqlite" // 纯 Go SQLite 驱动

	"github.com/ljh740/outrider/internal/apperr"
)

// SchemaVersion 是本程序读写的台账/注册表 schema 版本。
const SchemaVersion = 1

// ErrNoLedger 表示只读打开时台账文件尚不存在（视为空台账）。
var ErrNoLedger = errors.New("ledger does not exist yet")

// dsn 生成带转义的 SQLite URI，路径可含空格、#、? 等字符。
// 写事务统一 BEGIN IMMEDIATE，配合 busy_timeout 串行化并发写者。
func dsn(path string, readOnly bool) string {
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_txlock", "immediate")
	if readOnly {
		q.Add("mode", "ro")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
	}
	return u.String() + "?" + q.Encode()
}

func openDB(path string, readOnly bool) (*sql.DB, error) {
	if readOnly {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return nil, ErrNoLedger
		}
	} else if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, apperr.New(apperr.ExitInternal, "state_dir_unwritable", "cannot create state dir: %v", err)
	}
	db, err := sql.Open("sqlite", dsn(path, readOnly))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// 首次并发启用 WAL 可能直接返回 BUSY，SQLite 不一定调用 busy handler。
	// 只重试连接初始化的 BUSY，沿用事务的 10 秒等待预算；其他错误立即返回。
	deadline := time.Now().Add(10 * time.Second)
	for {
		err = db.Ping()
		var coded interface{ Code() int }
		if err == nil || !errors.As(err, &coded) || coded.Code()&255 != 5 || !time.Now().Before(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		db.Close()
		return nil, apperr.New(apperr.ExitInternal, "db_open_failed", "cannot open %s: %v", path, err)
	}
	return db, nil
}

// migrate 在一个事务内建表并写入 schema_version；版本更高时拒绝打开。
func migrate(ctx context.Context, db *sql.DB, ddl string, meta map[string]string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS metadata(key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		return err
	}
	var v string
	err = tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='schema_version'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return err
		}
		meta["schema_version"] = strconv.Itoa(SchemaVersion)
		for k, val := range meta {
			if _, err := tx.ExecContext(ctx, `INSERT INTO metadata(key, value) VALUES(?, ?)`, k, val); err != nil {
				return err
			}
		}
		return tx.Commit()
	case err != nil:
		return err
	}
	if n, _ := strconv.Atoi(v); n != SchemaVersion {
		return apperr.New(apperr.ExitInternal, "schema_unsupported", "schema_version %s is not supported (expected %d)", v, SchemaVersion)
	}
	return checkMeta(ctx, tx, meta)
}

func checkMeta(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, meta map[string]string) error {
	for k, want := range meta {
		var got string
		if err := q.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, k).Scan(&got); err != nil {
			return apperr.New(apperr.ExitInternal, "ledger_corrupt", "metadata %s missing: %v", k, err)
		}
		if got != want {
			return apperr.New(apperr.ExitInternal, "ledger_mismatch", "metadata %s is %q, expected %q", k, got, want)
		}
	}
	return nil
}

const ledgerDDL = `
CREATE TABLE tasks(
  task_id        TEXT PRIMARY KEY,
  project_id     TEXT NOT NULL,
  kind           TEXT NOT NULL CHECK(kind IN ('handoff','question')),
  title          TEXT NOT NULL,
  request        TEXT NOT NULL,
  owner_id       TEXT NOT NULL,
  owner_json     TEXT NOT NULL,
  recipient_id   TEXT NOT NULL,
  recipient_json TEXT NOT NULL,
  parent_task_id TEXT REFERENCES tasks(task_id),
  source_kind    TEXT NOT NULL,
  source_ref     TEXT,
  status         TEXT NOT NULL CHECK(status IN ('queued','in_progress','blocked','awaiting_user','done','dropped')),
  needs_review   INTEGER NOT NULL DEFAULT 0,
  delivery       TEXT NOT NULL DEFAULT 'none',
  last_sequence  INTEGER NOT NULL,
  create_hash    TEXT NOT NULL,
  created_at     TEXT NOT NULL,
  updated_at     TEXT NOT NULL,
  closed_at      TEXT
);
CREATE INDEX tasks_owner ON tasks(owner_id, status);
CREATE INDEX tasks_recipient ON tasks(recipient_id, status);
CREATE TABLE events(
  authority_seq INTEGER PRIMARY KEY AUTOINCREMENT,
  event_id      TEXT NOT NULL UNIQUE,
  task_id       TEXT NOT NULL REFERENCES tasks(task_id),
  seq           INTEGER NOT NULL,
  actor_id      TEXT NOT NULL,
  actor_json    TEXT NOT NULL,
  kind          TEXT NOT NULL,
  body          TEXT NOT NULL DEFAULT '',
  source_kind   TEXT,
  source_ref    TEXT,
  evidence_json TEXT NOT NULL DEFAULT '[]',
  message_id    TEXT,
  in_reply_to   TEXT,
  content_hash  TEXT NOT NULL,
  created_at    TEXT NOT NULL,
  UNIQUE(task_id, seq)
);
CREATE TRIGGER events_no_update BEFORE UPDATE ON events BEGIN SELECT RAISE(ABORT, 'events are append-only'); END;
CREATE TRIGGER events_no_delete BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT, 'events are append-only'); END;
`

const registryDDL = `
CREATE TABLE projects(
  project_id        TEXT PRIMARY KEY,
  name              TEXT NOT NULL,
  git_common_dir    TEXT NOT NULL UNIQUE,
  authority_machine TEXT NOT NULL,
  registered_at     TEXT NOT NULL,
  last_seen_at      TEXT NOT NULL
);
`
