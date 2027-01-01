package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/ledger"
	"github.com/ljh740/outrider/internal/route"
)

const waitFlags = "project root after max-wait stall once yield ledger-only self core-id"

// 台账以外的结论。
const (
	waitPending         = "pending"      // --once：还没有变化
	waitTimeout         = "timeout"      // 到达 --max-wait，例行返回
	waitInterrupted     = "interrupted"  // 收到消息或终止信号
	waitNoProgress      = "no_progress"  // 台账和终端都长时间没有变化
	waitPeerExited      = "peer_exited"  // 终端或客户端进程已结束或更换
	waitPeerError       = "peer_error"   // 客户端报告出错
	waitPeerBlocked     = "peer_blocked" // 客户端停在确认或提问界面
	waitPeerStopped     = "peer_stopped" // 客户端已停下，但台账没有结果
	waitUnreachable     = "authority_unreachable"
	waitAuthorityChange = "authority_changed"
)

// 退出码按结论固定，可直接用于脚本。1 到 8 保留 handoff 原有含义。
var waitExit = map[string]int{
	ledger.WaitResult: 0, ledger.WaitClosed: 0,
	ledger.WaitBlocked: 10, ledger.WaitAwaitingUser: 11, ledger.WaitDropped: 12,
	ledger.WaitReopened: 13, ledger.WaitRework: 13,
	waitPeerExited: 14, waitPeerError: 14, waitPeerBlocked: 14, waitPeerStopped: 14,
	waitNoProgress: 15, waitInterrupted: 16, waitTimeout: 17, waitPending: 17,
	waitUnreachable: apperr.ExitRemote, waitAuthorityChange: apperr.ExitIdentity,
}

// 只由台账得出的结论。单次读取只会返回这些或 pending。
var ledgerReasons = []string{ledger.WaitResult, ledger.WaitClosed, ledger.WaitBlocked, ledger.WaitAwaitingUser, ledger.WaitDropped,
	ledger.WaitReopened, ledger.WaitRework}

const (
	localPoll   = 2 * time.Second
	remotePoll  = 15 * time.Second
	peerPoll    = 15 * time.Second
	confirmPoll = 5 * time.Second
	settleFor   = 30 * time.Second // 刚投递或刚停下时不判断为停滞
	maxFailures = 3
)

type waitResultRef struct {
	Seq     int64  `json:"seq"`
	EventID string `json:"event_id"`
	Current bool   `json:"current"` // false 表示属于更早的轮次
}

// waitReport 是 wait 的输出。只含标识和状态，正文用 show 查看。
type waitReport struct {
	Schema       int                   `json:"schema"`
	Reason       string                `json:"reason"`
	ProjectID    string                `json:"project_id"`
	TaskID       string                `json:"task_id"`
	Status       string                `json:"status"`
	NeedsReview  bool                  `json:"needs_review"`
	Accepted     bool                  `json:"accepted"` // 只有 owner 关闭后才为 true
	Delivery     string                `json:"delivery"`
	After        int64                 `json:"after"` // 已处理到的序号，续等时传给 --after
	Round        int64                 `json:"round_seq"`
	Event        *ledger.Mark          `json:"event"`
	LatestResult *waitResultRef        `json:"latest_result"`
	EventAge     int64                 `json:"last_event_age_seconds"`
	Peer         *identity.Observation `json:"peer,omitempty"`
	IdleFor      int64                 `json:"idle_seconds,omitempty"` // 台账和终端都没有变化的时长
	Message      bool                  `json:"message_pending,omitempty"`
	Detail       string                `json:"detail,omitempty"`
	Waited       int64                 `json:"waited_seconds"`
	Authority    string                `json:"authority_core_id,omitempty"`
	Resume       []string              `json:"resume"`

	Parties *waitParties `json:"parties,omitempty"` // 仅用于跨机读取
}

type waitParties struct {
	Recipient identity.Actor `json:"recipient"`
}

