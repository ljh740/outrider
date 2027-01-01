package identity

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/hcrun"
)

// VerifyGone 返回原 owner 已经结束的依据，不能确认时返回错误。requester 是刚由 Self 核验的申请者。
// 申请者与原 owner 在同一个终端会话中时比较进程，其他终端申请时原终端必须已经结束。
func VerifyGone(ctx context.Context, runner hcrun.Runner, owner, requester Actor) (string, error) {
	if SameSession(owner, requester) {
		return verifyRestarted(ctx, runner, owner, requester, os.Getpid(), readProcess, processGone)
	}
	return VerifyEnded(ctx, runner, owner)
}

// SameSession 报告两个身份是否属于同一 core 上的同一个终端会话，不比较进程。
func SameSession(a, b Actor) bool {
	return a.Kind == KindTerminal && b.Kind == KindTerminal && a.MachineID == b.MachineID && a.Terminal == b.Terminal && a.HostSession == b.HostSession
}

// SessionPrefix 返回同一终端会话中各进程的身份共有的前缀。身份中没有进程号时为空。
func SessionPrefix(id string) string { return id[:strings.LastIndexByte(id, '~')+1] }

// verifyRestarted 核验终端中的 agent 已经重启：原进程已不存在，本命令由终端当前的前台进程启动。
// 申请者放在最后核对，此后立即写入。
func verifyRestarted(ctx context.Context, runner hcrun.Runner, owner, requester Actor, self int, read processReader, gone func(int) (bool, error)) (string, error) {
	for _, a := range []Actor{owner, requester} {
		if err := a.Validate(); err != nil {
			return "", err
		}
		if !a.Verified {
			return "", apperr.Permission("%s is not verified", a.ID)
		}
	}
	if owner.ProcessID <= 0 || owner.ProcessID > math.MaxInt32 {
		return "", apperr.Permission("the owner record has no usable process id, so a restart of terminal %s cannot be confirmed", owner.Terminal)
	}
	if requester.ProcessID <= 1 || requester.ProcessID == owner.ProcessID {
		return "", apperr.Permission("the current foreground process of terminal %s cannot be told apart from the owner (pid %d)", owner.Terminal, owner.ProcessID)
	}
	core, _, err := localCore(ctx, runner)
	if err != nil {
		return "", err
	}
	if owner.MachineID != core {
		return "", apperr.Permission("owner is not a verified terminal on this authority")
	}
	if ended, err := gone(int(owner.ProcessID)); err != nil {
		return "", apperr.Permission("cannot check whether the owner process %d has ended: %v", owner.ProcessID, err)
	} else if !ended {
		return "", apperr.Permission("process %d still exists. It may be the original owner, or another program reusing the number, so the restart cannot be confirmed. Do not end that process. Stop here and ask the user to check the original session; retry only after the process has exited by itself and the user confirms the takeover again", owner.ProcessID)
	}
	// 原 agent 留下的后台命令也继承同一终端身份，因此必须能从本命令向上找到当前的前台进程。
	for pid, n := self, 0; int64(pid) != requester.ProcessID; n++ {
		parent, _, ok := read(pid)
		if !ok || parent <= 1 || n == 64 {
			return "", apperr.Permission("cannot confirm that this command was started by the foreground process %d of terminal %s; run it directly in the restarted session, outside any sandbox that hides processes", requester.ProcessID, owner.Terminal)
		}
		pid = parent
	}
	t, err := hcGet(ctx, runner, owner.Terminal)
	if err != nil {
		return "", err
	}
	if t.Address != requester.Terminal || TerminalID(core, t.Address, t.CreatedMS, t.Foreground.PID) != requester.ID {
		return "", apperr.Permission("terminal %s changed while checking; nothing was written, retry", owner.Terminal)
	}
	return fmt.Sprintf("hc get: %s created_ms=%d state=live on core %s; owner process %d no longer exists; this command was started by the current foreground process %d", t.Address, t.CreatedMS, core, owner.ProcessID, t.Foreground.PID), nil
}

// VerifyEnded 仅核验本机权威状态。只有成功读取完整终端列表后才接受会话不存在，
// 不把传输失败或不完整列表当作原 owner 已结束。
func VerifyEnded(ctx context.Context, runner hcrun.Runner, owner Actor) (string, error) {
	if err := owner.Validate(); err != nil {
		return "", err
	}
	core, _, err := localCore(ctx, runner)
	if err != nil {
		return "", err
	}
	if owner.Kind != KindTerminal || !owner.Verified || owner.MachineID != core {
		return "", apperr.Permission("owner is not a verified terminal on this authority")
	}
	var list struct {
		Terminals *[]struct {
			Address string `json:"address"`
		} `json:"terminals"`
		HiddenFinished *int            `json:"hidden_finished"`
		Errors         json.RawMessage `json:"errors"`
	}
	if err := hcJSON(ctx, runner, []string{"ls", "--all", "--json"}, &list); err != nil {
		return "", err
	}
	if list.Terminals == nil || list.HiddenFinished == nil || *list.HiddenFinished != 0 || (len(list.Errors) > 0 && string(list.Errors) != "null" && string(list.Errors) != "[]") {
		return "", apperr.Permission("core listing is incomplete")
	}
	found := false
	for _, t := range *list.Terminals {
		if t.Address == owner.Terminal {
			found = true
			break
		}
	}
	if !found {
		return fmt.Sprintf("hc ls --all: %s absent on core %s", owner.Terminal, core), nil
	}
	var t hcTerminal
	if err := hcJSON(ctx, runner, []string{"get", owner.Terminal, "--json"}, &t); err != nil {
		return "", err
	}
	if t.Address != owner.Terminal || t.CreatedMS <= 0 {
		return "", apperr.Permission("owner terminal response is inconsistent")
	}
	if t.CreatedMS > parseInt(owner.HostSession) {
		return fmt.Sprintf("terminal address reused: old created_ms=%s, current=%d", owner.HostSession, t.CreatedMS), nil
	}
	if t.CreatedMS != parseInt(owner.HostSession) || t.State != "finished" {
		return "", apperr.Permission("owner terminal is live or termination cannot be verified; if the agent in terminal %s was restarted, run recover from that terminal", owner.Terminal)
	}
	return fmt.Sprintf("hc get: %s created_ms=%d state=finished on core %s", t.Address, t.CreatedMS, core), nil
}
