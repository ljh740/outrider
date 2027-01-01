package ledger

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/strictjson"
)

var (
	owner     = mustManual("alice")
	recipient = mustManual("bob")
	stranger  = mustManual("mallory")
)

func mustManual(n string) identity.Actor {
	a, err := identity.Manual(n)
	if err != nil {
		panic(err)
	}
	return a
}

func newLedger(t *testing.T) (*Store, *Ledger) {
	t.Helper()
	s := &Store{Root: t.TempDir(), Hostname: "test"}
	l, err := s.OpenLedger(context.Background(), "ptest", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return s, l
}

func createInput(taskID string) CreateInput {
	return CreateInput{Schema: 1, TaskID: taskID, Kind: "handoff", Title: "title", Request: "please do x",
		Recipient: RecipientInput{ID: recipient.ID}, SourceKind: "user_direct"}
}

func mustCreate(t *testing.T, l *Ledger, taskID string) {
	t.Helper()
	if _, err := l.Create(context.Background(), owner, recipient, createInput(taskID)); err != nil {
		t.Fatal(err)
	}
}

func ev(kind string) EventInput { return EventInput{Schema: 1, Kind: kind} }

func code(err error) string {
	if err == nil {
		return ""
	}
	return apperr.From(err).Code
}

func TestConcurrentAppendsNoLostEvents(t *testing.T) {
	s, l := newLedger(t)
	mustCreate(t, l, "T1")
	const writers, each = 8, 15
	var wg sync.WaitGroup
	errs := make(chan error, writers*each)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			// 每个 writer 独立连接，模拟多个进程
			lw, err := s.OpenLedger(context.Background(), "ptest", false)
			if err != nil {
				errs <- err
				return
			}
			defer lw.Close()
			actor := owner
			if w%2 == 1 {
				actor = recipient
			}
			for i := 0; i < each; i++ {
				in := ev("note")
				in.Body = fmt.Sprintf("w%d-%d", w, i)
				if _, err := lw.Append(context.Background(), "T1", actor, in); err != nil {
					errs <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	task, err := l.Show(context.Background(), "T1")
	if err != nil {
		t.Fatal(err)
	}
	want := writers*each + 1
	if len(task.Events) != want || task.LastSequence != int64(want) {
		t.Fatalf("events=%d last_seq=%d want %d", len(task.Events), task.LastSequence, want)
	}
	for i, e := range task.Events {
		if e.Seq != int64(i+1) {
			t.Fatalf("event %d has seq %d", i, e.Seq)
		}
	}
}

func TestAppendIdempotencyAndConflict(t *testing.T) {
	_, l := newLedger(t)
	mustCreate(t, l, "T1")
	in := ev("note")
	in.EventID, in.Body = "n1", "hello"
	r1, err := l.Append(context.Background(), "T1", recipient, in)
	if err != nil {
		t.Fatal(err)
	}
	stale := int64(1) // 重试带过期 expected_sequence 也应返回原回执
	in.ExpectedSequence = &stale
	r2, err := l.Append(context.Background(), "T1", recipient, in)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Duplicate || r2.Seq != r1.Seq || r2.AuthoritySeq != r1.AuthoritySeq {
		t.Fatalf("retry receipt %+v vs %+v", r2, r1)
	}
	in.ExpectedSequence = nil
	in.Body = "changed"
	if _, err := l.Append(context.Background(), "T1", recipient, in); code(err) != "idempotency_conflict" {
		t.Fatalf("want idempotency_conflict, got %v", err)
	}
	in.Body = "hello"
	if _, err := l.Append(context.Background(), "T1", owner, in); code(err) != "idempotency_conflict" {
		t.Fatalf("same event_id by another actor: want conflict, got %v", err)
	}
}

func TestCreateRetryRecoversReceipt(t *testing.T) {
	_, l := newLedger(t)
	ctx := context.Background()
	// 只给 event_id：首次成功后回执丢失，重试应找回同一任务
	in := createInput("")
	in.EventID = "create-1"
	r1, err := l.Create(ctx, owner, recipient, in)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := l.Create(ctx, owner, recipient, in)
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Duplicate || r2.TaskID != r1.TaskID || r2.EventID != "create-1" {
		t.Fatalf("retry %+v vs %+v", r2, r1)
	}
	in.Title = "other"
	if _, err := l.Create(ctx, owner, recipient, in); code(err) != "idempotency_conflict" {
		t.Fatalf("want conflict, got %v", err)
	}
	// 显式 task_id 重试
	in2 := createInput("T2")
	if _, err := l.Create(ctx, owner, recipient, in2); err != nil {
		t.Fatal(err)
	}
	if r, err := l.Create(ctx, owner, recipient, in2); err != nil || !r.Duplicate {
		t.Fatalf("task_id retry: %+v %v", r, err)
	}
	if _, err := l.Create(ctx, stranger, recipient, in2); code(err) != "idempotency_conflict" {
		t.Fatalf("other owner same task_id: want conflict, got %v", err)
	}
	// event_id 指向非 created 事件
	note := ev("note")
	note.EventID = "n-1"
	if _, err := l.Append(ctx, "T2", owner, note); err != nil {
		t.Fatal(err)
	}
	in3 := createInput("")
	in3.EventID = "n-1"
	if _, err := l.Create(ctx, owner, recipient, in3); code(err) != "idempotency_conflict" {
		t.Fatalf("want conflict, got %v", err)
	}
	tasks, _ := l.List(ctx, Filter{})
	if len(tasks) != 2 {
		t.Fatalf("expected 2 tasks, got %d", len(tasks))
	}
}

func TestWrongActorDoesNotChangeState(t *testing.T) {
	_, l := newLedger(t)
	ctx := context.Background()
	mustCreate(t, l, "T1")
	for _, k := range []string{"started", "result", "note", "close", "sent"} {
		if _, err := l.Append(ctx, "T1", stranger, ev(k)); code(err) != "permission_denied" {
			t.Fatalf("%s by stranger: %v", k, err)
		}
	}
	for _, k := range []string{"close", "drop", "reopen"} {
		if _, err := l.Append(ctx, "T1", recipient, ev(k)); code(err) != "permission_denied" {
			t.Fatalf("%s by recipient: %v", k, err)
		}
	}
	task, _ := l.Show(ctx, "T1")
	if task.Status != "queued" || task.LastSequence != 1 || len(task.Events) != 1 {
		t.Fatalf("state changed: %+v", task)
	}
}

func TestLifecycle(t *testing.T) {
	_, l := newLedger(t)
	ctx := context.Background()
	mustCreate(t, l, "T1")
	step := func(a identity.Actor, kind string) Receipt {
		t.Helper()
		r, err := l.Append(ctx, "T1", a, ev(kind))
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		return r
	}
	if r := step(owner, "sent"); r.Status != "queued" || r.Delivery != "sent" {
		t.Fatalf("delivery changed business state: %+v", r)
	}
	if r := step(recipient, "received"); r.Status != "queued" || r.Delivery != "received" {
		t.Fatalf("%+v", r)
	}
	if r := step(recipient, "started"); r.Status != "in_progress" {
		t.Fatalf("%+v", r)
	}
	if r := step(recipient, "awaiting_user"); r.Status != "awaiting_user" {
		t.Fatalf("%+v", r)
	}
	r := step(recipient, "result")
	if r.Status != "awaiting_user" || !r.NeedsReview {
		t.Fatalf("result must not close: %+v", r)
	}
	// outbox：按 owner 筛任务，能看到 recipient 的 result
	tasks, err := l.List(ctx, Filter{OwnerID: owner.ID, OpenOnly: true})
	if err != nil || len(tasks) != 1 || tasks[0].LatestResult == nil || !strings.Contains(string(tasks[0].LatestResult.Actor), recipient.ID) {
		t.Fatalf("outbox missing recipient result: %+v %v", tasks, err)
	}
	if inbox, _ := l.List(ctx, Filter{RecipientID: recipient.ID}); len(inbox) != 1 {
		t.Fatalf("inbox: %+v", inbox)
	}
	if r := step(owner, "close"); r.Status != "done" || r.NeedsReview {
		t.Fatalf("%+v", r)
	}
	for _, k := range []string{"note", "started", "result", "close"} {
		if _, err := l.Append(ctx, "T1", owner, ev(k)); code(err) != "invalid_state" {
			t.Fatalf("%s on closed: %v", k, err)
		}
	}
	if tasks, _ := l.List(ctx, Filter{OwnerID: owner.ID, OpenOnly: true}); len(tasks) != 0 {
		t.Fatalf("closed task listed as open")
	}
	if r := step(owner, "reopen"); r.Status != "queued" {
		t.Fatalf("%+v", r)
	}
	if _, err := l.Append(ctx, "T1", owner, ev("reopen")); code(err) != "invalid_state" {
		t.Fatalf("reopen open task: %v", err)
	}
	if r := step(owner, "drop"); r.Status != "dropped" {
		t.Fatalf("%+v", r)
	}
	task, _ := l.Show(ctx, "T1")
	if task.ClosedAt == nil || len(task.Events) != 9 {
		t.Fatalf("closed_at=%v events=%d", task.ClosedAt, len(task.Events))
	}
}

func TestExpectedSequence(t *testing.T) {
	_, l := newLedger(t)
	mustCreate(t, l, "T1")
	in := ev("note")
	one := int64(1)
	in.ExpectedSequence = &one
	if _, err := l.Append(context.Background(), "T1", owner, in); err != nil {
		t.Fatal(err)
	}
	_, err := l.Append(context.Background(), "T1", owner, in)
	var e *apperr.Error
	if !errors.As(err, &e) || e.Code != "sequence_conflict" || !e.Retryable || e.Exit != apperr.ExitConflict {
		t.Fatalf("want retryable sequence_conflict, got %v", err)
	}
}

func TestEventsAppendOnly(t *testing.T) {
	_, l := newLedger(t)
	mustCreate(t, l, "T1")
	if _, err := l.db.Exec(`UPDATE events SET body='x'`); err == nil {
		t.Fatal("update allowed")
	}
	if _, err := l.db.Exec(`DELETE FROM events`); err == nil {
		t.Fatal("delete allowed")
	}
}

func TestNotFoundAndParent(t *testing.T) {
	_, l := newLedger(t)
	ctx := context.Background()
	if _, err := l.Append(ctx, "nope", owner, ev("note")); code(err) != "not_found" {
		t.Fatal(err)
	}
	in := createInput("child")
	in.ParentTaskID = "missing"
	if _, err := l.Create(ctx, owner, recipient, in); code(err) != "not_found" {
		t.Fatal(err)
	}
}

func TestDecodeStrict(t *testing.T) {
	cases := map[string]string{
		"unknown field": `{"schema":1,"kind":"note","bogus":1}`,
		"bad type":      `{"schema":"1","kind":"note"}`,
		"trailing":      `{"schema":1,"kind":"note"} {}`,
		"not json":      `kind=note`,
		"empty":         ``,
	}
	for name, in := range cases {
		var e EventInput
		if err := strictjson.Decode(strings.NewReader(in), &e); code(err) != "invalid_input" {
			t.Errorf("%s: %v", name, err)
		}
	}
	var e EventInput
	if err := strictjson.Decode(strings.NewReader(`{"schema":1,"kind":"bogus"}`), &e); err != nil {
		t.Fatal(err)
	}
	if code(e.Validate()) != "invalid_input" {
		t.Fatal("bad kind accepted")
	}
	c := createInput("T1")
	c.SourceKind = "user"
	if code(c.Validate()) != "invalid_input" {
		t.Fatal("bad source_kind accepted")
	}
	c = createInput("T1")
	c.Recipient = RecipientInput{ID: "x", Terminal: "t1"}
	if code(c.Validate()) != "invalid_input" {
		t.Fatal("ambiguous recipient accepted")
	}
}

// 版本号不同的台账读写都拒绝，也不改动文件中的版本号。
func TestUnsupportedSchemaIsRefused(t *testing.T) {
	s, l := newLedger(t)
	mustCreate(t, l, "T1")
	if _, err := l.db.Exec("UPDATE metadata SET value='2' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	for _, readOnly := range []bool{true, false} {
		if got, err := s.OpenLedger(context.Background(), l.ProjectID, readOnly); err == nil || got != nil {
			t.Fatal("打开了不支持的版本", readOnly)
		}
	}
	var v string
	if err := l.db.QueryRow("SELECT value FROM metadata WHERE key='schema_version'").Scan(&v); err != nil || v != "2" {
		t.Fatal(v, err)
	}
}

func TestReadOnlyOpenDoesNotCreate(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	if _, err := s.OpenLedger(context.Background(), "p1", true); !errors.Is(err, ErrNoLedger) {
		t.Fatal(err)
	}
	if ps, err := s.Projects(context.Background()); err != nil || len(ps) != 0 {
		t.Fatal(ps, err)
	}
	entries, _ := os.ReadDir(s.Root)
	if len(entries) != 0 {
		t.Fatalf("read-only open wrote %v", entries)
	}
}

func TestLateDeliveryReportDoesNotRegressAcknowledgement(t *testing.T) {
	_, l := newLedger(t)
	mustCreate(t, l, "late-report")
	ctx := context.Background()
	for _, kind := range []string{"received", "sent", "delivery_unknown", "send_failed"} {
		if _, err := l.Append(ctx, "late-report", owner, ev(kind)); err != nil {
			t.Fatal(err)
		}
	}
	task, err := l.Show(ctx, "late-report")
	if err != nil || task.Delivery != "received" {
		t.Fatal(task, err)
	}
	if len(task.Events) != 5 {
		t.Fatal("late reports must remain visible in audit history")
	}
}
