package hr

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// hookPayload 是客户端传给 SessionStart hook 的内容。各客户端的会话编号字段不同。
type hookPayload struct {
	Event     string `json:"hook_event_name"`
	AgentID   any    `json:"agent_id"`
	AgentType string `json:"agent_type"`
	Source    string `json:"source"`
	Cwd       string `json:"cwd"`
	SessionID string `json:"session_id"`
	Session2  string `json:"sessionId"`
	ThreadID  string `json:"thread_id"`
}

func (p hookPayload) session() string {
	for _, id := range []string{p.SessionID, p.Session2, p.ThreadID} {
		if id != "" {
			return id
		}
	}
	return ""
}

// emit 输出给客户端的提示。
func emit(format string, args ...any) {
	printJSON(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "SessionStart", "additionalContext": sprintf(format, args...)}})
}

func note(format string, args ...any) { fmt.Fprintln(os.Stderr, sprintf(format, args...)) }

// hookCommand 在会话启动或恢复时核验角色，并登记会话供以后恢复。结果都写进提示，不让客户端启动失败。
func hookCommand(args []string) int {
	if len(args) != 1 || !slices.Contains(resumable, args[0]) {
		return fail(problem(textHookUsage))
	}
	if os.Getenv("HC_TERMINAL_ID") == "" {
		return 0
	}
	var p hookPayload
	var in json.RawMessage
	if json.NewDecoder(os.Stdin).Decode(&in) != nil || exact(in, &p) != nil {
		p = hookPayload{}
	}
	if !empty(p.AgentID) || p.AgentType == "subagent" {
		return 0 // 子 agent 不担任主会话的角色
	}
	unusable := ""
	// 对话更换后必须让旧任命失效，与它无关的位置不可用时也要做。
	err := checkPaths(claimPaths)
	if err == nil {
		var release func()
		if release, err = terminalLock(true); err == nil { // 持有到说明输出之后，期间任命不会改变
			defer release()
			unusable, err = claimInHook(p)
		}
	}
	if err != nil {
		unusable = textHookUnsure
		note(textHookClaim, err)
	}
	// 未命名 Tab 和未注册项目也应能恢复，登记与角色认领分开。它只使用 HOME 中的文件。
	if err = checkPaths([]string{"HOME"}); err == nil {
		err = registerSession(args[0], p)
	}
	if err != nil {
		note(textHookSession, err)
	}
	if err := checkPaths(allPaths); err != nil {
		emit(textHookLost, err)
		return 0
	}
	announce(args[0], p, unusable)
	return 0
}

func announce(kind string, p hookPayload, unusable string) {
	if !isFile(registryPath()) {
		return
	}
	reg, err := loadRegistry()
	var here place
	if err == nil {
		here, err = locate("")
	}
	if err != nil {
		emit(textHookLost, err)
		return
	}
	cwd := here.actor.cwd()
	if cwd == "" {
		cwd = p.Cwd
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	owner := reg.byRoot(mainRepo(cwd))
	title := here.tab.name()
	name, instance, _ := strings.Cut(title, "#")
	defined := reg.roles(owner)
	if !defined.has(name) {
		return
	}
	if here.space.remote() || !owner.in(here.space.Name) {
		emit(textHookSpace)
		return
	}
	held, err := check(here.space, here.tab, here.actor)
	if err == nil && held != nil && unusable != "" {
		err = problem(unusable)
	}
	if err != nil {
		emit(textHookInvalid, err)
		return
	}
	expected := defined.by[name].Kind
	if held != nil {
		expected = held.Kind // 用户任命的会话可以与启动模板不同
	}
	where := sprintf(textHookWhere, here.space.Name, title, here.actor.Address)
	app, program := here.actor.app(), ""
	if argv := here.actor.Foreground.Argv; len(argv) > 0 {
		program = filepath.Base(argv[0])
	}
	byApp, byProgram := kindOfApp(app), kindOfProgram(strings.TrimSuffix(program, ".exe"))
	if kind != expected || byApp != "" && byApp != expected || byProgram != "" && byProgram != expected {
		emit(textHookConflict, where, name, expected, kind, app, program)
		return
	}

	about := ""
	if instance != "" {
		about = sprintf(textHookInstance, instance)
	}
	if byApp == "" && byProgram == "" {
		about += textHookVague
	}
	if byApp == "" || byProgram == "" {
		about += textHookPartial
	} else {
		want, err := reg.spec(owner, title)
		if err == nil {
			var out *outcome
			if out, err = inspect(here.space, title, want, worktree(cwd)); err == nil &&
				(out == nil || out.Terminal != here.actor.Address || out.CreatedMS != here.actor.CreatedMS) {
				err = problem(textHookMoved)
			}
		}
		if err != nil {
			emit(textHookRefused, err)
			return
		}
		if want.Duty != "" {
			about += sprintf(textHookDuty, want.Duty)
		}
		if i := slices.Index(want.Argv, "--model"); held == nil && i >= 0 && i+1 < len(want.Argv) {
			about += sprintf(textHookModel, want.Argv[i+1])
		}
	}
	if held != nil {
		about += textHookClaimed
	}
	found, err := cardsFor(name, worktree(cwd))
	if err != nil {
		note("[Herdr] %v", err)
	}
	docs, tail := found.paths, ""
	if len(docs) > 0 {
		tail = textHookOrder
	}
	rules := localRules()
	if rules != "" {
		docs = append(docs, rules)
	} else if len(docs) == 0 {
		if _, err := writeGuides(); err != nil {
			note("[Herdr] %v", err)
		}
		docs = append(docs, builtinRules())
	} else {
		tail += sprintf(textHookLater, builtinRules())
	}
	if owner != nil && owner.Doc != "" {
		docs = append(docs, owner.doc())
	}
	for _, text := range found.ignored {
		tail += text + "。"
	}
	emit(textHookRole, name, where, about, strings.Join(slices.Compact(docs), "、"), tail)
}
