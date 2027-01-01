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

// RecoverInput 要求用户直接确认和已经核对的任务版本。
// 接管仅改变 owner；验收仍须单独 close。
type RecoverInput struct {
	Schema           int      `json:"schema"`
	EventID          string   `json:"event_id"`
	ExpectedOwner    string   `json:"expected_owner"`
	ExpectedSequence int64    `json:"expected_sequence"`
	UserConfirmed    bool     `json:"user_confirmed"`
	Reason           string   `json:"reason"`
	SourceKind       string   `json:"source_kind"`
	SourceRef        string   `json:"source_ref"`
	Evidence         []string `json:"evidence,omitempty"`
}

func (in RecoverInput) Validate() error {
	if in.Schema != InputSchema || !in.UserConfirmed || in.SourceKind != "user_direct" {
		return apperr.Invalid("recovery requires schema 1, user_confirmed=true and source_kind=user_direct")
	}
	if !identity.ValidID(in.ExpectedOwner) || in.ExpectedSequence < 1 {
		return apperr.Invalid("recovery requires expected_owner and expected_sequence >= 1")
	}
	for _, err := range []error{checkID("event_id", in.EventID, true), checkText("reason", strings.TrimSpace(in.Reason), maxText, true), checkText("source_ref", strings.TrimSpace(in.SourceRef), maxRef, true), checkCommon(in.SourceKind, in.SourceRef, in.Evidence, true)} {
		if err != nil {
			return err
		}
	}
	return nil
}

// RecoverOwner 在审计事件中保留原 owner；核验器必须查询权威机实时状态。
// 无法取得终止证据时拒绝接管，不能把网络错误当作会话结束。
func (l *Ledger) RecoverOwner(ctx context.Context, taskID string, actor identity.Actor, in RecoverInput, verifyEnded func(identity.Actor) (string, error)) (Receipt, error) {
	if err := checkID("task_id", taskID, true); err != nil {
		return Receipt{}, err
	}
	if err := in.Validate(); err != nil {
		return Receipt{}, err
	}
	if err := actor.Validate(); err != nil {
		return Receipt{}, err
	}
	if actor.Kind != identity.KindTerminal || !actor.Verified || verifyEnded == nil {
		return Receipt{}, apperr.Permission("recovery requires a verified terminal operator and live owner check")
	}
	hash := hashOf(struct {
		TaskID, ActorID string
		Input           RecoverInput
	}{taskID, actor.ID, in})
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return Receipt{}, err
	}
	defer tx.Rollback()
	var gotTask, gotHash string
	var seq int64
	err = tx.QueryRowContext(ctx, `SELECT task_id,content_hash,seq FROM events WHERE event_id=?`, in.EventID).Scan(&gotTask, &gotHash, &seq)
	if err == nil {
		if gotTask != taskID || gotHash != hash {
			return Receipt{}, conflict("idempotency_conflict", "recovery event has different content")
		}
		r, e := receiptFor(ctx, tx, l.ProjectID, taskID, seq)
		r.Duplicate = true
		return r, e
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, err
	}
	var ownerJSON, status string
	var last int64
	err = tx.QueryRowContext(ctx, `SELECT owner_json,status,last_sequence FROM tasks WHERE task_id=?`, taskID).Scan(&ownerJSON, &status, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, apperr.NotFound("task %s not found", taskID)
	}
	if err != nil {
		return Receipt{}, err
	}
	var old identity.Actor
	if err = json.Unmarshal([]byte(ownerJSON), &old); err != nil {
		return Receipt{}, err
	}
	if err = old.Validate(); err != nil {
		return Receipt{}, err
	}
	if old.ID != in.ExpectedOwner || last != in.ExpectedSequence {
		return Receipt{}, conflict("sequence_conflict", "owner or sequence changed; reread task before recovery")
	}
	if !IsOpen(status) {
		return Receipt{}, apperr.InvalidState("only open orphan tasks can be recovered")
	}
	if old.ID == actor.ID {
		return Receipt{}, apperr.InvalidState("this session already owns the task; recovery is not needed")
	}
	if old.Kind != identity.KindTerminal || !old.Verified || old.MachineID != actor.MachineID {
		return Receipt{}, apperr.Permission("only another verified terminal owner on the same authority can be recovered")
	}
	proof, err := verifyEnded(old)
	if err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(proof) == "" {
		return Receipt{}, apperr.Permission("owner termination evidence is missing")
	}
	body := mustJSON(struct {
		PreviousOwner identity.Actor `json:"previous_owner"`
		NewOwner      identity.Actor `json:"new_owner"`
		Reason        string         `json:"reason"`
		OwnerCheck    string         `json:"owner_check"`
	}{old, actor, in.Reason, proof})
	now := l.store.now()
	seq = last + 1
	_, err = tx.ExecContext(ctx, `INSERT INTO events(event_id,task_id,seq,actor_id,actor_json,kind,body,source_kind,source_ref,evidence_json,content_hash,created_at) VALUES(?,?,?,?,?,'owner_recovered',?,?,?,?,?,?)`, in.EventID, taskID, seq, actor.ID, mustJSON(actor), body, in.SourceKind, in.SourceRef, mustJSON(nonNil(in.Evidence)), hash, now)
	if err != nil {
		return Receipt{}, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET owner_id=?,owner_json=?,last_sequence=?,updated_at=? WHERE task_id=? AND owner_id=? AND last_sequence=?`, actor.ID, mustJSON(actor), seq, now, taskID, old.ID, last)
	if err != nil {
		return Receipt{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Receipt{}, err
	}
	if n != 1 {
		return Receipt{}, conflict("sequence_conflict", "task changed during recovery")
	}
	r, err := receiptFor(ctx, tx, l.ProjectID, taskID, seq)
	if err != nil {
		return Receipt{}, err
	}
	return r, tx.Commit()
}
