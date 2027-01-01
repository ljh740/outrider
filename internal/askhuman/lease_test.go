package askhuman

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/bridgewire"
)

func TestBridgeLosesAndReacquiresOriginalBinding(t *testing.T) {
	te := hcEnv(t, "codex", 4242)
	h := newMockHub(t, te)
	b := NewBridge(te.Env)
	defer b.Close()
	if err := b.step(); err != nil {
		t.Fatal(err)
	}
	initial := b.lease.Load()
	h.mu.Lock()
	h.failNext["/v1/bridge/tick"] = true
	h.mu.Unlock()
	if err := b.step(); err == nil || initial.lost.Load() {
		t.Fatal("临时故障不应丢弃租约")
	}
	if err := b.step(); err != nil || h.seen("/v1/bridge/register") != 1 {
		t.Fatal("无故重复注册")
	}
	h.mu.Lock()
	h.agent["owner"] = "replacement"
	h.mu.Unlock()
	if err := b.step(); !errors.Is(err, bridgewire.ErrLost) || !initial.lost.Load() {
		t.Fatal("未识别失权", err)
	}
	get := te.runner.fn
	te.runner.fn = func(c Cmd) (Result, error) {
		if c.Name == "hc" && c.Args[0] == "get" {
			j := hcTerminalJSON("codex", 4242)
			j["created_ms"] = 99
			return jsonResult(j), nil
		}
		return get(c)
	}
	if err := b.step(); err == nil || h.seen("/v1/bridge/register") != 1 {
		t.Fatal("失权后不能接管重建的终端")
	}
	te.runner.fn = get
	if err := b.step(); err != nil {
		t.Fatal(err)
	}
	recovered := b.lease.Load()
	if recovered == initial || recovered.owner == initial.owner || h.seen("/v1/bridge/register") != 2 || recovered.lost.Load() {
		t.Fatal("未按原会话重新注册")
	}
	if _, err := initial.call(te.Env, "disconnect", nil); !errors.Is(err, bridgewire.ErrLost) || h.seen("/v1/bridge/disconnect") != 0 {
		t.Fatal("旧代不能断开新连接")
	}
}

// 版本不同的接收器不能接入，也不能按旧协议继续领取消息。
func TestReceiverVersionMismatchStopsWithInstructions(t *testing.T) {
	for _, protocol := range []string{"", "0", "2"} {
		te := hcEnv(t, "codex", 4242)
		h := newMockHub(t, te)
		h.protocol = protocol
		h.queue = []map[string]any{msg("m1")}
		b := NewBridge(te.Env)
		err := b.step()
		if !errors.Is(err, bridgewire.ErrVersion) || b.lease.Load() != nil || h.seen("/v1/bridge/tick") != 0 || countSends(te) != 0 {
			t.Fatalf("%q: %v", protocol, err)
		}
		for _, want := range []string{"telegram-serve", "./telegram/build.sh docker", "telegram-health"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("缺少处理命令 %s", want)
			}
		}
		run := te.runner.fn
		te.runner.fn = func(c Cmd) (Result, error) {
			if c.Name == "/bin/ps" {
				return Result{}, nil
			}
			return run(c)
		}
		if health := te.collectHealth(); health.Registry || health.Error != bridgewire.ErrVersion.Error() {
			t.Fatalf("巡检未报告版本不一致: %+v", health)
		}
		// 已接入后接收器换了版本：下一轮同样停止。
		h.protocol = strconv.Itoa(bridgewire.Protocol)
		if err := b.step(); err != nil {
			t.Fatal(err)
		}
		h.protocol = protocol
		if err := b.step(); !errors.Is(err, bridgewire.ErrVersion) {
			t.Fatal(err)
		}
	}
}

// 同版本的接收器因凭据拒绝时，报告原来的原因，不误导用户去更新。
func TestCredentialRejectionIsNotVersionMismatch(t *testing.T) {
	te := hcEnv(t, "codex", 4242)
	h := newMockHub(t, te)
	writeFile(t, te.dir+"/cfg/bridge-token", strings.Repeat("x", 64))
	b := NewBridge(te.Env)
	if err := b.step(); err == nil || errors.Is(err, bridgewire.ErrVersion) || !strings.Contains(err.Error(), "无接入进程权限") || h.seen("/v1/bridge/tick") != 0 {
		t.Fatal(err)
	}
}

