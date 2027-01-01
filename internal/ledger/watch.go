package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/identity"
)

// Mark 是等待判断需要的事件要点，不含正文、标题和证据。
type Mark struct {
	Seq       int64  `json:"seq"`
	EventID   string `json:"event_id"`
	Kind      string `json:"kind"`
	ActorID   string `json:"actor_id"`
	OwnerID   string `json:"owner_id"` // 事件发生时的发起方。之后任务可能被接管，不能用现在的发起方判断历史
	CreatedAt string `json:"created_at"`

	messageID, inReplyTo string
}

// Progress 是一个任务在某一时刻的进度，全部取自同一个 last_sequence 之内。
type Progress struct {
	TaskID, ParentTaskID, Status, Delivery string
	NeedsReview                            bool
	LastSeq                                int64
	Owner, Recipient                       identity.Actor
	Marks                                  []Mark
	LastEventAge                           time.Duration
}

// Progress 读取任务进度。只取元数据，不读取请求和事件正文。
func (l *Ledger) Progress(ctx context.Context, taskID string) (Progress, error) {
	p := Progress{TaskID: taskID}
	if err := checkID("task_id", taskID, true); err != nil {
		return p, err
	}
	var owner, recipient string
	var parent sql.NullString
	err := l.db.QueryRowContext(ctx, `SELECT owner_json, recipient_json, parent_task_id, status, delivery, needs_review, last_sequence FROM tasks WHERE task_id=?`, taskID).
		Scan(&owner, &recipient, &parent, &p.Status, &p.Delivery, &p.NeedsReview, &p.LastSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return p, apperr.NotFound("task %s not found", taskID)
	}
	if err != nil {
		return p, err
	}
	p.ParentTaskID = parent.String
	if err := errors.Join(json.Unmarshal([]byte(owner), &p.Owner), json.Unmarshal([]byte(recipient), &p.Recipient)); err != nil {
		return p, err
	}
	rows, err := l.db.QueryContext(ctx, `SELECT seq, event_id, kind, actor_id, created_at, COALESCE(message_id,''), COALESCE(in_reply_to,'')
		FROM events WHERE task_id=? AND seq<=? ORDER BY seq`, taskID, p.LastSeq)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	ownerID := ""
	for rows.Next() {
		var m Mark
		if err := rows.Scan(&m.Seq, &m.EventID, &m.Kind, &m.ActorID, &m.CreatedAt, &m.messageID, &m.inReplyTo); err != nil {
			return p, err
		}
		if m.Kind == "created" || m.Kind == "owner_recovered" {
			ownerID = m.ActorID
		}
		m.OwnerID = ownerID
		p.Marks = append(p.Marks, m)
	}
	if err := rows.Err(); err != nil {
		return p, err
	}
	if n := len(p.Marks); n > 0 {
		if at, err := time.Parse(time.RFC3339Nano, p.Marks[n-1].CreatedAt); err == nil {
			now := time.Now
			if l.store.Now != nil {
				now = l.store.Now
			}
			p.LastEventAge = max(0, now().Sub(at))
		}
	}
	return p, nil
}

// 等待的结论。空字符串表示还没有需要处理的变化。
const (
	WaitResult       = "result"
	WaitBlocked      = "blocked"
	WaitAwaitingUser = "awaiting_user"
	WaitClosed       = "closed"
	WaitDropped      = "dropped"
	WaitReopened     = "reopened"
	WaitRework       = "rework"
)

// Decision 是对进度的判断。Round 是当前轮次的起点，更早的结果不算数。
type Decision struct {
	Reason       string
	Event        *Mark
	Round        int64
	LatestResult *Mark
	ResultIsNew  bool // LatestResult 是否属于当前轮次
}

