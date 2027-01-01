package ledger

import (
	"context"
	"database/sql"
	"errors"

	"github.com/ljh740/outrider/internal/project"
)

// BindBridgeTask 在注册表事务中固定消息首次归属，跨进程重试也不能改投其他项目。
// resolve 仅首次调用；后续不依赖 agent 当前 cwd 或显示名称。
func (s *Store) BindBridgeTask(ctx context.Context, taskID string, resolve func() (project.Project, string, error)) (project.Project, string, error) {
	db, err := s.openRegistry(ctx, false)
	if err != nil {
		return project.Project{}, "", err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return project.Project{}, "", err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS bridge_bindings(task_id TEXT PRIMARY KEY, project_id TEXT NOT NULL, project_name TEXT NOT NULL, git_common_dir TEXT NOT NULL, title TEXT NOT NULL)`)
	if err != nil {
		return project.Project{}, "", err
	}
	var p project.Project
	var title string
	err = tx.QueryRowContext(ctx, `SELECT project_id, project_name, git_common_dir, title FROM bridge_bindings WHERE task_id=?`, taskID).Scan(&p.ID, &p.Name, &p.GitCommonDir, &title)
	if errors.Is(err, sql.ErrNoRows) {
		p, title, err = resolve()
		if err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO bridge_bindings VALUES(?,?,?,?,?)`, taskID, p.ID, p.Name, p.GitCommonDir, title)
		}
	}
	if err != nil {
		return project.Project{}, "", err
	}
	return p, title, tx.Commit()
}