// 工作进程不在、会话心跳还没过期时，不算健康，也仍可恢复。
func TestMissingWorkerIsUnhealthyButRecoverable(t *testing.T) {
	check := func(ps string, seen, want string, recover bool) {
		t.Helper()
		h := health{Time: 1000, Registry: true, Processes: true}
		h.matchLinks(ps, "/fixture/ask-human", "machine", []any{map[string]any{"id": "a", "host": "machine", "pane": "t60", "kind": "claude",
			"session": "hc-t60-40-600", "last_seen": json.Number(seen)}}, nil)
		if len(h.Links) != 1 || h.Links[0].State != want {
			t.Fatalf("%+v", h.Links)
		}
		if _, ok := recoveryLink(h, enrolled{Terminal: "t60", PID: 600}); ok != recover {
			t.Fatalf("%s 可恢复=%t", want, ok)
		}
	}
	front := "600 12 claude\n601 600 /fixture/ask-human\n"
	check(front, "995", "no_worker", true)
	check(front, "900", "stale", true)
	check("600 12 claude\n", "995", "missing", true)
	// 接收器刚重启时心跳清零。工作进程会自己重新登记，不向终端输入命令。
	check(front+"611 601 /fixture/ask-human\n", "0", "stale", false)
}

func TestRenewRefusesChangedBinding(t *testing.T) {
	e := hcEnv(t, "codex", 4242)
	h := newMockHub(t, e)
	b := NewBridge(e.Env)
	defer b.Close()
	if err := b.step(); err != nil {
		t.Fatal(err)
	}
	l := b.lease.Load()
	snap, err := e.agentSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	snap.Server = "different"
	if err := l.renew(e.Env, snap, ""); err == nil || h.seen("/v1/bridge/renew") != 0 {
		t.Fatal("身份变化后仍续租")
	}
	if outcome, note := e.dispatchBound(b.agent, msg("changed"), func(Snapshot) error { return bridgewire.ErrLost }); outcome != "defer" || !strings.Contains(note, "领取权") || countSends(e) != 0 {
		t.Fatal("领取失效后输入了终端")
	}
	snap, err = e.agentSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	stalled := time.Now().Add(-time.Duration(bridgewire.MaxDispatchSeconds+1) * time.Second)
	l.progress.Store(&stalled)
	l.touch(false)
	if err := l.renew(e.Env, snap, ""); err == nil || h.seen("/v1/bridge/renew") != 0 {
		t.Fatal("后台续租掩盖主循环停滞")
	}
}

func TestCheckAfterRenewAndIdempotentDisconnect(t *testing.T) {
	e, bound := dispatchEnv(t, "codex", func(c Cmd) (Result, error) { t.Error("不应投递"); return Result{}, nil })
	h := newMockHub(t, e)
	b := NewBridge(e.Env)
	if err := b.step(); err != nil {
		t.Fatal(err)
	}
	before := e.runner.fn
	outcome, _ := e.dispatchBound(bound, msg("at-verify"), func(Snapshot) error {
		e.runner.fn = func(c Cmd) (Result, error) {
			if c.Name == "hc" && c.Args[0] == "get" {
				j := hcTerminalJSON("codex", 4242)
				j["status"] = map[string]any{"app": "codex", "state": "blocked"}
				return jsonResult(j), nil
			}
			return before(c)
		}
		return nil
	})
	if outcome != "defer" || countSends(e) != 0 {
		t.Fatal("领取复核中变为 blocked，仍然投递")
	}
	b.Close()
	b.Close()
	if err := b.step(); err == nil || h.seen("/v1/bridge/disconnect") != 1 || h.seen("/v1/bridge/register") != 1 {
		t.Fatal("已关闭连接重新注册")
	}
}

func healthFixture(now int64, samples []bridgewire.Link, extra ...any) health {
	h := health{Time: now, Registry: true, Processes: true}
	ps := "600 12 codex\n"
	for id := 601; id <= 604; id++ {
		ps += fmt.Sprintf("%d 600 /fixture/ask-human\n%d %d /fixture/ask-human\n", id, id+10, id)
	}
	reg := map[string]any{"id": "a", "host": "machine", "pane": "t60", "kind": "codex", "session": "hc-t60-40-600", "last_seen": json.Number("999")}
	h.matchLinks(ps, "/fixture/ask-human", "machine", append([]any{reg}, extra...), samples)
	return h
}

func TestWatchDoesNotCountItselfAsStdio(t *testing.T) {
	h := health{Time: 1000, Registry: true, Processes: true}
	watcher := os.Getpid()
	parent := watcher + 1
	ps := fmt.Sprintf("%d 12 codex\n%d %d /fixture/ask-human\n", parent, watcher, parent)
	h.matchLinks(ps, "/fixture/ask-human", "machine", nil, nil)
	if len(h.Links) != 0 {
		t.Fatal("巡检程序被误算为入口", h.Links)
	}
}

