package askhuman

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/bridgeledger"
	"github.com/ljh740/outrider/internal/cli"
	"github.com/ljh740/outrider/internal/hcrun"
)

// 与父端真实 bridgeledger.Recorder 联编：隔离状态目录 + 临时 git 仓库。
func TestRealLedgerLifecycleResultNeedsReviewAndClosedNotRedispatched(t *testing.T) {
	te, bound := dispatchEnv(t, "codex", func(c Cmd) (Result, error) { return Result{}, nil })
	repo := filepath.Join(te.dir, "repo dir")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	state := filepath.Join(te.dir, "ledger state")
	te.Ledger = bridgeledger.Recorder{StateDir: state, Runner: hcrun.Exec{Timeout: 5 * time.Second}}
	bound["cwd"] = repo
	get := te.runner.fn
	te.runner.fn = func(c Cmd) (Result, error) { // agent 实际 cwd 位于临时仓库
		if c.Args[0] == "get" {
			j := hcTerminalJSON("codex", 4242)
			j["foreground"].(map[string]any)["cwd"] = repo
			return jsonResult(j), nil
		}
		return get(c)
	}
	m := msg("m1")
	if outcome, note := te.dispatchMessage(bound, m); outcome != "delivered" {
		t.Fatal(outcome, note)
	}
	la := ledgerAgent(bound, Snapshot{})
	taskID := bridgeledger.TaskID(la, ledgerMessage(m, ""))
	if sent := te.runner.named("hc"); !strings.Contains(sent[len(sent)-1].Args[2], "ledger_task_id: "+taskID) {
		t.Fatal("envelope does not carry the real ledger task id")
	}
	handoff := func(args ...string) map[string]any {
		t.Helper()
		var out bytes.Buffer
		code := cli.Main(context.Background(), cli.Env{Args: append([]string{"--state-dir", state, "--root", repo}, args...), Stdin: strings.NewReader(""),
			Stdout: &out, Stderr: &bytes.Buffer{}, Getenv: func(string) string { return "" }, Runner: hcrun.Exec{}, Hostname: "h", Cwd: repo, Now: time.Now})
		var v map[string]any
		json.Unmarshal(out.Bytes(), &v)
		if code != 0 {
			t.Fatalf("handoff %v: %d %s", args, code, out.String())
		}
		return v
	}
	task := handoff("show", taskID)["task"].(map[string]any)
	if task["status"] != "queued" || task["delivery"] != "sent" || task["needs_review"] != false {
		t.Fatalf("after send %v", task)
	}
	// ack + reply（经 MCP 工具同路径）
	ack := pendingEntry{Phase: "received", Agent: la, Message: ledgerMessage(m, "acknowledged")}
	if ok, err := te.recordOrKeep(context.Background(), ack); !ok || err != nil {
		t.Fatal(err)
	}
	m["reply"] = "已完成，证据见 x"
	res := pendingEntry{Phase: "result", Agent: la, Message: ledgerMessage(m, "completed")}
	if ok, err := te.recordOrKeep(context.Background(), res); !ok || err != nil {
		t.Fatal(err)
	}
	// 重复补记幂等
	if ok, err := te.recordOrKeep(context.Background(), res); !ok || err != nil {
		t.Fatal("replay not idempotent", err)
	}
	task = handoff("show", taskID)["task"].(map[string]any)
	if task["status"] == "done" || task["needs_review"] != true || task["delivery"] != "received" {
		t.Fatalf("completed must not close the business task: %v", task)
	}
	results := 0
	for _, e := range task["events"].([]any) {
		if e.(map[string]any)["kind"] == "result" {
			results++
		}
	}
	if results != 1 {
		t.Fatalf("results %d", results)
	}
	// 服务 owner 验收关闭后，同一消息不会再次投递
	var close bytes.Buffer
	code := cli.Main(context.Background(), cli.Env{Args: []string{"--state-dir", state, "--root", repo, "append", taskID, "--input-file", "-", "--actor", "ask-human"},
		Stdin: strings.NewReader(`{"schema":1,"kind":"close","body":"owner 核对后验收"}`), Stdout: &close, Stderr: &bytes.Buffer{},
		Getenv: func(string) string { return "" }, Runner: hcrun.Exec{}, Hostname: "h", Cwd: repo, Now: time.Now})
	if code != 0 {
		t.Fatal(close.String())
	}
	sends := countSends(te)
	if outcome, note := te.dispatchMessage(bound, m); outcome != "defer" || countSends(te) != sends {
		t.Fatalf("closed task redispatched: %s %s", outcome, note)
	}
}
