package ledger

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/ljh740/outrider/internal/apperr"
)

// InputSchema 是 create/append 输入 JSON 的版本。
const InputSchema = 1

// RecipientInput 指定接收方：完整 actor id，或由 CLI 通过 hc 解析的 terminal 地址。
type RecipientInput struct {
	ID       string `json:"id,omitempty"`
	Terminal string `json:"terminal,omitempty"`
}

// CreateInput 是 create 的输入。
type CreateInput struct {
	Schema       int            `json:"schema"`
	TaskID       string         `json:"task_id,omitempty"`
	EventID      string         `json:"event_id,omitempty"`
	Kind         string         `json:"kind"`
	Title        string         `json:"title"`
	Request      string         `json:"request"`
	Recipient    RecipientInput `json:"recipient"`
	ParentTaskID string         `json:"parent_task_id,omitempty"`
	SourceKind   string         `json:"source_kind"`
	SourceRef    string         `json:"source_ref,omitempty"`
	Evidence     []string       `json:"evidence,omitempty"`
	MessageID    string         `json:"message_id,omitempty"`
}

// EventInput 是 append 的输入。
type EventInput struct {
	Schema           int      `json:"schema"`
	EventID          string   `json:"event_id,omitempty"`
	Kind             string   `json:"kind"`
	Body             string   `json:"body,omitempty"`
	SourceKind       string   `json:"source_kind,omitempty"`
	SourceRef        string   `json:"source_ref,omitempty"`
	Evidence         []string `json:"evidence,omitempty"`
	MessageID        string   `json:"message_id,omitempty"`
	InReplyTo        string   `json:"in_reply_to,omitempty"`
	ExpectedSequence *int64   `json:"expected_sequence,omitempty"`
}

var (
	idRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	sourceKinds = map[string]bool{"user_direct": true, "agent_relay": true, "tool_observation": true, "manual": true}
)

const (
	maxTitle    = 300
	maxText     = 64 * 1024
	maxRef      = 2048
	maxEvidence = 50
)

// ValidID 判断是否为合法的任务、事件或尝试编号。
func ValidID(v string) bool { return idRe.MatchString(v) }

func checkID(field, v string, required bool) error {
	if v == "" {
		if required {
			return apperr.Invalid("%s is required", field)
		}
		return nil
	}
	if !idRe.MatchString(v) {
		return apperr.Invalid("%s %q must match [A-Za-z0-9][A-Za-z0-9._:-]{0,127}", field, v)
	}
	return nil
}

func checkText(field, v string, max int, required bool) error {
	if required && v == "" {
		return apperr.Invalid("%s is required", field)
	}
	if !utf8.ValidString(v) {
		return apperr.Invalid("%s must be valid UTF-8", field)
	}
	if len(v) > max {
		return apperr.Invalid("%s exceeds %d bytes", field, max)
	}
	return nil
}

func checkCommon(sourceKind, sourceRef string, evidence []string, sourceRequired bool) error {
	if sourceKind == "" && sourceRequired {
		return apperr.Invalid("source_kind is required (user_direct|agent_relay|tool_observation|manual)")
	}
	if sourceKind != "" && !sourceKinds[sourceKind] {
		return apperr.Invalid("source_kind %q must be user_direct|agent_relay|tool_observation|manual", sourceKind)
	}
	if err := checkText("source_ref", sourceRef, maxRef, false); err != nil {
		return err
	}
	if len(evidence) > maxEvidence {
		return apperr.Invalid("evidence has more than %d items", maxEvidence)
	}
	for _, e := range evidence {
		if err := checkText("evidence item", e, maxRef, true); err != nil {
			return err
		}
	}
	return nil
}

// Validate 校验 create 输入（recipient 的解析在 CLI 层完成）。
func (in *CreateInput) Validate() error {
	if in.Schema != InputSchema {
		return apperr.Invalid("schema must be %d", InputSchema)
	}
	if in.Kind != "handoff" && in.Kind != "question" {
		return apperr.Invalid("kind must be handoff or question")
	}
	for _, c := range []error{
		checkID("task_id", in.TaskID, false),
		checkID("event_id", in.EventID, false),
		checkID("parent_task_id", in.ParentTaskID, false),
		checkID("message_id", in.MessageID, false),
		checkText("title", in.Title, maxTitle, true),
		checkText("request", in.Request, maxText, true),
		checkCommon(in.SourceKind, in.SourceRef, in.Evidence, true),
	} {
		if c != nil {
			return c
		}
	}
	if (in.Recipient.ID == "") == (in.Recipient.Terminal == "") {
		return apperr.Invalid("recipient needs exactly one of id or terminal")
	}
	if in.ParentTaskID != "" && in.ParentTaskID == in.TaskID {
		return apperr.Invalid("parent_task_id cannot equal task_id")
	}
	return nil
}

// 事件类型及其效果。
const (
	effDelivery = iota
	effStatus
	effResult
	effNote
	effOwner
)

var eventKinds = map[string]int{
	"sent": effDelivery, "received": effDelivery, "send_failed": effDelivery, "delivery_unknown": effDelivery,
	"started": effStatus, "blocked": effStatus, "awaiting_user": effStatus,
	"result": effResult,
	"note":   effNote,
	"close":  effOwner, "drop": effOwner, "reopen": effOwner,
}

// Validate 校验 append 输入。
func (in *EventInput) Validate() error {
	if in.Schema != InputSchema {
		return apperr.Invalid("schema must be %d", InputSchema)
	}
	if _, ok := eventKinds[in.Kind]; !ok {
		return apperr.Invalid("kind %q must be one of sent|received|send_failed|delivery_unknown|started|blocked|awaiting_user|result|note|close|drop|reopen", in.Kind)
	}
	if in.ExpectedSequence != nil && *in.ExpectedSequence < 1 {
		return apperr.Invalid("expected_sequence must be >= 1")
	}
	for _, c := range []error{
		checkID("event_id", in.EventID, false),
		checkID("message_id", in.MessageID, false),
		checkID("in_reply_to", in.InReplyTo, false),
		checkText("body", in.Body, maxText, false),
		checkCommon(in.SourceKind, in.SourceRef, in.Evidence, false),
	} {
		if c != nil {
			return c
		}
	}
	return nil
}

// hashOf 对内容做规范化 JSON 摘要，用于幂等比较。
func hashOf(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func newID(prefix string) string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand 失败不可恢复
	}
	return prefix + time.Now().UTC().Format("20060102") + "-" + hex.EncodeToString(b[:])
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