// Decide 判断游标之后是否有需要处理的变化。
//
// after 为 nil 时从当前轮次的起点看起，已有的结果立即返回。显式游标则依次处理其后的全部事件，
// 期间出现的重开和返修也会返回。viewer 是等待者的身份，可以为空，用于忽略它自己写下的进展。
//
// 轮次由 reopen 和再次派发划分。事件属于哪一轮按以下依据判断：
//   - 指明回复某次投递的事件跟随那次投递，与入账先后无关；
//   - 其余按先后顺序。关联编号无法识别时也按顺序，避免因填写错误丢掉真实结果。
func (p Progress) Decide(after *int64, viewer string) (Decision, error) {
	if after != nil && (*after < 0 || *after > p.LastSeq) {
		return Decision{Round: 1}, apperr.New(apperr.ExitConflict, "invalid_cursor", "--after %d is beyond the latest sequence %d of this task", *after, p.LastSeq)
	}
	self := p.Owner.ID == p.Recipient.ID
	r := p.rounds()
	d := Decision{Round: r.start}
	explicit, from := after != nil, int64(0)
	if explicit {
		from = *after
	} else if viewer != "" && viewer != p.Owner.ID && viewer == p.Recipient.ID {
		// 接收方等待的是发起方的处理，从自己最近一次提交之后看起。
		for _, m := range p.Marks {
			if m.ActorID == viewer {
				explicit, from = true, m.Seq
			}
		}
	}
	isResult := func(m Mark) bool { return m.Kind == "result" && m.ActorID == p.Recipient.ID }

	// base 是游标之后换过轮次这一事实本身，之后若有本轮的进展则以进展为准。
	base := Decision{}
	if n := len(r.changes); explicit && n > 0 && r.changes[n-1].mark.Seq > from {
		c := r.changes[n-1]
		base.Reason, base.Event = c.reason, &c.mark
		for _, m := range p.Marks {
			if c.reason == WaitRework && m.Seq <= from && m.Seq < r.start && m.ActorID == p.Recipient.ID && r.current(m) {
				base = Decision{} // 本轮的进展早已处理过，这里只是投递回执晚到
				break
			}
		}
	}
	d.Reason, d.Event = base.Reason, base.Event
	for _, m := range p.Marks {
		cur := r.current(m)
		if isResult(m) && (cur || !d.ResultIsNew) {
			d.LatestResult, d.ResultIsNew = &m, cur
		}
		if m.Seq <= from || !cur {
			continue
		}
		mine := viewer != "" && m.ActorID == viewer && !self
		reason := ""
		switch m.Kind {
		case "result":
			if isResult(m) && !mine {
				reason = WaitResult
			}
		case "blocked", "awaiting_user":
			if !mine {
				reason = m.Kind
			}
		case "started":
			if d.Reason != WaitResult {
				d.Reason, d.Event = base.Reason, base.Event
			}
		case "close":
			reason = WaitClosed
		case "drop":
			reason = WaitDropped
		}
		if reason != "" {
			d.Reason, d.Event = reason, &m
		}
	}
	return d, nil
}

type roundChange struct {
	reason string
	mark   Mark
}

// rounds 描述当前轮次。
type rounds struct {
	start    int64
	reopened int64            // 最近一次重开。此前的事件不可能属于本轮
	messages map[string]int64 // 投递编号 → 所属轮次的起点
	noted    map[string]int64 // 投递编号 → 发起方在投递前登记它的序号
	changes  []roundChange    // 需要告知等待者的轮次变化
}

func (p Progress) rounds() rounds {
	r := rounds{start: 1, messages: map[string]int64{}, noted: map[string]int64{}}
	sent := map[string]bool{}
	// 执行方回复过、但从未登记的编号。replied 出现时本轮还没有投递回执，可以确定是回执未到；
	// guessed 出现时已有别的回执，也可能是编号写错。
	replied, guessed := map[string]int64{}, map[string]int64{}
	delivered := false // 本轮是否投递过
	for _, m := range p.Marks {
		fromOwner := m.ActorID == m.OwnerID
		switch {
		case m.Kind == "reopen":
			r.start, r.reopened, delivered = m.Seq, m.Seq, false
			r.changes = append(r.changes, roundChange{WaitReopened, m})
		case m.Kind == "sent" && fromOwner:
			// 旧投递的重复回执，或换轮后才到的首次回执，都不是新的派发，也不改变原有归属。
			old, known := r.messages[m.messageID]
			if !known {
				old, known = replied[m.messageID]
			}
			if !known && delivered {
				old, known = guessed[m.messageID] // 本轮已有投递，更可能是补记旧回执
			}
			if m.messageID != "" && (sent[m.messageID] || (known && old != r.start)) {
				sent[m.messageID], r.messages[m.messageID] = true, old
				continue
			}
			if delivered {
				r.start = m.Seq
				r.changes = append(r.changes, roundChange{WaitRework, m})
			}
			r.messages[m.messageID] = r.start // 首次投递的回执可能晚于执行方的动作
			sent[m.messageID], delivered = true, true
		case m.Kind == "note" || m.Kind == "created":
			if _, ok := r.messages[m.messageID]; !ok && fromOwner && m.messageID != "" {
				r.messages[m.messageID], r.noted[m.messageID] = r.start, m.Seq
			}
		case m.ActorID == p.Recipient.ID:
			seen := replied
			if delivered {
				seen = guessed
			}
			if _, ok := seen[m.inReplyTo]; !ok && m.inReplyTo != "" {
				seen[m.inReplyTo] = r.start
			}
		}
	}
	for id, start := range replied { // 回执始终没有入账的投递
		if _, ok := r.messages[id]; !ok {
			r.messages[id] = start
		}
	}
	delete(r.messages, "")
	return r
}

func (r rounds) current(m Mark) bool {
	if m.Kind == "close" || m.Kind == "drop" {
		return m.Seq > r.start // 任务的终态，与它引用哪条消息无关
	}
	if m.Seq < r.reopened {
		return false
	}
	// 早于登记的“回复”不可能是真的，多半是编号写错，按先后顺序判断。
	if start, ok := r.messages[m.inReplyTo]; ok && m.Seq > r.noted[m.inReplyTo] {
		return start == r.start
	}
	return m.Seq > r.start
}
