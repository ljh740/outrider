package cli

import (
	"encoding/json"
	"slices"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/ledger"
)

func cmdRecover(x *ctx) (any, error) {
	if x.forwarded != nil {
		return nil, apperr.Permission("recovery must run interactively on the authority machine")
	}
	var in ledger.RecoverInput
	if err := x.readInput(&in); err != nil {
		return nil, err
	}
	if err := in.Validate(); err != nil {
		return nil, err
	}
	actor, err := identity.Self(x, x.env.Runner, x.env.Getenv, x.env.Hostname)
	if err != nil {
		return nil, err
	}
	l, err := x.writer()
	if err != nil {
		return nil, err
	}
	defer l.Close()
	r, err := l.RecoverOwner(x, x.args[0], actor, in, func(old identity.Actor) (string, error) { return identity.VerifyGone(x, x.env.Runner, old, actor) })
	if err != nil {
		return nil, err
	}
	return map[string]any{"receipt": r}, nil
}

// otherProcessNote 在未结任务属于本终端中的其他进程时，说明下一步该做什么。通常是 agent 重启过，但这里没有核实。
func (x *ctx) otherProcessNote(role, task string) string {
	who := "The " + role + " of " + task + " is another process of this terminal, most likely this agent before it was restarted. "
	if role == "recipient" {
		return who + "This session cannot update the task, and recipients cannot be changed. " +
			"Tell the owner what was done and ask them to record it, or to create a new handoff for this terminal."
	}
	if x.forwarded != nil {
		return who + "Recovery is only available in a terminal on the machine that holds the ledger, so it cannot be taken over from here. Ask the user how to proceed."
	}
	return who + "After the user directly confirms the takeover, run in this session: " +
		"handoff recover <task-id> --project <project-id> --input-file -, with expected_owner and expected_sequence from handoff show (input format: handoff --help). Close the task separately afterwards."
}

// explainDenied 在写入被拒绝、而未结任务属于本终端中的其他进程时，补充下一步。
func (x *ctx) explainDenied(l *ledger.Ledger, task string, actor identity.Actor, err error) error {
	e := apperr.From(err)
	if e.Exit != apperr.ExitPermission {
		return err
	}
	t, showErr := l.Show(x, task)
	if showErr != nil || !t.Open {
		return err
	}
	for _, p := range []struct {
		role string
		raw  json.RawMessage
	}{{"owner", t.Owner}, {"recipient", t.Recipient}} {
		var a identity.Actor
		if json.Unmarshal(p.raw, &a) == nil && a.ID != actor.ID && a.ProcessID > 0 && identity.SameSession(a, actor) {
			explained := *e
			explained.Message += ". " + x.otherProcessNote(p.role, task)
			return &explained
		}
	}
	return err
}

// addOtherProcesses 在 --self 查询中补上属于本终端其他进程的任务。它们单独列出，不算作当前会话的任务。
// 已经结束的只展示，不给操作建议。
func (x *ctx) addOtherProcesses(l *ledger.Ledger, f ledger.Filter, role string, out map[string]any) error {
	f.OtherProcesses = true
	tasks, err := l.List(x, f)
	if err != nil || len(tasks) == 0 {
		return err
	}
	found := map[string]any{"tasks": tasks}
	if slices.ContainsFunc(tasks, func(t ledger.Task) bool { return t.Open }) {
		found["note"] = x.otherProcessNote(role, "the open tasks below")
	}
	out["other_processes"] = found
	return nil
}
