package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/identity"
)

var openStatuses = map[string]bool{"queued": true, "in_progress": true, "blocked": true, "awaiting_user": true}

// IsOpen 报告状态是否仍未关闭。
func IsOpen(status string) bool { return openStatuses[status] }

// Receipt 是 create/append 的回执；重复提交同一内容返回同一回执（duplicate=true）。
type Receipt struct {
	ProjectID    string `json:"project_id"`
	TaskID       string `json:"task_id"`
	EventID      string `json:"event_id"`
	Kind         string `json:"kind"`
	Seq          int64  `json:"seq"`
	AuthoritySeq int64  `json:"authority_seq"`
	CreatedAt    string `json:"created_at"`
	Status       string `json:"status"`
	NeedsReview  bool   `json:"needs_review"`
	Delivery     string `json:"delivery"`
	Duplicate    bool   `json:"duplicate"`
}

type eventHashInput struct {
	TaskID     string   `json:"task_id"`
	ActorID    string   `json:"actor_id"`
	Kind       string   `json:"kind"`
	Body       string   `json:"body"`
	SourceKind string   `json:"source_kind"`
	SourceRef  string   `json:"source_ref"`
	Evidence   []string `json:"evidence"`
	MessageID  string   `json:"message_id"`
	InReplyTo  string   `json:"in_reply_to"`
}