func reportOf(projectID string, p ledger.Progress, d ledger.Decision) waitReport {
	r := waitReport{Schema: 1, Reason: d.Reason, ProjectID: projectID, TaskID: p.TaskID, Status: p.Status, NeedsReview: p.NeedsReview,
		Accepted: p.Status == "done", Delivery: p.Delivery, After: p.LastSeq, Round: d.Round, Event: d.Event, EventAge: int64(p.LastEventAge / time.Second),
		Parties: &waitParties{p.Recipient}}
	if d.LatestResult != nil {
		r.LatestResult = &waitResultRef{d.LatestResult.Seq, d.LatestResult.EventID, d.ResultIsNew}
	}
	return r
}

type waitOptions struct {
	after   *int64
	maxWait time.Duration
	stall   time.Duration
	once    bool
	yield   bool
	noPeer  bool
}

func (p *parsed) seconds(name string, def, low, high int) (time.Duration, error) {
	n := def
	if v, ok := p.vals[name]; ok {
		var err error
		if n, err = strconv.Atoi(v); err != nil || n < low || n > high {
			return 0, apperr.Usage("--%s must be %d..%d seconds", name, low, high)
		}
	}
	return time.Duration(n) * time.Second, nil
}

func waitArgs(p *parsed) (o waitOptions, err error) {
	if v, ok := p.vals["after"]; ok {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return o, apperr.Usage("--after must be a sequence number returned by this ledger")
		}
		o.after = &n
	}
	if o.maxWait, err = p.seconds("max-wait", 540, 1, 86400); err != nil {
		return o, err
	}
	if o.stall, err = p.seconds("stall", 1800, 0, 604800); err != nil {
		return o, err
	}
	o.once, o.yield, o.noPeer = p.bools["once"], p.bools["yield"], p.bools["ledger-only"]
	if o.once && (o.yield || p.has("max-wait") || p.has("stall")) {
		return o, apperr.Usage("--once only reads the current state and takes no waiting options")
	}
	if p.bools["human"] {
		return o, apperr.Usage("wait always prints JSON")
	}
	return o, nil
}

// read 读取一次进度并作出判断。
type waitSource func(ctx context.Context, after *int64) (waitReport, error)

func (x *ctx) waitSource(viewer string) (waitSource, error) {
	pr, err := x.resolveProject(false)
	if err != nil {
		return nil, err
	}
	return func(c context.Context, after *int64) (waitReport, error) {
		// 每次读取都重新打开，不在两次之间占用连接或事务。
		l, err := x.store.OpenLedger(c, pr.ID, true)
		if errors.Is(err, ledger.ErrNoLedger) {
			return waitReport{}, apperr.NotFound("task %s not found (project ledger is empty)", x.args[0])
		}
		if err != nil {
			return waitReport{}, err
		}
		defer l.Close()
		p, err := l.Progress(c, x.args[0])
		if err != nil {
			return waitReport{}, err
		}
		d, err := p.Decide(after, viewer)
		if err != nil {
			return waitReport{}, err
		}
		return reportOf(pr.ID, p, d), nil
	}, nil
}

func cmdWait(x *ctx) (any, error) {
	o, err := waitArgs(x.p)
	if err != nil {
		return nil, err
	}
	if x.forwarded != nil {
		// 跨机时由发起机负责等待，这里只读一次。
		if !o.once {
			return nil, apperr.Usage("a forwarded wait only reads once")
		}
		// 由实际读取台账的一方核对自身，路由在途中改指也不会读到别处的副本。
		if x.p.vals["core-id"] == "" {
			return nil, apperr.Usage("a forwarded wait needs --core-id")
		}
		core, err := identity.CoreID(x, x.env.Runner)
		if err != nil {
			return nil, err
		}
		if core != x.p.vals["core-id"] {
			return nil, apperr.New(apperr.ExitIdentity, waitAuthorityChange, "this machine is not the requested authority core")
		}
		viewer := ""
		if x.forwarded.Actor != nil {
			viewer = x.forwarded.Actor.ID
		}
		read, err := x.waitSource(viewer)
		if err != nil {
			return nil, err
		}
		r, err := read(x, o.after)
		if err != nil {
			return nil, err
		}
		if r.Reason == "" {
			r.Reason = waitPending
		}
		r.Authority = core
		return waitOutput(r)
	}
	viewer, err := x.viewer(o)
	if err != nil {
		return nil, err
	}
	read, err := x.waitSource(viewer.ID)
	if err != nil {
		return nil, err
	}
	w := &waiter{x: x, o: o, viewer: viewer, read: read, poll: localPoll, authority: viewer.MachineID}
	if want := x.p.vals["core-id"]; want != "" {
		core, err := identity.CoreID(x, x.env.Runner)
		if err != nil {
			return nil, err
		}
		if core != want {
			return nil, apperr.Permission("this machine is not the requested authority core")
		}
		w.authority = core
	}
	return w.run()
}

