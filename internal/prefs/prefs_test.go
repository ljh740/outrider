package prefs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ljh740/outrider/internal/txn"
)

// 比较之后、写入之前本机文件有变化时，不能覆盖。
func TestChangesAfterPlanningWin(t *testing.T) {
	const theme = `{"background": "#101010", "foreground": "#eeeeee", "ansi": [` + `"#000000","#000000","#000000","#000000","#000000","#000000","#000000","#000000","#000000","#000000","#000000","#000000","#000000","#000000","#000000","#000000"]}`
	for rel, c := range map[string]struct{ now, want string }{
		"themes/new.json": {strings.Replace(theme, "#101010", "#222222", 1), theme},
		settingsFile:      {`{"zoom": 1}`, `{"zoom": 2}`},
		keysFile:          {`{"global": {"a": "tab.new"}}`, `{"global": {"a": "tab.next"}}`},
	} {
		for _, start := range []string{"", c.now} {
			for _, end := range []string{"", "别的内容"} {
				if start == end {
					continue
				}
				dir := t.TempDir()
				t.Setenv("XDG_STATE_HOME", dir+"/state")
				app, repo := dir+"/app", dir+"/repo"
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				put := func(root, text string) {
					t.Helper()
					file := filepath.Join(root, rel)
					must(os.MkdirAll(filepath.Dir(file), 0o755))
					if text == "" {
						os.Remove(file)
					} else {
						must(os.WriteFile(file, []byte(text), 0o644))
					}
				}
				put(repo, c.want)
				put(app, start)
				s, err := txn.Open(tool, app)
				must(err)
				release, err := s.Lock()
				must(err)
				p, err := planImport(s, []string{repo}, true)
				must(err)
				if len(p.changes) != 1 {
					t.Fatal(p.changes)
				}
				put(app, end)
				_, err = s.Commit(context.Background(), p.changes, p.next, "")
				release()
				if err == nil || !strings.Contains(err.Error(), "检查后被修改") {
					t.Fatal(rel, start, end, err)
				}
				if data, _ := os.ReadFile(filepath.Join(app, rel)); string(data) != end {
					t.Fatal(rel, string(data))
				}
			}
		}
	}
}
