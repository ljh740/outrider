package main

import (
	"database/sql"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// history 在客户端自己的会话数据库中执行一条建表或更新语句，再插入一行。
func (w *world) history(file, prepare, insert string, args ...any) {
	w.t.Helper()
	check(w.t, os.MkdirAll(filepath.Dir(file), 0o755))
	db, err := sql.Open("sqlite", file)
	check(w.t, err)
	defer db.Close()
	_, err = db.Exec(prepare)
	check(w.t, err)
	if insert != "" {
		_, err = db.Exec(insert, args...)
		check(w.t, err)
	}
}
