package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/ljh740/outrider/internal/bridgeledger"
)

// 审批组件的共享台账代码与独立 handoff 进程交替读写同一份隔离台账。
// 报告的版本必须等于数据库中实际写入的版本。
func TestStandaloneProgramSharesLedgerWithBridge(t *testing.T) {
	dir := t.TempDir()
	bin, state, repo := filepath.Join(dir, "handoff"), filepath.Join(dir, "state"), filepath.Join(dir, "repo")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	for _, c := range []*exec.Cmd{build, exec.Command("git", "init", "-q", repo)} {
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	run := func(stdin string, args ...string) map[string]any {
		t.Helper()
		c := exec.Command(bin, args...)
		c.Dir = repo
		c.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "HANDOFF_STATE_DIR=" + state}
		c.Stdin = strings.NewReader(stdin)
		out, err := c.Output()
		var v map[string]any
		if err != nil || json.Unmarshal(out, &v) != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return v
	}
	rec := bridgeledger.Recorder{StateDir: state}
	agent := bridgeledger.Agent{ID: "a", Host: "h", Server: "s", Session: "1", Kind: "codex", Cwd: repo, Name: "dev"}
	msg := bridgeledger.Message{ID: "m1", Source: "test", Mode: "when_idle", Text: "hello", Reply: "ok", Status: "completed"}
	record := func(phase string) {
		t.Helper()
		if err := rec.Record(t.Context(), agent, msg, phase); err != nil {
			t.Fatal(phase, err)
		}
	}
	id := bridgeledger.TaskID(agent, msg)
	record("queued")
	run(`{"schema":1,"kind":"note","event_id":"n1","body":"from handoff"}`, "append", id, "--input-file", "-", "--actor", "ask-human")
	record("sent")
	record("result")
	task := run("", "show", id)["task"].(map[string]any)
	if task["needs_review"] != true || len(task["events"].([]any)) != 4 {
		t.Fatal(task)
	}

	report := run("", "version")
	dbs, _ := filepath.Glob(filepath.Join(state, "projects", "*", "ledger.sqlite"))
	if len(dbs) != 1 {
		t.Fatal(dbs)
	}
	db, err := sql.Open("sqlite", dbs[0])
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v string
	if err := db.QueryRow("SELECT value FROM metadata WHERE key='schema_version'").Scan(&v); err != nil || v != fmt.Sprint(report["schema_version"]) {
		t.Fatal(v, report["schema_version"], err)
	}
}