// viewer 是等待者。没有终端身份时仍可等待，但不能感知消息，也不能忽略自己写下的事件。
func (x *ctx) viewer(o waitOptions) (identity.Actor, error) {
	optional := !x.p.bools["self"] && !o.yield
	if x.env.Getenv("HC_TERMINAL_ID") == "" && optional {
		return identity.Actor{}, nil
	}
	a, err := x.selfActor(false)
	if err != nil && optional {
		return identity.Actor{}, nil
	}
	return a, err
}

// waitRemote 在本机等待权威机上的任务。每次经现有路由只读一次，不建本机副本，不重发任何内容。
func waitRemote(c context.Context, env *Env, p *parsed, task string) (any, error) {
	x := &ctx{Context: c, env: env, p: p, args: []string{task}}
	o, err := waitArgs(p)
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"root", "state-dir"} {
		if p.has(k) {
			return nil, apperr.Usage("--%s is a local path and cannot be used with --on", k)
		}
	}
	name := p.vals["on"]
	if !machineRe.MatchString(name) || p.vals["project"] == "" {
		return nil, apperr.Usage("a remote wait needs --on <machine> and --project <id>")
	}
	viewer, err := x.viewer(o)
	if err != nil {
		return nil, err
	}
	peer, err := route.Connected(c, env.Runner, name)
	if err != nil {
		return nil, err
	}
	if want := p.vals["core-id"]; want != "" && peer.ID != want {
		return nil, apperr.Permission("machine %s is not the requested authority core", name)
	}
	v, err := probeVersion(x)
	if err != nil {
		return nil, quietRemote(err, name)
	}
	if v.state() != "known" || !slices.Contains(v.Capabilities, "task.wait") {
		return nil, remoteErr("unsupported_peer", "remote wait capability unconfirmed; update handoff on %s or wait on that machine", name)
	}
	cmd, _, err := findCommand([]string{"wait", task})
	if err != nil {
		return nil, err
	}
	seen := int64(1) // 最近一次成功读取的序号，之后不能倒退
	read := func(c context.Context, after *int64) (waitReport, error) {
		var r waitReport
		// 路由名可能被改指到另一台机器，每次读取前都核对稳定身份。
		now, err := route.Connected(c, env.Runner, name)
		if err != nil {
			return r, err
		}
		if now.ID != peer.ID {
			return r, apperr.New(apperr.ExitIdentity, waitAuthorityChange, "machine %s now points to a different core", name)
		}
		q := &parsed{pos: []string{"wait", task}, vals: map[string]string{"on": name, "project": p.vals["project"], "timeout": "30", "core-id": peer.ID},
			bools: map[string]bool{"once": true}, order: []string{"on", "project", "timeout", "core-id", "once"}}
		for _, k := range []string{"timeout", "remote-bin"} {
			if p.has(k) {
				q.vals[k] = p.vals[k]
			}
		}
		if p.has("remote-bin") {
			q.order = append(q.order, "remote-bin")
		}
		if after != nil {
			q.vals["after"], q.order = strconv.FormatInt(*after, 10), append(q.order, "after")
		}
		if viewer.ID != "" {
			q.bools["self"], q.order = true, append(q.order, "self")
		}
		out, err := forward(c, env, q, cmd)
		if err != nil {
			return r, quietRemote(err, name)
		}
		raw, ok := out.(rawOutput)
		var failed struct {
			Error *apperr.Error `json:"error"`
		}
		if !ok || json.Unmarshal(raw.data, &failed) != nil {
			return r, remoteErr("remote_failed", "unrecognized wait reply")
		}
		if failed.Error != nil {
			if raw.code < apperr.ExitInternal || raw.code > apperr.ExitRemote { // 报错却给出成功或结论的退出码
				return r, remoteErr("remote_failed", "unrecognized wait reply")
			}
			failed.Error.Exit = raw.code
			return r, quietRemote(failed.Error, name)
		}
		if json.Unmarshal(raw.data, &r) != nil || r.Schema != 1 || r.TaskID != task || r.ProjectID != p.vals["project"] || r.Parties == nil || r.Parties.Recipient.Validate() != nil {
			return r, remoteErr("remote_failed", "unrecognized wait reply")
		}
		if r.Authority != peer.ID {
			return r, apperr.New(apperr.ExitIdentity, waitAuthorityChange, "the reply did not come from the requested authority core")
		}
		if after != nil {
			seen = max(seen, *after)
		}
		if (r.Reason != waitPending && !slices.Contains(ledgerReasons, r.Reason)) || raw.code != waitExit[r.Reason] || r.After < seen {
			return r, remoteErr("remote_failed", "unrecognized wait reply")
		}
		seen = r.After
		r.Detail, r.Message, r.Resume, r.Peer = "", false, nil, nil // 这些只由本机填写
		if r.Reason == waitPending {
			r.Reason = ""
		}
		return r, nil
	}
	return (&waiter{x: x, o: o, viewer: viewer, read: read, poll: remotePoll, authority: peer.ID}).run()
}

