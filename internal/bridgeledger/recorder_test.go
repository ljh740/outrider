package bridgeledger

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/ledger"
	"github.com/ljh740/outrider/internal/project"
)

func fixture(t *testing.T) (Recorder, Agent, Message) {
	t.Helper()
	root := t.TempDir()
	p := exec.Command("git", "-C", root, "init", "-q")
	if out, e := p.CombinedOutput(); e != nil {
		t.Fatalf("%s: %v", out, e)
	}
	return Recorder{StateDir: t.TempDir(), Runner: hcrun.Exec{}}, Agent{ID: "agent-a", Host: "host", Server: "server", Session: "session", Kind: "claude", Cwd: root, Name: "worker"}, Message{ID: "m_1", Source: "telegram-user", Mode: "when_idle", Text: "please review"}
}
func TestBridgeLifecycleDoesNotTurnReplyIntoAcceptance(t *testing.T) {
	ctx := context.Background()
	r, a, m := fixture(t)
	for _, phase := range []string{"queued", "queued", "sent", "sent", "received", "received"} {
		if err := r.Record(ctx, a, m, phase); err != nil {
			t.Fatal(phase, err)
		}
	}
	m.Reply = "verified evidence"
	m.Status = "completed"
	for i := 0; i < 2; i++ {
		if err := r.Record(ctx, a, m, "result"); err != nil {
			t.Fatal(err)
		}
	}
	pr, _ := project.Resolve(ctx, r.Runner, a.Cwd)
	s := ledger.Store{Root: r.StateDir}
	l, err := s.OpenLedger(ctx, pr.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	task, err := l.Show(ctx, TaskID(a, m))
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Events) != 4 || task.Status == "done" || !task.NeedsReview {
		t.Fatalf("%+v", task)
	}
	var prev = TaskID(a, m)
	a.Session = "replacement"
	if TaskID(a, m) == prev {
		t.Fatal("new session reused old task")
	}
}
func TestBridgeClosedTaskIsNotRedispatched(t *testing.T) {
	ctx := context.Background()
	r, a, m := fixture(t)
	if err := r.Record(ctx, a, m, "queued"); err != nil {
		t.Fatal(err)
	}
	pr, _ := project.Resolve(ctx, r.Runner, a.Cwd)
	s := ledger.Store{Root: r.StateDir}
	l, _ := s.OpenLedger(ctx, pr.ID, false)
	owner, _ := identity.Manual("ask-human")
	_, err := l.Append(ctx, TaskID(a, m), owner, ledger.EventInput{Schema: 1, Kind: "drop"})
	l.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Record(ctx, a, m, "queued"); err == nil {
		t.Fatal("closed task allowed redispatch")
	}
}

func TestBindingSurvivesRenameCwdChangeAndRecorderRestart(t *testing.T) {
	ctx := context.Background()
	r, a, m := fixture(t)
	original := a.Cwd
	if err := r.Record(ctx, a, m, "queued"); err != nil {
		t.Fatal(err)
	}
	_, other, _ := fixture(t)
	a.Cwd, a.Name = other.Cwd, "renamed"
	r = Recorder{StateDir: r.StateDir, Runner: hcrun.Exec{}}
	for _, phase := range []string{"queued", "received"} {
		if err := r.Record(ctx, a, m, phase); err != nil {
			t.Fatal(err)
		}
	}
	a.Cwd = filepath.Join(t.TempDir(), "no-longer-exists")
	m.Reply, m.Status = "review complete", "completed"
	if err := r.Record(ctx, a, m, "result"); err != nil {
		t.Fatal(err)
	}
	pr, err := project.Resolve(ctx, r.Runner, original)
	if err != nil {
		t.Fatal(err)
	}
	s := ledger.Store{Root: r.StateDir}
	projects, err := s.Projects(ctx)
	if err != nil || len(projects) != 1 || projects[0].ID != pr.ID {
		t.Fatalf("projects=%+v err=%v", projects, err)
	}
	l, err := s.OpenLedger(ctx, pr.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	task, err := l.Show(ctx, TaskID(a, m))
	if err != nil {
		t.Fatal(err)
	}
	if task.Title != "消息交接：worker" || len(task.Events) != 3 || !task.NeedsReview {
		t.Fatalf("%+v", task)
	}
	// 同一个消息 ID 的正文被篡改，仍必须拒绝，不能因固定归属而忽略内容冲突。
	m.Text = "changed request"
	if err := r.Record(ctx, a, m, "queued"); err == nil {
		t.Fatal("changed payload accepted")
	}
}
