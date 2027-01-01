// Package bridgeledger 把消息生命周期投影为业务台账；从不发送消息或授予审批。
package bridgeledger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/ledger"
	"github.com/ljh740/outrider/internal/project"
)

type Agent struct{ ID, Host, Server, Session, Kind, Cwd, Terminal, Name string }
type Message struct{ ID, Source, Mode, Text, Reply, Status string }
type Recorder struct {
	StateDir string
	Runner   hcrun.Runner
}

func key(parts ...string) string {
	b, _ := json.Marshal(parts)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])[:32]
}
func TaskID(a Agent, m Message) string { return "msg-" + key(a.Host, a.Server, a.Session, m.ID) }

func StateRoot() (string, error) {
	if s := os.Getenv("HANDOFF_STATE_DIR"); s != "" {
		return filepath.Abs(s)
	}
	if s := os.Getenv("XDG_STATE_HOME"); s != "" && filepath.IsAbs(s) {
		return filepath.Join(s, "herdr-handoff"), nil
	}
	h, e := os.UserHomeDir()
	if e != nil {
		return "", e
	}
	return filepath.Join(h, ".local", "state", "herdr-handoff"), nil
}

// Record 必须由已经验证消息绑定的 MCP bridge 调用。每个消息创建一项业务任务；
// bridge 是明确的服务发起者，不能假称人类直接授权。操作员可在核对后用
// handoff --actor ask-human close 对应的 append 操作验收，不自动把 completed 当 done。
func (r Recorder) Record(ctx context.Context, a Agent, m Message, phase string) error {
	if a.Session == "" || a.Server == "" || a.Host == "" || a.Cwd == "" || m.ID == "" {
		return fmt.Errorf("ledger requires verified session/server/host/cwd and message id")
	}
	kinds := map[string]string{"queued": "", "sent": "sent", "received": "received", "result": "result", "uncertain": "delivery_unknown"}
	kind, ok := kinds[phase]
	if !ok {
		return fmt.Errorf("unsupported ledger phase %q", phase)
	}
	run := r.Runner
	if run == nil {
		run = hcrun.Exec{Timeout: 5 * time.Second}
	}
	var err error
	state := r.StateDir
	if state == "" {
		state, err = StateRoot()
		if err != nil {
			return err
		}
	}
	store := ledger.Store{Root: state, Hostname: a.Host}
	taskID := TaskID(a, m)
	pr, title, err := store.BindBridgeTask(ctx, taskID, func() (project.Project, string, error) {
		if phase != "queued" {
			return project.Project{}, "", fmt.Errorf("ledger task %s has no queued binding", taskID)
		}
		p, e := project.Resolve(ctx, run, a.Cwd)
		return p, "消息交接：" + a.Name, e
	})
	if err != nil {
		return err
	}
	if _, err = store.Register(ctx, pr); err != nil {
		return err
	}
	l, err := store.OpenLedger(ctx, pr.ID, false)
	if err != nil {
		return err
	}
	defer l.Close()
	owner, _ := identity.Manual("ask-human")
	// 服务会话绑定使用独立的稳定 actor，不借用实际用户或其他 agent 的权限。
	// terminal 信息仅作展示；底层 MCP 仍按完整 session/server/kind 验证投递。
	recipient, _ := identity.Manual("session-" + key(a.Host, a.Server, a.Session, a.Kind))
	recipient.Machine = a.Host
	evidence := []string{"ask-human:message:" + m.ID, "ask-human:session:" + a.Session}
	request, err := json.Marshal(struct{ Source, Mode, Text, Session, Server, Kind string }{m.Source, m.Mode, m.Text, a.Session, a.Server, a.Kind})
	if err != nil {
		return err
	}
	in := ledger.CreateInput{Schema: 1, TaskID: taskID, EventID: taskID + "-created", Kind: "handoff", Title: title, Request: string(request), Recipient: ledger.RecipientInput{ID: recipient.ID}, SourceKind: "agent_relay", SourceRef: "ask-human:message:" + m.ID, MessageID: m.ID, Evidence: evidence}
	receipt, err := l.Create(ctx, owner, recipient, in)
	if err != nil {
		return err
	}
	if kind == "" {
		if receipt.Status == "done" || receipt.Status == "dropped" {
			return fmt.Errorf("ledger task %s already closed; will not redispatch", taskID)
		}
		return nil
	}
	body := map[string]string{"sent": "Herdr 已接受提交；不代表 agent 已接收或完成", "received": "目标会话已确认收到", "uncertain": "提交结果未知，不自动重发"}[phase]
	suffix := phase
	if phase == "result" {
		body = m.Reply
		suffix += "-" + key(m.Reply, m.Status)
	}
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("empty result cannot be recorded")
	}
	_, err = l.Append(ctx, taskID, recipient, ledger.EventInput{Schema: 1, EventID: taskID + "-" + suffix, Kind: kind, Body: body, SourceKind: "agent_relay", SourceRef: "ask-human:message:" + m.ID, MessageID: m.ID, Evidence: evidence})
	return err
}