// quietRemote 只保留远端错误的代码和退出码。原文可能含有对方机器的路径或日志，不带回本机。
func quietRemote(err error, machine string) error {
	e := apperr.From(err)
	code := e.Code
	if !remoteCodeRe.MatchString(code) {
		code = "remote_failed"
	}
	why, ok := map[string]string{
		"project_not_found":    "the project is not registered there",
		"not_found":            "the task does not exist there",
		"invalid_cursor":       "--after is beyond the latest sequence of this task",
		waitAuthorityChange:    "that machine is not the requested authority core",
		"remote_not_installed": "handoff cannot be started there; install it or pass --remote-bin <absolute path>",
		"remote_timeout":       "the read timed out",
		"remote_unavailable":   "the machine cannot be reached",
	}[code]
	if !ok {
		why = "the read failed; run handoff on that machine for details"
	}
	quiet := apperr.New(e.Exit, code, "waiting on %s: %s", machine, why)
	quiet.Retryable = e.Retryable
	return quiet
}

var remoteCodeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

type waiter struct {
	x         *ctx
	o         waitOptions
	viewer    identity.Actor
	read      waitSource
	poll      time.Duration
	authority string

	started  time.Time
	last     waitReport
	lastRead time.Time
	peer     *identity.Observation
	suspect  string // 等待再次确认的终端异常
}

func (w *waiter) now() time.Time {
	if w.x.env.Now != nil {
		return w.x.env.Now()
	}
	return time.Now()
}

func (w *waiter) after(d time.Duration) <-chan time.Time {
	if w.x.env.After != nil {
		return w.x.env.After(d)
	}
	return time.After(d)
}