func TestHealthDoesNotShareSessionHeartbeat(t *testing.T) {
	links := []bridgewire.Link{
		{AgentID: "a", Front: 601, Worker: 611, Role: "owner", LastSeen: 999},
		{AgentID: "a", Front: 602, Worker: 612, Role: "standby", LastSeen: 993},
		{AgentID: "a", Front: 603, Worker: 613, Role: "standby", LastSeen: 910},
		{AgentID: "a", Front: 604, Worker: 611, Role: "owner", LastSeen: 999}, // 错误的父子关系
	}
	h := healthFixture(1000, links)
	if len(h.Sessions) != 1 || len(h.Links) != 4 {
		t.Fatalf("worker 被重复计数: %+v", h)
	}
	for i, expected := range []string{"online", "standby", "stale", "unverified"} {
		l := h.Links[i]
		if l.State != expected || l.Age != []int64{1, 7, 90, -1}[i] || l.Front != 601+i || l.Worker != 611+i {
			t.Fatalf("入口 %d: %+v", i, l)
		}
	}
	if recoverable(h.Links[2]) {
		t.Fatal("禁止对过期候补入口执行终端恢复")
	}
	h = healthFixture(1000, nil)
	for _, l := range h.Links {
		if l.State != "unverified" || l.Age != -1 {
			t.Fatal("会话的一条心跳不能证明每个入口在线", l)
		}
	}
	if h.Sessions[0].State != "online" {
		t.Fatal("会话级状态丢失")
	}
	links[0].Role = "lost"
	h = healthFixture(1000, links)
	if h.Links[0].State != "lost" || h.Links[1].State != "waiting_owner" {
		t.Fatal("没有活跃 owner 时不能判定候补健康", h.Links)
	}
}

func TestHealthRejectsAmbiguousOrStalePID(t *testing.T) {
	records := []bridgewire.Link{{AgentID: "a", Front: 601, Worker: 611, Role: "owner", LastSeen: 999}}
	other := map[string]any{"id": "b", "host": "machine", "session": "hc-t77-20-600", "pane": "t77", "kind": "codex", "last_seen": json.Number("1000")}
	h := healthFixture(1000, records, other)
	if h.Links[0].Pane != "t60" || h.Links[0].Age != 1 || h.Links[1].State != "unverified" || h.Links[1].Pane != "" {
		t.Fatal("按父 PID 套用了更新的其他会话", h)
	}
	records = append(records, bridgewire.Link{AgentID: "b", Front: 601, Worker: 611, Role: "owner", LastSeen: 1000})
	h = healthFixture(1000, records, other)
	if h.Links[0].State != "ambiguous" {
		t.Fatal("证据冲突仍判为在线")
	}
	h = healthFixture(1031, records[:1])
	if h.Links[0].State != "stale" || h.Sessions[0].State != "stale" {
		t.Fatal(h)
	}
	h = healthFixture(998, records[:1])
	if h.Links[0].State != "stale" {
		t.Fatal("未来心跳不可信")
	}
}

func TestRecoveryDoesNotReuseFaultsAfterRebinding(t *testing.T) {
	q := newQueue()
	target := enrolled{PID: 123, Terminal: "t6", Created: 1, Space: "sp1", Tab: "tab1"}
	h := health{Processes: true, Registry: true, Links: []LinkHealth{{Parent: 123, Front: 124, Worker: 125, Pane: "t6", Role: "owner", State: "stale", Age: 100}}}
	next := func() {
		h.Links[0].Age++
		q.update(h, []enrolled{target}, time.Now())
	}
	next()
	next()
	h.Links[0].Worker = 126
	next()
	next()
	if len(q.slot) > 0 {
		t.Fatal("新 worker 沿用了老入口的异常次数")
	}
	h.Links = append(h.Links, LinkHealth{Parent: 123, Front: 127, State: "unverified"})
	if _, ok := recoveryLink(h, target); ok {
		t.Fatal("未确认的第二入口未阻断恢复")
	}
	next()
	h.Links = h.Links[:1]
	next()
	next()
	if len(q.slot) > 0 {
		t.Fatal("非连续故障触发恢复")
	}
	next()
	if len(q.slot) != 1 {
		t.Fatal("同一入口连续异常未进入恢复队列")
	}
}

func TestLeaseConflictClassification(t *testing.T) {
	if bridgewire.Conflict("owner_lost") != bridgewire.ErrLost || bridgewire.Conflict("owner_busy") != bridgewire.ErrBusy || bridgewire.Conflict("version_mismatch") != bridgewire.ErrVersion {
		t.Fatal("未识别租约冲突")
	}
	for _, code := range []string{"", bridgewire.ErrLost.Error(), "OWNER_LOST"} {
		if bridgewire.Conflict(code) != nil {
			t.Fatal("未知分类触发了接管")
		}
	}
}