type createHashInput struct {
	Kind, Title, Request, OwnerID, RecipientID, ParentTaskID, SourceKind, SourceRef, MessageID, EventID string
	Evidence                                                                                            []string
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func conflict(code, format string, args ...any) error {
	return apperr.New(apperr.ExitConflict, code, format, args...)
}

// Create 新建任务（状态 queued）并写入 seq=1 的 created 事件；owner 为创建者。
func (l *Ledger) Create(ctx context.Context, owner, recipient identity.Actor, in CreateInput) (Receipt, error) {
	if err := in.Validate(); err != nil {
		return Receipt{}, err
	}
	explicitEvent := in.EventID != ""
	evidence := nonNil(in.Evidence)
	h := createHashInput{in.Kind, in.Title, in.Request, owner.ID, recipient.ID, in.ParentTaskID, in.SourceKind, in.SourceRef, in.MessageID, "", evidence}
	if explicitEvent {
		h.EventID = in.EventID
	}
	createHash := hashOf(h) // 不含 task_id：仅给 event_id 的重试也能比对内容

	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()

	// 幂等：先按显式 event_id 找回原任务（回执丢失后省略 task_id 重试的场景），再按 task_id。
	if explicitEvent {
		var gotTask, gotKind string
		err := tx.QueryRowContext(ctx, `SELECT task_id, kind FROM events WHERE event_id=?`, in.EventID).Scan(&gotTask, &gotKind)
		switch {
		case err == nil:
			if gotKind != "created" || (in.TaskID != "" && in.TaskID != gotTask) {
				return Receipt{}, conflict("idempotency_conflict", "event_id %s already belongs to another task or event", in.EventID)
			}
			in.TaskID = gotTask
		case !errors.Is(err, sql.ErrNoRows):
			return Receipt{}, err
		}
	}
	if in.TaskID != "" {
		var existing string
		err = tx.QueryRowContext(ctx, `SELECT create_hash FROM tasks WHERE task_id=?`, in.TaskID).Scan(&existing)
		switch {
		case err == nil:
			if existing != createHash {
				return Receipt{}, conflict("idempotency_conflict", "task %s already exists with different content", in.TaskID)
			}
			r, err := receiptFor(ctx, tx, l.ProjectID, in.TaskID, 1)
			r.Duplicate = true
			return r, err
		case !errors.Is(err, sql.ErrNoRows):
			return Receipt{}, err
		}
	} else {
		in.TaskID = newID("h-")
	}
	if !explicitEvent {
		in.EventID = newID("e-")
	}
	if in.ParentTaskID != "" {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tasks WHERE task_id=?`, in.ParentTaskID).Scan(&n); err != nil {
			return Receipt{}, err
		}
		if n == 0 {
			return Receipt{}, apperr.NotFound("parent task %s not found", in.ParentTaskID)
		}
	}
	now := l.store.now()
	if _, err := tx.ExecContext(ctx, `INSERT INTO tasks(task_id, project_id, kind, title, request, owner_id, owner_json, recipient_id, recipient_json,
		parent_task_id, source_kind, source_ref, status, needs_review, delivery, last_sequence, create_hash, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?, 'queued', 0, 'none', 1, ?, ?, ?)`,
		in.TaskID, l.ProjectID, in.Kind, in.Title, in.Request, owner.ID, mustJSON(owner), recipient.ID, mustJSON(recipient),
		nullable(in.ParentTaskID), in.SourceKind, nullable(in.SourceRef), createHash, now, now); err != nil {
		return Receipt{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(event_id, task_id, seq, actor_id, actor_json, kind, body, source_kind, source_ref, evidence_json, message_id, in_reply_to, content_hash, created_at)
		VALUES(?,?,1,?,?,'created','',?,?,?,?,NULL,?,?)`,
		in.EventID, in.TaskID, owner.ID, mustJSON(owner), in.SourceKind, nullable(in.SourceRef), mustJSON(evidence), nullable(in.MessageID), createHash, now); err != nil {
		return Receipt{}, err
	}
	r, err := receiptFor(ctx, tx, l.ProjectID, in.TaskID, 1)
	if err != nil {
		return Receipt{}, err
	}
	return r, tx.Commit()
}

type taskState struct {
	OwnerID, RecipientID, Status, Delivery string
	NeedsReview                            bool
	LastSeq                                int64
}

// Append 在单个 IMMEDIATE 事务内完成：幂等检查 → 身份权限 → 状态 → 序号 → 插入事件并更新投影。
func (l *Ledger) Append(ctx context.Context, taskID string, actor identity.Actor, in EventInput) (Receipt, error) {
	if err := checkID("task_id", taskID, true); err != nil {
		return Receipt{}, err
	}
	if err := in.Validate(); err != nil {
		return Receipt{}, err
	}
	evidence := nonNil(in.Evidence)
	hash := hashOf(eventHashInput{taskID, actor.ID, in.Kind, in.Body, in.SourceKind, in.SourceRef, evidence, in.MessageID, in.InReplyTo})

	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()

	var st taskState
	err = tx.QueryRowContext(ctx, `SELECT owner_id, recipient_id, status, delivery, needs_review, last_sequence FROM tasks WHERE task_id=?`, taskID).
		Scan(&st.OwnerID, &st.RecipientID, &st.Status, &st.Delivery, &st.NeedsReview, &st.LastSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, apperr.NotFound("task %s not found", taskID)
	}
	if err != nil {
		return Receipt{}, err
	}

	if in.EventID != "" {
		var gotTask, gotHash string
		var seq int64
		err := tx.QueryRowContext(ctx, `SELECT task_id, content_hash, seq FROM events WHERE event_id=?`, in.EventID).Scan(&gotTask, &gotHash, &seq)
		switch {
		case err == nil:
			if gotTask != taskID || gotHash != hash {
				return Receipt{}, conflict("idempotency_conflict", "event_id %s already exists with different content", in.EventID)
			}
			r, err := receiptFor(ctx, tx, l.ProjectID, taskID, seq)
			r.Duplicate = true
			return r, err
		case !errors.Is(err, sql.ErrNoRows):
			return Receipt{}, err
		}
	} else {
		in.EventID = newID("e-")
	}

	if err := authorize(st, actor.ID, in.Kind); err != nil {
		return Receipt{}, err
	}
	if in.ExpectedSequence != nil && *in.ExpectedSequence != st.LastSeq {
		e := apperr.New(apperr.ExitConflict, "sequence_conflict", "task %s is at sequence %d, expected %d", taskID, st.LastSeq, *in.ExpectedSequence)
		e.Retryable = true
		return Receipt{}, e
	}

	next := apply(st, in.Kind)
	seq := st.LastSeq + 1
	now := l.store.now()
	if _, err := tx.ExecContext(ctx, `INSERT INTO events(event_id, task_id, seq, actor_id, actor_json, kind, body, source_kind, source_ref, evidence_json, message_id, in_reply_to, content_hash, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.EventID, taskID, seq, actor.ID, mustJSON(actor), in.Kind, in.Body, nullable(in.SourceKind), nullable(in.SourceRef),
		mustJSON(evidence), nullable(in.MessageID), nullable(in.InReplyTo), hash, now); err != nil {
		return Receipt{}, err
	}
	closedAt := any(nil)
	if !IsOpen(next.Status) {
		closedAt = now
	}
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET status=?, delivery=?, needs_review=?, last_sequence=?, updated_at=?,
		closed_at=CASE WHEN ? IS NULL THEN NULL ELSE COALESCE(closed_at, ?) END
		WHERE task_id=? AND last_sequence=?`,
		next.Status, next.Delivery, next.NeedsReview, seq, now, closedAt, closedAt, taskID, st.LastSeq)
	if err != nil {
		return Receipt{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		e := apperr.New(apperr.ExitConflict, "sequence_conflict", "task %s changed concurrently", taskID)
		e.Retryable = true
		return Receipt{}, e
	}
	r, err := receiptFor(ctx, tx, l.ProjectID, taskID, seq)
	if err != nil {
		return Receipt{}, err
	}
	return r, tx.Commit()
}

// authorize 实现权限与状态规则：
// owner 独占 close/drop/reopen；参与者（owner 或 recipient）可提交其余事件；
// 已关闭任务只接受 owner 的 reopen。
func authorize(st taskState, actorID, kind string) error {
	isOwner := actorID == st.OwnerID
	if !isOwner && actorID != st.RecipientID {
		return apperr.Permission("actor %s is neither owner nor recipient of this task", actorID)
	}
	eff := eventKinds[kind]
	if eff == effOwner && !isOwner {
		return apperr.Permission("only the owner %s may %s this task", st.OwnerID, kind)
	}
	open := IsOpen(st.Status)
	if kind == "reopen" {
		if open {
			return apperr.InvalidState("task is %s; only closed tasks can be reopened", st.Status)
		}
		return nil
	}
	if !open {
		return apperr.InvalidState("task is %s; reopen it before further changes", st.Status)
	}
	return nil
}

// apply 计算事件对投影的效果；送达事件不改变业务状态，result 不自动关闭。
func apply(st taskState, kind string) taskState {
	switch kind {
	case "sent", "received", "send_failed", "delivery_unknown":
		// 异步发送回执可能晚于接收确认；确定性更高的事实不能被补记降级。
		rank := map[string]int{"none": 0, "send_failed": 1, "delivery_unknown": 1, "sent": 2, "received": 3}
		if rank[kind] >= rank[st.Delivery] {
			st.Delivery = kind
		}
	case "started":
		st.Status = "in_progress"
	case "blocked", "awaiting_user":
		st.Status = kind
	case "result":
		st.NeedsReview = true
	case "close":
		st.Status, st.NeedsReview = "done", false
	case "drop":
		st.Status, st.NeedsReview = "dropped", false
	case "reopen":
		st.Status, st.NeedsReview = "queued", false
	}
	return st
}

func receiptFor(ctx context.Context, q rowQuerier, projectID, taskID string, seq int64) (Receipt, error) {
	r := Receipt{ProjectID: projectID, TaskID: taskID, Seq: seq}
	err := q.QueryRowContext(ctx, `SELECT e.event_id, e.kind, e.authority_seq, e.created_at, t.status, t.needs_review, t.delivery
		FROM events e JOIN tasks t ON t.task_id=e.task_id WHERE e.task_id=? AND e.seq=?`, taskID, seq).
		Scan(&r.EventID, &r.Kind, &r.AuthoritySeq, &r.CreatedAt, &r.Status, &r.NeedsReview, &r.Delivery)
	return r, err
}

// Event 是事件的展示形态。
type Event struct {
	EventID      string          `json:"event_id"`
	TaskID       string          `json:"task_id"`
	Seq          int64           `json:"seq"`
	AuthoritySeq int64           `json:"authority_seq"`
	Actor        json.RawMessage `json:"actor"`
	Kind         string          `json:"kind"`
	Body         string          `json:"body"`
	SourceKind   *string         `json:"source_kind"`
	SourceRef    *string         `json:"source_ref"`
	Evidence     json.RawMessage `json:"evidence"`
	MessageID    *string         `json:"message_id"`
	InReplyTo    *string         `json:"in_reply_to"`
	CreatedAt    string          `json:"created_at"`
}

// Task 是任务投影的展示形态。
type Task struct {
	TaskID       string          `json:"task_id"`
	ProjectID    string          `json:"project_id"`
	Kind         string          `json:"kind"`
	Title        string          `json:"title"`
	Request      string          `json:"request,omitempty"`
	Owner        json.RawMessage `json:"owner"`
	Recipient    json.RawMessage `json:"recipient"`
	ParentTaskID *string         `json:"parent_task_id"`
	SourceKind   string          `json:"source_kind"`
	SourceRef    *string         `json:"source_ref"`
	Status       string          `json:"status"`
	Open         bool            `json:"open"`
	NeedsReview  bool            `json:"needs_review"`
	Delivery     string          `json:"delivery"`
	LastSequence int64           `json:"last_sequence"`
	CreatedAt    string          `json:"created_at"`
	UpdatedAt    string          `json:"updated_at"`
	ClosedAt     *string         `json:"closed_at"`
	LatestEvent  *Event          `json:"latest_event,omitempty"`
	LatestResult *Event          `json:"latest_result,omitempty"`
	Events       []Event         `json:"events,omitempty"`
}

// Filter 限定任务查询。OwnerID/RecipientID 在 SQL 中先筛任务，事件不按发送者过滤。
type Filter struct {
	OpenOnly    bool
	Status      string
	OwnerID     string
	RecipientID string
	// OtherProcesses 把上面两项改为匹配同一终端会话中的其他进程，例如 agent 重启之前的身份。
	OtherProcesses bool
	Limit          int
}

const taskCols = `task_id, project_id, kind, title, owner_json, recipient_json, parent_task_id, source_kind, source_ref,
	status, needs_review, delivery, last_sequence, created_at, updated_at, closed_at`

func scanTask(sc interface{ Scan(...any) error }) (Task, error) {
	var t Task
	var owner, recipient string
	err := sc.Scan(&t.TaskID, &t.ProjectID, &t.Kind, &t.Title, &owner, &recipient, &t.ParentTaskID, &t.SourceKind, &t.SourceRef,
		&t.Status, &t.NeedsReview, &t.Delivery, &t.LastSequence, &t.CreatedAt, &t.UpdatedAt, &t.ClosedAt)
	t.Owner, t.Recipient = json.RawMessage(owner), json.RawMessage(recipient)
	t.Open = IsOpen(t.Status)
	return t, err
}

const eventCols = `event_id, task_id, seq, authority_seq, actor_json, kind, body, source_kind, source_ref, evidence_json, message_id, in_reply_to, created_at`

func scanEvent(sc interface{ Scan(...any) error }) (Event, error) {
	var e Event
	var actor, evidence string
	err := sc.Scan(&e.EventID, &e.TaskID, &e.Seq, &e.AuthoritySeq, &actor, &e.Kind, &e.Body, &e.SourceKind, &e.SourceRef, &evidence, &e.MessageID, &e.InReplyTo, &e.CreatedAt)
	e.Actor, e.Evidence = json.RawMessage(actor), json.RawMessage(evidence)
	return e, err
}

// List 返回任务及其最近事件（来自任意参与者）与最近 result。
func (l *Ledger) List(ctx context.Context, f Filter) ([]Task, error) {
	var where []string
	var args []any
	if f.OpenOnly {
		where = append(where, `status IN ('queued','in_progress','blocked','awaiting_user')`)
	}
	if f.Status != "" {
		where = append(where, `status=?`)
		args = append(args, f.Status)
	}
	for _, c := range []struct{ column, id string }{{"owner_id", f.OwnerID}, {"recipient_id", f.RecipientID}} {
		switch prefix := identity.SessionPrefix(c.id); {
		case c.id == "":
		case !f.OtherProcesses:
			where, args = append(where, c.column+`=?`), append(args, c.id)
		case prefix == "":
			return []Task{}, nil
		default:
			where, args = append(where, c.column+`<>? AND substr(`+c.column+`,1,?)=?`), append(args, c.id, len(prefix), prefix)
		}
	}
	q := `SELECT ` + taskCols + ` FROM tasks`
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	q += ` ORDER BY updated_at DESC, task_id`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	rows, err := l.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	tasks := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		tasks = append(tasks, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range tasks {
		// 只取投影已覆盖的事件（seq <= last_sequence），避免与并发写入混成不一致快照。
		t := &tasks[i]
		if t.LatestEvent, err = l.oneEvent(ctx, `task_id=? AND seq<=? ORDER BY seq DESC`, t.TaskID, t.LastSequence); err != nil {
			return nil, err
		}
		if t.LatestResult, err = l.oneEvent(ctx, `task_id=? AND seq<=? AND kind='result' ORDER BY seq DESC`, t.TaskID, t.LastSequence); err != nil {
			return nil, err
		}
	}
	return tasks, nil
}

func (l *Ledger) oneEvent(ctx context.Context, cond string, args ...any) (*Event, error) {
	e, err := scanEvent(l.db.QueryRowContext(ctx, `SELECT `+eventCols+` FROM events WHERE `+cond+` LIMIT 1`, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// Show 返回单个任务的完整请求与全部事件（按任务内序号）。
func (l *Ledger) Show(ctx context.Context, taskID string) (Task, error) {
	t, err := scanTask(l.db.QueryRowContext(ctx, `SELECT `+taskCols+` FROM tasks WHERE task_id=?`, taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, apperr.NotFound("task %s not found", taskID)
	}
	if err != nil {
		return Task{}, err
	}
	if err := l.db.QueryRowContext(ctx, `SELECT request FROM tasks WHERE task_id=?`, taskID).Scan(&t.Request); err != nil {
		return Task{}, err
	}
	rows, err := l.db.QueryContext(ctx, `SELECT `+eventCols+` FROM events WHERE task_id=? AND seq<=? ORDER BY seq`, taskID, t.LastSequence)
	if err != nil {
		return Task{}, err
	}
	defer rows.Close()
	t.Events = []Event{}
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return Task{}, err
		}
		t.Events = append(t.Events, e)
	}
	return t, rows.Err()
}
