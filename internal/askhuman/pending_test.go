package askhuman

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ljh740/outrider/internal/bridgeledger"
)

func pendingFixture(t *testing.T) (*testEnv, bridgeledger.Agent, string) {
	te := newTestEnv(t, nil)
	dir, _ := te.pendingDir()
	return te, bridgeledger.Agent{ID: "a", Host: "h", Server: "srvA", Session: "s1", Kind: "codex", Cwd: "/w", Terminal: "t1", Name: "n"}, dir
}

func TestSavePendingNeverOverwritesPublishedEntry(t *testing.T) {
	te, a, dir := pendingFixture(t)
	p := pendingEntry{Phase: "sent", Agent: a, Message: bridgeledger.Message{ID: "m1", Status: "delivered"}}
	if err := te.savePending(p); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, pendingName(p))
	first := readFile(t, name)
	// 已发布的条目被保留：再次保存同一事件（不同 Created）不替换文件
	p.Created = 1
	if err := te.savePending(p); err != nil {
		t.Fatal(err)
	}
	if readFile(t, name) != first {
		t.Fatal("published pending entry was overwritten")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left: %v", entries)
	}
	if err := te.savePending(pendingEntry{Phase: "bogus", Agent: a, Message: p.Message}); err == nil {
		t.Fatal("unknown phase saved")
	}
	te.vars["ASK_HUMAN_LEDGER_PENDING_DIR"] = "/dev/null/sub"
	if err := te.savePending(p); err == nil {
		t.Fatal("unwritable dir must fail")
	}
}

func TestSentClearsUncertainOnlyForSameServerBinding(t *testing.T) {
	te, a, _ := pendingFixture(t)
	other := a
	other.Server = "srvB" // 另一台 Herdr server 上同名 session/消息 ID
	m := bridgeledger.Message{ID: "m1"}
	unc, sent := m, m
	unc.Status, sent.Status = "uncertain", "delivered"
	if err := te.savePending(pendingEntry{Phase: "uncertain", Agent: a, Message: unc}); err != nil {
		t.Fatal(err)
	}
	if err := te.savePending(pendingEntry{Phase: "sent", Agent: other, Message: sent}); err != nil {
		t.Fatal(err)
	}
	if left, err := te.flushPending(context.Background()); left != 0 || err != nil {
		t.Fatal(left, err)
	}
	got := strings.Join(te.ledger.got(), ",")
	if got != "uncertain:m1,sent:m1" && got != "sent:m1,uncertain:m1" {
		t.Fatalf("uncertain of server A must not be cleared by server B's sent: %s", got)
	}
}

func TestFlushKeepsCorruptUnknownAndMismatchedEntries(t *testing.T) {
	te, a, dir := pendingFixture(t)
	os.MkdirAll(dir, 0o700)
	good := pendingEntry{Version: 1, Phase: "received", Agent: a, Message: bridgeledger.Message{ID: "m1", Status: "acknowledged"}, Created: 1}
	bad := good
	bad.Phase = "bogus"
	mismatch := good
	mismatch.Message.ID = "m2"
	write := func(name string, v any) {
		b, _ := json.Marshal(v)
		writeFile(t, filepath.Join(dir, name), string(b))
	}
	writeFile(t, filepath.Join(dir, "result-corrupt.json"), "{not json")
	write(pendingName(bad), bad)
	write(pendingName(good), mismatch) // 文件名与内容不符（被改写）
	write("received-old-version.json", map[string]any{"version": 2, "phase": "received"})
	left, err := te.flushPending(context.Background())
	if err == nil || left != 0 {
		t.Fatalf("left %d err %v", left, err)
	}
	if len(te.ledger.got()) != 0 {
		t.Fatalf("recorded untrusted entries: %v", te.ledger.got())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 4 {
		t.Fatalf("entries removed: %v", entries)
	}
	if len(te.runner.calls) != 0 {
		t.Fatal("flush must never touch terminals")
	}
}