func (w *waiter) run() (any, error) {
	w.started = w.now()
	first, err := w.read(w.x, w.o.after)
	if err != nil {
		return nil, err
	}
	w.last, w.lastRead = first, w.now()
	if w.o.once {
		if first.Reason == "" {
			first.Reason = waitPending
		}
		return w.finish(first.Reason, "")
	}
	if first.Reason != "" {
		return w.finish(first.Reason, "")
	}
	// 之后只看新的事件。默认起点已经看过，换成明确的序号，重开和返修才不会漏掉。
	w.o.after = &first.After

	c, stop := signal.NotifyContext(w.x, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	c, cancel := context.WithCancel(c)
	defer cancel()
	message := make(chan struct{}, 1)
	if w.o.yield {
		go w.listen(c, message)
	}

	failures := 0
	nextLedger, nextPeer := w.now().Add(w.poll), w.now()
	for {
		now := w.now()
		if !now.Before(nextLedger) {
			reason, err := w.refresh(c)
			switch {
			case err == nil:
				failures = 0
				nextLedger = now.Add(w.poll)
				if reason != "" {
					return w.finish(reason, "")
				}
			case c.Err() != nil:
			case permanent(err):
				e := apperr.From(err)
				if e.Code == waitAuthorityChange {
					return w.finish(waitAuthorityChange, e.Message)
				}
				return nil, err
			default:
				if failures++; failures >= maxFailures {
					return w.finish(waitUnreachable, apperr.From(err).Message)
				}
				nextLedger = now.Add(confirmPoll << failures)
			}
		}
		if w.watchesPeer() && !now.Before(nextPeer) && c.Err() == nil {
			again, reason := w.checkPeer(c)
			if reason != "" {
				// 对方可能在停下前刚写入结果，先以台账为准。
				if ledgerReason, err := w.refresh(c); err == nil && ledgerReason != "" {
					reason = ledgerReason
				}
				return w.finish(reason, "")
			}
			nextPeer = now.Add(peerPoll)
			if again {
				nextPeer = now.Add(confirmPoll)
			}
		}
		if idle := w.idle(now); w.o.stall > 0 && idle >= w.o.stall {
			return w.finish(waitNoProgress, "")
		}
		deadline := w.started.Add(w.o.maxWait)
		if !now.Before(deadline) {
			return w.finish(waitTimeout, "")
		}
		wake := nextLedger
		if w.watchesPeer() && nextPeer.Before(wake) {
			wake = nextPeer
		}
		if deadline.Before(wake) {
			wake = deadline
		}
		select {
		case <-c.Done():
			return w.interrupted(false)
		case <-message:
			return w.interrupted(true)
		case <-w.after(max(0, wake.Sub(w.now()))):
		}
	}
}

// permanent 区分业务错误和可重试的读取失败。
func permanent(err error) bool {
	switch apperr.From(err).Exit {
	case apperr.ExitInternal, apperr.ExitRemote:
		return false
	}
	return true
}

func (w *waiter) refresh(c context.Context) (string, error) {
	r, err := w.read(c, w.o.after)
	if err != nil {
		return "", err
	}
	w.last, w.lastRead = r, w.now()
	return r.Reason, nil
}

func (w *waiter) interrupted(message bool) (any, error) {
	// 最后再读一次。结果已经到达时优先返回结果，同时说明有消息待处理。
	c, cancel := context.WithTimeout(context.WithoutCancel(w.x.Context), 10*time.Second)
	defer cancel()
	reason := waitInterrupted
	if r, err := w.refresh(c); err == nil && r != "" {
		reason = r
	}
	w.last.Message = message
	return w.finish(reason, map[bool]string{true: "a message arrived for this terminal", false: "stopped by signal"}[message])
}

// watchesPeer：等待者自己就是执行方时，没有对方终端可看。
func (w *waiter) watchesPeer() bool {
	return !w.o.noPeer && w.last.Parties.Recipient.ID != w.viewer.ID && w.last.Parties.Recipient.Kind == identity.KindTerminal
}

// checkPeer 观察执行方的终端。异常须连续两次一致才返回，第一次只要求尽快复查。
func (w *waiter) checkPeer(c context.Context) (again bool, reason string) {
	o := identity.Observe(c, w.x.env.Runner, w.last.Parties.Recipient)
	if c.Err() != nil {
		return false, ""
	}
	w.peer = &o
	settled := func() bool {
		quiet := w.now().Sub(time.UnixMilli(o.StatusMS))
		return quiet >= settleFor && w.eventAge(w.now()) >= settleFor
	}
	found := ""
	switch {
	case !o.Known:
	case o.Ended || o.Replaced:
		found = waitPeerExited
	case o.State == "error":
		found = waitPeerError
	case o.State == "blocked":
		found = waitPeerBlocked
	case (o.State == "idle" || o.State == "done") && settled():
		found = waitPeerStopped
	}
	if found == "" || found != w.suspect {
		w.suspect = found
		return found != "", ""
	}
	return false, found
}

func (w *waiter) eventAge(now time.Time) time.Duration {
	return time.Duration(w.last.EventAge)*time.Second + now.Sub(w.lastRead)
}

// idle 是台账和终端都没有变化的时长。看不到终端时只按台账计算。
func (w *waiter) idle(now time.Time) time.Duration {
	age := w.eventAge(now)
	if w.peer != nil && w.peer.Known && w.peer.StatusMS > 0 {
		age = min(age, max(0, now.Sub(time.UnixMilli(w.peer.StatusMS))))
	}
	return age
}

// listen 等待发给本终端的消息。hc wait 会在有消息时返回，不读取消息内容。
func (w *waiter) listen(c context.Context, message chan<- struct{}) {
	limit := strconv.Itoa(min(600, int(w.o.maxWait/time.Second)+5))
	for c.Err() == nil {
		res, err := w.x.env.Runner.Run(c, "hc", []string{"wait", w.viewer.Terminal, "--timeout", limit, "--json"}, nil)
		var r struct {
			Reason string `json:"reason"`
		}
		if err != nil || res.Code != 0 || json.Unmarshal(res.Stdout, &r) != nil {
			r.Reason = "failed"
		}
		switch r.Reason {
		case "message":
			message <- struct{}{}
			return
		case "timeout":
		default: // 本终端没有处于工作状态，或命令不可用，稍后再试
			select {
			case <-w.after(confirmPoll):
			case <-c.Done():
			}
		}
	}
}

func (w *waiter) finish(reason, detail string) (any, error) {
	now, r := w.now(), w.last
	r.EventAge = int64(w.eventAge(now) / time.Second)
	r.Reason, r.Detail, r.Peer, r.Authority = reason, detail, w.peer, w.authority
	r.Waited = int64(now.Sub(w.started) / time.Second)
	if !slices.Contains(ledgerReasons, reason) {
		r.Event = nil
		r.IdleFor = int64(w.idle(now) / time.Second)
	}
	r.Parties = nil
	r.Resume = w.resume(reason, r)
	return waitOutput(r)
}

// resume 给出从当前进度继续等待的完整命令。
func (w *waiter) resume(reason string, r waitReport) []string {
	p := w.x.p
	argv := []string{"handoff", "wait", r.TaskID, "--project", r.ProjectID, "--after", strconv.FormatInt(r.After, 10)}
	if p.alias != "" {
		argv = append(argv, "--via", p.alias, "--core-id", w.authority)
	} else if p.has("on") {
		argv = append(argv, "--on", p.vals["on"], "--core-id", w.authority)
	}
	for _, k := range []string{"state-dir", "max-wait", "remote-bin", "timeout"} {
		if p.has(k) {
			argv = append(argv, "--"+k, p.vals[k])
		}
	}
	for _, k := range []string{"yield", "ledger-only", "self"} {
		if p.bools[k] {
			argv = append(argv, "--"+k)
		}
	}
	stall := int64(w.o.stall / time.Second)
	if reason == waitNoProgress { // 避免一续等就因同一段停顿再次返回
		stall = min(604800, max(stall, r.IdleFor)*2)
	}
	if p.has("stall") || reason == waitNoProgress {
		argv = append(argv, "--stall", strconv.FormatInt(stall, 10))
	}
	return argv
}

func waitOutput(r waitReport) (any, error) {
	code, ok := waitExit[r.Reason]
	if !ok {
		return nil, fmt.Errorf("unknown wait reason %q", r.Reason)
	}
	if r.Resume == nil {
		r.Resume = []string{}
	}
	var b strings.Builder
	writeJSON(&b, r)
	return rawOutput{data: []byte(b.String()), code: code}, nil
}
