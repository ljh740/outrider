package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/ledger"
	"github.com/ljh740/outrider/internal/route"
	"github.com/ljh740/outrider/internal/testutil"
)

// waitWorld 用模拟时钟驱动等待：每次计时器触发就推进时间，并执行到期的外部动作。
type waitWorld struct {
	*world
	now   time.Time
	at    map[int]func() // 相对开始时间的秒数 → 动作
	start time.Time
	n     int
	runs  int // 台账和终端查询总次数

	onGet func(terminal string) // 每次查询终端之前执行
}

// getHook 在 hc get 之前执行动作，用来在读取台账与查看终端之间插入变化。
type getHook struct {
	hcrun.Runner
	w *waitWorld
}

func (h getHook) Run(c context.Context, name string, args []string, stdin []byte) (hcrun.Result, error) {
	if f := h.w.onGet; f != nil && name == "hc" && len(args) > 1 && args[0] == "get" {
		h.w.onGet = nil // 动作自身也会查询终端
		defer func() {
			if h.w.onGet == nil {
				h.w.onGet = f
			}
		}()
		f(args[1])
	}
	return h.Runner.Run(c, name, args, stdin)
}

const peerPID = 77

func newWaitWorld(t *testing.T) *waitWorld {
	w := &waitWorld{world: newWorld(t), now: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC), at: map[int]func(){}}
	w.start = w.now
	w.laptop.Terms["t2"] = testutil.Term{Name: "dev", CreatedMS: 2000, PID: peerPID, Status: "working", StatusMS: w.now.UnixMilli(), Turn: 4}
	w.home.Terms["t3"] = testutil.Term{Name: "worker", CreatedMS: 3000, PID: peerPID, Status: "working", StatusMS: w.now.UnixMilli(), Turn: 4}
	return w
}

func (w *waitWorld) as(terminal string, args []string, stdin string) result {
	w.t.Helper()
	env := map[string]string{"HOME": w.root, "XDG_STATE_HOME": w.laptopState}
	if terminal != "" {
		env["HC_TERMINAL_ID"] = terminal
	}
	var out bytes.Buffer
	code := Main(context.Background(), Env{Args: args, Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &out, Getenv: mapEnv(env), Runner: getHook{w.laptop, w},
		Hostname: "laptop-host", Cwd: w.repo, Now: func() time.Time { return w.now }, After: w.tick})
	r := result{code: code, raw: out.String()}
	json.Unmarshal(out.Bytes(), &r.out)
	return r
}

func (w *waitWorld) tick(d time.Duration) <-chan time.Time {
	to := w.now.Add(max(d, time.Millisecond))
	for {
		next := -1
		for s := range w.at {
			if at := w.start.Add(time.Duration(s) * time.Second); !at.After(to) && (next < 0 || s < next) {
				next = s
			}
		}
		if next < 0 {
			break
		}
		w.now = w.start.Add(time.Duration(next) * time.Second)
		f := w.at[next]
		delete(w.at, next)
		f()
	}
	if w.now.Before(to) {
		w.now = to
	}
	c := make(chan time.Time, 1)
	c <- w.now
	return c
}

func (w *waitWorld) create(recipient string, on ...string) {
	w.t.Helper()
	in := fmt.Sprintf(`{"schema":1,"kind":"handoff","title":"`+testutil.Secret+`","request":"`+testutil.Secret+`","recipient":{"terminal":%q},"source_kind":"user_direct","task_id":"T1","event_id":"c1"}`, recipient)
	if r := w.as("t1", append([]string{"create", "--input-file", "-"}, on...), in); r.code != 0 {
		w.t.Fatal(r.raw)
	}
}

func (w *waitWorld) event(terminal, kind string, extra ...string) {
	w.t.Helper()
	w.n++
	in := map[string]any{"schema": 1, "kind": kind, "event_id": fmt.Sprintf("e%d", w.n), "body": testutil.Secret}
	for i := 0; i+1 < len(extra); i += 2 {
		in[extra[i]] = extra[i+1]
	}
	b, _ := json.Marshal(in)
	if r := w.as(terminal, []string{"append", "T1", "--input-file", "-"}, string(b)); r.code != 0 {
		w.t.Fatal(kind, r.raw)
	}
}

func (w *waitWorld) wait(args ...string) result {
	w.t.Helper()
	r := w.as("t1", append([]string{"wait", "T1"}, args...), "")
	if strings.Contains(r.raw, testutil.Secret) {
		w.t.Fatal("输出含有正文、标题或会话内容", r.raw)
	}
	if slices.Contains(args, "--on") && strings.Contains(r.raw, w.root) {
		w.t.Fatal("输出带出了远端路径", r.raw)
	}
	return r
}

func (w *waitWorld) expect(r result, code int, reason string, after int) {
	w.t.Helper()
	if r.code != code || r.out["reason"] != reason || r.out["after"] != float64(after) {
		w.t.Fatalf("应为 %d %s after=%d：%d %s", code, reason, after, r.code, r.raw)
	}
}

func (w *waitWorld) ledgerFiles() string {
	w.t.Helper()
	var b strings.Builder
	filepath.Walk(w.laptopState, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() && !strings.HasSuffix(p, "-shm") && !strings.HasSuffix(p, "-wal") {
			data, _ := os.ReadFile(p)
			fmt.Fprintf(&b, "%s %x\n", p, data)
		}
		return nil
	})
	return b.String()
}

func TestWaitReturnsExistingAndLaterOutcomes(t *testing.T) {
	for _, c := range []struct {
		kind, reason string
		code         int
	}{{"result", "result", 0}, {"blocked", "blocked", 10}, {"awaiting_user", "awaiting_user", 11}} {
		w := newWaitWorld(t)
		w.create("t2")
		w.event("t1", "sent", "message_id", "m1")
		w.expect(w.wait("--once"), 17, "pending", 2)
		w.at[100] = func() { w.event("t2", "started") }
		w.at[200] = func() { w.event("t2", "note") }
		w.at[301] = func() { w.event("t2", c.kind, "in_reply_to", "m1") }
		r := w.wait()
		w.expect(r, c.code, c.reason, 5)
		if waited := r.out["waited_seconds"].(float64); waited < 301 || waited > 304 {
			t.Fatal("没有尽快返回", waited)
		}
		if get(r.out, "event", "actor_id") == nil || r.out["accepted"] != false || r.out["needs_review"] != (c.kind == "result") {
			t.Fatal(r.raw)
		}
		w.expect(w.wait(), c.code, c.reason, 5)         // 首次读取现状，立即返回
		w.expect(w.wait("--once"), c.code, c.reason, 5) // 只看一次也相同
		// 续等不重复返回同一事件。
		w.expect(w.wait("--after", "5", "--max-wait", "5"), 17, "timeout", 5)
		w.at[int(w.now.Sub(w.start)/time.Second)+20] = func() { w.event("t1", "close") }
		r = w.wait("--after", "5")
		w.expect(r, 0, "closed", 6)
		if r.out["accepted"] != true {
			t.Fatal(r.raw)
		}
	}
}

// blocked 之后继续工作，不应再当作受阻。
func TestWaitFollowsTheLatestState(t *testing.T) {
	w := newWaitWorld(t)
	w.create("t2")
	w.event("t1", "sent")
	w.event("t2", "blocked")
	w.event("t2", "started")
	w.expect(w.wait("--max-wait", "10"), 17, "timeout", 4)
	w.event("t1", "drop")
	w.expect(w.wait(), 12, "dropped", 5)
	w.expect(w.wait("--after", "5", "--once"), 17, "pending", 5)
	if r := w.wait("--after", "6"); r.code != 4 || r.errCode() != "invalid_cursor" {
		t.Fatal(r.raw)
	}
	if r := w.as("t1", []string{"wait", "missing"}, ""); r.code != 3 {
		t.Fatal(r.raw)
	}
}

func TestOldResultsNeverPassForRework(t *testing.T) {
	w := newWaitWorld(t)
	w.create("t2")
	w.event("t1", "sent", "message_id", "m1")
	w.event("t2", "result", "in_reply_to", "m1") // 3
	w.expect(w.wait(), 0, "result", 3)
	w.event("t1", "note")                     // 4
	w.event("t1", "sent", "message_id", "m2") // 5，返修
	r := w.wait("--max-wait", "10")
	w.expect(r, 17, "timeout", 5)
	if get(r.out, "latest_result", "current") != false || get(r.out, "latest_result", "seq") != 3.0 || r.out["round_seq"] != 5.0 {
		t.Fatal(r.raw)
	}
	w.expect(w.wait("--after", "3"), 13, "rework", 5) // 旧游标会先得知返修，不会拿到旧结果
	w.expect(w.wait("--after", "2"), 13, "rework", 5)
	w.event("t2", "note")
	w.event("t2", "result", "in_reply_to", "m2") // 7
	for _, args := range [][]string{nil, {"--after", "3"}, {"--after", "5"}} {
		r = w.wait(args...)
		w.expect(r, 0, "result", 7)
		if get(r.out, "event", "seq") != 7.0 {
			t.Fatal(r.raw)
		}
	}
	// 关闭后重开也是新一轮，等待途中发生时直接返回。
	w.event("t1", "close") // 8
	w.at[int(w.now.Sub(w.start)/time.Second)+30] = func() { w.event("t1", "reopen") }
	w.expect(w.wait("--after", "8"), 13, "reopened", 9)
	w.expect(w.wait("--once"), 17, "pending", 9)
	w.event("t1", "sent", "message_id", "m3") // 10，重开后的首次投递
	w.event("t2", "result")
	w.expect(w.wait(), 0, "result", 11)
}

// 回执晚于结果入账、重复回执、并行追问，都不能让有效结果作废或让旧结果复活。
func TestReceiptOrderDoesNotHideResults(t *testing.T) {
	w := newWaitWorld(t)
	w.create("t2")
	w.event("t2", "result", "in_reply_to", "m1") // 2
	w.event("t1", "sent", "message_id", "m1")    // 3，首次投递的回执后到
	w.expect(w.wait(), 0, "result", 3)
	w.event("t1", "sent", "message_id", "m1") // 4，同一消息再次入账
	w.expect(w.wait(), 0, "result", 4)
	w.event("t2", "result", "in_reply_to", "m2") // 5，返修结果先于其回执
	w.event("t1", "sent", "message_id", "m2")    // 6
	r := w.wait()
	w.expect(r, 0, "result", 6)
	if get(r.out, "event", "seq") != 5.0 {
		t.Fatal(r.raw)
	}
	w.expect(w.wait("--after", "4"), 0, "result", 6)
	w.event("t1", "sent", "message_id", "m3")
	w.expect(w.wait("--once"), 17, "pending", 7)
}

// 只有接收方提交的结果才算数。
func TestOwnerCannotSatisfyItsOwnWait(t *testing.T) {
	w := newWaitWorld(t)
	w.create("t2")
	w.event("t1", "sent")
	w.event("t1", "result")
	w.event("t1", "awaiting_user")
	w.expect(w.wait("--once"), 17, "pending", 4)
	r := w.as("t9", []string{"wait", "T1", "--once"}, "") // 身份不可核实时仍可只读
	w.expect(r, 11, "awaiting_user", 4)
}

func TestRecipientWaitsForTheOwner(t *testing.T) {
	w := newWaitWorld(t)
	w.create("t2")
	w.event("t1", "sent", "message_id", "m1")
	w.event("t2", "started")
	w.event("t2", "result")
	wait := func(args ...string) result { return w.as("t2", append([]string{"wait", "T1"}, args...), "") }
	w.expect(wait("--max-wait", "60"), 17, "timeout", 4) // 自己的结果不会唤醒自己
	w.event("t1", "sent", "message_id", "m2")
	w.expect(wait(), 13, "rework", 5)
	w.event("t2", "result")
	w.event("t1", "close")
	w.expect(wait(), 0, "closed", 7)
}

func TestWaitReportsThePeerTerminal(t *testing.T) {
	set := func(change func(*testutil.Term)) func(*waitWorld) {
		return func(w *waitWorld) {
			term := w.laptop.Terms["t2"]
			change(&term)
			term.StatusMS = w.now.UnixMilli()
			w.laptop.Terms["t2"] = term
		}
	}
	for name, c := range map[string]struct {
		reason string
		change func(*waitWorld)
	}{
		"结束":    {"peer_exited", set(func(x *testutil.Term) { x.State = "finished" })},
		"不存在":   {"peer_exited", func(w *waitWorld) { delete(w.laptop.Terms, "t2") }},
		"地址重用":  {"peer_exited", set(func(x *testutil.Term) { x.CreatedMS++ })},
		"换了进程":  {"peer_exited", set(func(x *testutil.Term) { x.PID++ })},
		"报错":    {"peer_error", set(func(x *testutil.Term) { x.Status = "error" })},
		"确认弹窗":  {"peer_blocked", set(func(x *testutil.Term) { x.Status = "blocked" })},
		"停下无结果": {"peer_stopped", set(func(x *testutil.Term) { x.Status = "done" })},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWaitWorld(t)
			w.create("t2")
			w.event("t1", "sent")
			w.at[60] = func() { c.change(w) }
			r := w.wait()
			w.expect(r, 14, c.reason, 2)
			if r.out["event"] != nil || r.out["needs_review"] != false {
				t.Fatal("终端状态被当成任务结果", r.raw)
			}
			if waited := r.out["waited_seconds"].(float64); waited > 120 {
				t.Fatal("过晚返回", waited)
			}
			// 只看台账时不受终端影响。
			w.expect(w.wait("--ledger-only", "--max-wait", "100"), 17, "timeout", 2)
		})
	}
}

func TestTransientPeerStatesAndLastMomentResults(t *testing.T) {
	w := newWaitWorld(t)
	w.create("t2")
	w.event("t1", "sent")
	term := w.laptop.Terms["t2"]
	bad := term
	bad.Status = "error"
	w.at[14] = func() { w.laptop.Terms["t2"] = bad }
	w.at[17] = func() { w.laptop.Terms["t2"] = term } // 复查时已恢复
	w.expect(w.wait("--max-wait", "60"), 17, "timeout", 2)
	// 终端刚停下、结果同时写入：返回结果。
	base := int(w.now.Sub(w.start) / time.Second)
	w.at[base+20] = func() {
		w.event("t2", "result")
		w.laptop.Terms["t2"] = testutil.Term{CreatedMS: 2000, State: "finished"}
	}
	w.expect(w.wait(), 0, "result", 3)
	// 结果写在读取台账之后、确认终端结束之前：仍返回结果。
	w = newWaitWorld(t)
	w.create("t2")
	w.event("t1", "sent")
	w.laptop.Terms["t2"] = testutil.Term{CreatedMS: 2000, State: "finished"}
	seen := 0
	w.onGet = func(terminal string) {
		if terminal != "t2" {
			return
		}
		if seen++; seen == 2 {
			w.laptop.Terms["t2"] = term
			w.event("t2", "result")
			w.laptop.Terms["t2"] = testutil.Term{CreatedMS: 2000, State: "finished"}
		}
	}
	w.expect(w.wait(), 0, "result", 3)
	if seen != 2 {
		t.Fatal(seen)
	}
	// 刚投递时对方还没开始工作，不判断为停下。
	w = newWaitWorld(t)
	term.Status = "idle"
	term.StatusMS = w.now.Add(-time.Hour).UnixMilli()
	w.laptop.Terms["t2"] = term
	w.create("t2")
	w.event("t1", "sent")
	w.expect(w.wait("--max-wait", "25"), 17, "timeout", 2)
	w.expect(w.wait(), 14, "peer_stopped", 2)
}

func TestNoProgressAndResume(t *testing.T) {
	w := newWaitWorld(t)
	w.create("t2")
	w.event("t1", "sent")
	r := w.wait("--stall", "120", "--max-wait", "9000")
	w.expect(r, 15, "no_progress", 2)
	if idle := r.out["idle_seconds"].(float64); idle < 120 || idle > 130 {
		t.Fatal(idle)
	}
	resume := func(r result) []string {
		var args []string
		for _, v := range r.out["resume"].([]any) {
			args = append(args, v.(string))
		}
		if args[0] != "handoff" {
			t.Fatal(args)
		}
		return args[1:]
	}
	// 直接执行给出的命令即可续等，且不会因同一段停顿立刻再次返回。
	args := resume(r)
	if !slices.Contains(args, "--stall") || !slices.Contains(args, "9000") {
		t.Fatal(args)
	}
	before := w.now
	w.expect(w.as("t1", args, ""), 15, "no_progress", 2)
	if w.now.Sub(before) < 100*time.Second {
		t.Fatal("立即重复返回")
	}
	// 客户端仍有动静就不算停滞。
	fresh := w.laptop.Terms["t2"]
	fresh.StatusMS = w.now.UnixMilli()
	w.laptop.Terms["t2"] = fresh
	for s := range 20 {
		w.at[int(w.now.Sub(w.start)/time.Second)+60*(s+1)] = func() {
			term := w.laptop.Terms["t2"]
			term.StatusMS = w.now.UnixMilli()
			w.laptop.Terms["t2"] = term
		}
	}
	w.expect(w.wait("--stall", "120", "--max-wait", "1200"), 17, "timeout", 2)
	w.expect(w.wait("--stall", "0", "--max-wait", "9000"), 17, "timeout", 2)
	w.at[int(w.now.Sub(w.start)/time.Second)+5] = func() { w.event("t2", "result") }
	w.expect(w.as("t1", resume(w.wait("--max-wait", "1", "--stall", "0")), ""), 17, "timeout", 2)
	w.now = w.now.Add(10 * time.Second)
	w.tick(0)
	w.expect(w.wait(), 0, "result", 3)
}

func TestWaitIsReadOnlyAndQuiet(t *testing.T) {
	w := newWaitWorld(t)
	w.create("t2")
	w.event("t1", "sent")
	before := w.ledgerFiles()
	calls := 0
	w.laptop.Fallback = countingRunner{hcrun.Exec{}, &calls}
	w.expect(w.wait("--max-wait", "600", "--stall", "0"), 17, "timeout", 2)
	if w.ledgerFiles() != before {
		t.Fatal("等待改动了状态目录")
	}
	if calls > 3 { // 只在开始时解析一次项目
		t.Fatal("反复调用 git", calls)
	}
	if r := w.as("", []string{"wait", "T1", "--max-wait", "5"}, ""); r.code != 17 { // 没有终端身份也能只读等待
		t.Fatal(r.raw)
	}
	for _, args := range [][]string{{"--after", "x"}, {"--after", "-1"}, {"--max-wait", "0"}, {"--stall", "-1"}, {"--once", "--yield"},
		{"--human"}, {"--timeout", "5"}} {
		if r := w.wait(args...); r.code != 2 {
			t.Fatal(args, r.raw)
		}
	}
	for _, args := range [][]string{{"--yield"}, {"--self"}} { // 这些功能需要真实身份
		if r := w.as("", append([]string{"wait", "T1"}, args...), ""); r.code != 6 {
			t.Fatal(args, r.raw)
		}
	}
}

type countingRunner struct {
	hcrun.Runner
	n *int
}

func (r countingRunner) Run(c context.Context, name string, args []string, in []byte) (hcrun.Result, error) {
	*r.n++
	return r.Runner.Run(c, name, args, in)
}

// 事件按它回复的投递归入轮次，与入账先后无关。
func TestRepliesFollowTheirDelivery(t *testing.T) {
	codes := map[string]int{"result": 0, "blocked": 10, "awaiting_user": 11}
	for kind, code := range codes {
		for _, reopen := range []bool{false, true} {
			w := newWaitWorld(t)
			w.create("t2")
			w.event("t1", "sent", "message_id", "m1")
			w.event("t2", "result", "in_reply_to", "m1") // 3
			if reopen {
				w.event("t1", "close")
				w.event("t1", "reopen")
			}
			w.event("t1", "sent", "message_id", "m2")
			w.event("t2", kind, "in_reply_to", "m1") // 迟到的旧回复
			n := 5
			if reopen {
				n = 7
			}
			w.expect(w.wait("--once"), 17, "pending", n)
			// 关联编号写错时按先后顺序，不丢弃真实进展。
			w.event("t2", kind, "in_reply_to", "typo")
			w.expect(w.wait("--once"), code, kind, n+1)
		}
		// 本轮进展先于投递回执入账。
		w := newWaitWorld(t)
		w.create("t2")
		w.event("t1", "sent", "message_id", "m1")
		w.event("t2", "result", "in_reply_to", "m1")
		w.event("t2", kind, "in_reply_to", "m2")  // 4
		w.event("t1", "sent", "message_id", "m2") // 5
		w.expect(w.wait("--once"), code, kind, 5)
		w.expect(w.wait("--once", "--after", "3"), code, kind, 5)
		w.expect(w.wait("--once", "--after", "4"), 17, "pending", 5) // 已处理过，回执不再提醒
	}
	// 旧回复晚于本轮结果，不影响本轮结果。
	w := newWaitWorld(t)
	w.create("t2")
	w.event("t1", "sent", "message_id", "m1")
	w.event("t1", "sent", "message_id", "m2")
	w.event("t2", "result", "in_reply_to", "m2") // 4
	w.event("t2", "result", "in_reply_to", "m1")
	r := w.wait()
	w.expect(r, 0, "result", 5)
	if get(r.out, "event", "seq") != 4.0 || get(r.out, "latest_result", "seq") != 4.0 {
		t.Fatal(r.raw)
	}
}

// 关闭和放弃是任务的终态，即使引用的是旧消息也必须返回。
func TestTerminalEventsIgnoreReplyTarget(t *testing.T) {
	for kind, c := range map[string]struct {
		code   int
		reason string
	}{"close": {0, "closed"}, "drop": {12, "dropped"}} {
		w := newWaitWorld(t)
		w.create("t2")
		for _, m := range []string{"m1", "m2"} {
			w.event("t1", "sent", "message_id", m)
			w.event("t2", "result", "in_reply_to", m)
		}
		w.event("t1", kind, "in_reply_to", "m1") // 6
		w.expect(w.wait("--once"), c.code, c.reason, 6)
		w.expect(w.wait("--once", "--after", "5"), c.code, c.reason, 6)
		w.event("t1", "reopen") // 重开后，旧的终态不再算数
		w.expect(w.wait("--once"), 17, "pending", 7)
	}
}

// 重开后旧投递的回执再次入账，或这时才首次入账，都不能让旧回复复活。
func TestOldReceiptsDoNotReviveReplies(t *testing.T) {
	for kind, code := range map[string]int{"result": 0, "blocked": 10, "awaiting_user": 11} {
		for _, first := range []bool{false, true} {
			w := newWaitWorld(t)
			w.create("t2")
			if first {
				w.event("t1", "note", "message_id", "m1")
			} else {
				w.event("t1", "sent", "message_id", "m1")
			}
			w.event("t2", "result", "in_reply_to", "m1")
			w.event("t1", "close")
			w.event("t1", "reopen")
			w.event("t1", "sent", "message_id", "m1") // 6
			w.event("t2", kind, "in_reply_to", "m1")  // 7
			w.expect(w.wait("--once"), 17, "pending", 7)
			w.expect(w.wait("--once", "--after", "4"), 13, "reopened", 7)
			// 真正的再次派发仍是这一轮的首次投递，其回复正常生效。
			w.event("t1", "sent", "message_id", "m2")
			w.expect(w.wait("--once", "--after", "7"), 17, "pending", 8)
			w.event("t2", kind, "in_reply_to", "m2")
			w.expect(w.wait("--once"), code, kind, 9)
		}
	}
}

// 游标之后的再次派发都要告知，不论上一轮有没有结果。
func TestRedispatchWithoutResult(t *testing.T) {
	for _, between := range []string{"", "started", "blocked"} {
		w := newWaitWorld(t)
		w.create("t2")
		w.event("t1", "sent", "message_id", "m1")
		n := 2
		if between != "" {
			w.event("t2", between)
			n++
		}
		w.event("t1", "sent", "message_id", "m1") // 同一投递重复入账
		n++
		if r := w.wait("--once", "--after", fmt.Sprint(n-1)); r.code != 17 {
			t.Fatal(r.raw)
		}
		w.event("t1", "sent", "message_id", "m2")
		w.expect(w.wait("--once", "--after", fmt.Sprint(n)), 13, "rework", n+1)
		w.expect(w.wait("--once"), 17, "pending", n+1)
		w.event("t2", "started") // 已经开工也不掩盖返修
		w.expect(w.wait("--once", "--after", fmt.Sprint(n)), 13, "rework", n+2)
		w.expect(w.wait("--once", "--after", fmt.Sprint(n+1)), 17, "pending", n+2)
	}
}

// ---- 跨机 ----

func remoteWaitWorld(t *testing.T) (*waitWorld, string) {
	w := newWaitWorld(t)
	exec := w.laptop.Exec
	w.laptop.Exec = func(args []string, stdin []byte) (hcrun.Result, error) {
		w.runs++
		return exec(args, stdin)
	}
	r := w.run(w.home, w.homeEnv, w.repo, "", "project", "resolve")
	pid, _ := get(r.out, "project", "project_id").(string)
	if pid == "" {
		t.Fatal(r.raw)
	}
	return w, pid
}

func TestRemoteWait(t *testing.T) {
	w, pid := remoteWaitWorld(t)
	on := []string{"--on", "home", "--project", pid}
	w.create("home/t3", on...)
	remote := func(kind string) {
		t.Helper()
		w.n++
		in := fmt.Sprintf(`{"schema":1,"kind":%q,"event_id":"r%d","body":"`+testutil.Secret+`"}`, kind, w.n)
		if r := w.run(w.home, w.homeEnv, w.repo, in, "append", "T1", "--input-file", "-"); r.code != 0 {
			t.Fatal(r.raw)
		}
	}
	// 权威机的事件时间由它自己的时钟决定，这里只核对顺序和结论。
	w.runs = 0
	w.at[100] = func() { remote("started") }
	w.at[200] = func() { remote("result") }
	r := w.wait(append(on, "--stall", "0")...)
	w.expect(r, 0, "result", 3)
	if r.out["authority_core_id"] != homeID || get(r.out, "event", "seq") != 3.0 {
		t.Fatal(r.raw)
	}
	if w.runs > 20 {
		t.Fatal("远端查询过于频繁", w.runs)
	}
	dirEmpty(t, filepath.Join(w.laptopState, "herdr-handoff")) // 不建本机副本
	args := []string{}
	for _, v := range r.out["resume"].([]any) {
		args = append(args, v.(string))
	}
	if !slices.Contains(args, homeID) || !slices.Contains(args, "home") {
		t.Fatal(args)
	}
	w.expect(w.as("t1", append(args[1:], "--max-wait", "20"), ""), 17, "timeout", 3)

	// 远端终端可以经 core ID 找到并核对。
	delete(w.home.Terms, "t3")
	w.expect(w.wait(append(on, "--after", "3", "--stall", "0")...), 14, "peer_exited", 3)
	for _, bad := range [][]string{{"--on", "home"}, {"--on", "home", "--project", pid, "--core-id", laptopID}, {"--on", "other", "--project", pid},
		{"--on", "home", "--project", pid, "--state-dir", "/x"}, {"--on", "home", "--project", "pmissing"}} {
		if r := w.wait(bad...); r.code == 0 || r.code >= 10 {
			t.Fatal(bad, r.raw)
		}
	}
}

func TestRemoteWaitNeverFallsBack(t *testing.T) {
	w, pid := remoteWaitWorld(t)
	on := []string{"--on", "home", "--project", pid, "--stall", "0"}
	w.create("home/t3", on[:4]...)
	exec := w.laptop.Exec
	// 短暂失败会重试，连续失败才返回，且不在本机读写。
	fails := 2
	w.laptop.Exec = func(args []string, stdin []byte) (hcrun.Result, error) {
		if w.now.Sub(w.start) > 60*time.Second && fails > 0 {
			fails--
			return hcrun.Result{Code: 1, Stdout: []byte(`{"error":{"kind":"offline","message":"gone"}}`)}, nil
		}
		return exec(args, stdin)
	}
	w.expect(w.wait(append(on, "--max-wait", "200")...), 17, "timeout", 1)
	fails = 100
	r := w.wait(append(on, "--max-wait", "2000")...)
	if r.code != 8 {
		t.Fatal(r.raw)
	}
	w.start = w.now // 开始时正常，途中断开
	r = w.wait(append(on, "--max-wait", "2000")...)
	w.expect(r, 8, "authority_unreachable", 1)
	if len(r.out["resume"].([]any)) == 0 {
		t.Fatal(r.raw)
	}
	// 路由名改指到另一台机器。
	fails = 0
	other := &testutil.Core{ID: "cccccccccccccccc", Name: "other", Terms: map[string]testutil.Term{}}
	w.start = w.now
	w.at[50] = func() { w.laptop.Machines["home"] = other }
	w.expect(w.wait(append(on, "--max-wait", "2000")...), 6, "authority_changed", 1)
	w.laptop.Machines["home"] = w.home
	dirEmpty(t, filepath.Join(w.laptopState, "herdr-handoff"))
	// 远端没有声明支持时明确拒绝，不发送任务数据。
	w.laptop.Exec = func(args []string, stdin []byte) (hcrun.Result, error) {
		res, err := exec(args, stdin)
		if strings.Contains(string(stdin), "T1") {
			t.Fatal("向不支持的远端发送了任务号")
		}
		var m map[string]any
		json.Unmarshal(res.Stdout, &m)
		m["stdout"] = stripWait(t, m["stdout"].(string))
		b, _ := json.Marshal(m)
		return hcrun.Result{Stdout: b}, err
	}
	if r := w.wait(on...); r.code != 8 || r.errCode() != "unsupported_peer" {
		t.Fatal(r.raw)
	}
}

// rerouteAfter 在第 left 次查询机器列表之后执行动作。
type rerouteAfter struct {
	hcrun.Runner
	left, count int
	f           func()
}

func (r *rerouteAfter) Run(c context.Context, name string, args []string, in []byte) (hcrun.Result, error) {
	res, err := r.Runner.Run(c, name, args, in)
	if name == "hc" && len(args) > 1 && args[0] == "machine" && args[1] == "ls" {
		if r.count++; r.count == r.left {
			r.f()
		}
	}
	return res, err
}

// 经临时路由等待时，续等命令保留别名和固定的 core ID。
func TestWaitThroughManagedRoute(t *testing.T) {
	w := newWorld(t)
	id := w.homeProject()
	w.config("routes", map[string]any{"schema": 1, "routes": map[string]route.Target{"lab-route": {CoreID: homeID, SSHHost: "lab-host", Projects: []string{id}}}})
	in := `{"schema":1,"kind":"handoff","title":"x","request":"x","recipient":{"terminal":"t3"},"source_kind":"user_direct","task_id":"T1","event_id":"c1"}`
	if r := w.run(w.home, w.homeEnv, w.repo, in, "create", "--input-file", "-"); r.code != 0 {
		t.Fatal(r.raw)
	}
	// 授信检查之后路由改指别的机器：首次等待就必须拒绝，不能把新机器当作权威。
	rerouted := &rerouteAfter{Runner: w.laptop, left: 1}
	rerouted.f = func() { w.home.ID = "cccccccccccccccccccccccccccccccc" }
	for ; ; rerouted.left++ { // 在每一次查询路由之后各改指一次
		seen := rerouted.left
		var out bytes.Buffer
		code := Main(t.Context(), Env{Args: []string{"wait", "T1", "--via", "lab-route", "--project", id, "--once"}, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out,
			Getenv: mapEnv(w.laptopEnv), Runner: rerouted, Hostname: "laptop-host", Cwd: w.repo})
		w.home.ID = homeID
		if rerouted.count < seen {
			break
		}
		rerouted.count = 0
		if code != 5 && code != 6 && !(code == 17 && strings.Contains(out.String(), homeID)) || strings.Contains(out.String(), `"authority_core_id": "ccc`) {
			t.Fatal(seen, code, out.String())
		}
	}
	if rerouted.left < 4 {
		t.Fatal("没有覆盖授信检查之后的改指", rerouted.left)
	}
	r := w.here("wait", "T1", "--via", "lab-route", "--project", id, "--once")
	if r.code != 17 || r.out["authority_core_id"] != homeID {
		t.Fatal(r.raw)
	}
	var args []string
	for _, v := range r.out["resume"].([]any) {
		args = append(args, v.(string))
	}
	if text := strings.Join(args, " "); text != "handoff wait T1 --project "+id+" --after 1 --via lab-route --core-id "+homeID {
		t.Fatal(text)
	}
	if r = w.here(append(args[1:], "--max-wait", "1")...); r.code != 17 || r.out["reason"] != "timeout" {
		t.Fatal(r.raw)
	}
	if r = w.here("wait", "T1", "--via", "lab-route", "--project", id, "--core-id", laptopID); r.code != 5 {
		t.Fatal(r.raw)
	}
}

// 核对路由之后、执行读取之前改指到存有同名旧副本的机器，不能接受那边的结果。
func TestRemoteWaitRejectsAnotherCopy(t *testing.T) {
	w, pid := remoteWaitWorld(t)
	w.create("home/t3", "--on", "home", "--project", pid)
	exec, reads := w.laptop.Exec, 0
	id := w.home.ID
	w.laptop.Exec = func(args []string, stdin []byte) (hcrun.Result, error) {
		if strings.Contains(string(stdin), "T1") {
			if reads++; reads == 2 {
				w.home.ID = "cccccccccccccccc"
				defer func() { w.home.ID = id }()
			}
		}
		return exec(args, stdin)
	}
	r := w.wait("--on", "home", "--project", pid, "--stall", "0", "--max-wait", "300")
	w.expect(r, 6, "authority_changed", 1)
	// 由远端在读取台账前拒绝，不依赖发起方事后核对。
	if reads != 2 || r.out["event"] != nil || r.out["detail"] != "waiting on home: that machine is not the requested authority core" {
		t.Fatal(reads, r.raw)
	}
	// 对方不核对身份，或回报了别的身份时，同样不接受。
	w.laptop.Exec = func(args []string, stdin []byte) (hcrun.Result, error) {
		res, err := exec(args, stdin)
		if strings.Contains(string(stdin), "T1") {
			var m map[string]any
			json.Unmarshal(res.Stdout, &m)
			raw, _ := base64.StdEncoding.DecodeString(m["stdout"].(string))
			m["stdout"] = base64.StdEncoding.EncodeToString(bytes.Replace(raw, []byte(id), []byte("cccccccccccccccc"), 1))
			b, _ := json.Marshal(m)
			res.Stdout = b
		}
		return res, err
	}
	if r := w.wait("--on", "home", "--project", pid); r.code != 6 || r.errCode() != "authority_changed" {
		t.Fatal(r.raw)
	}
}

// 远端的报错和日志可能含有对方机器的路径，只带回错误代码。
func TestRemoteErrorsStayQuiet(t *testing.T) {
	const path = "/srv/remote-only/state"
	encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	replies := map[string]struct {
		out  map[string]any
		want string
		code int
	}{
		"业务错误": {map[string]any{"code": 7, "stdout": encode(`{"error":{"code":"project_not_found","message":"not in ` + path + `"}}`)}, "project_not_found", 7},
		"未知代码": {map[string]any{"code": 4, "stdout": encode(`{"error":{"code":"` + path + `","message":"x"}}`)}, "remote_failed", 4},
		"崩溃日志": {map[string]any{"code": 2, "stdout": encode("panic"), "stderr": encode("open " + path)}, "remote_failed", 8},
		"无法启动": {map[string]any{"error": map[string]any{"kind": "spawn_failed", "message": path}}, "remote_not_installed", 8},
		"连接失败": {map[string]any{"error": map[string]any{"kind": "offline", "message": path}}, "remote_unavailable", 8},
	}
	for name, c := range replies {
		for _, stage := range []string{"版本", "首次读取", "等待途中"} {
			w, pid := remoteWaitWorld(t)
			w.create("home/t3", "--on", "home", "--project", pid)
			exec, reads := w.laptop.Exec, 0
			w.laptop.Exec = func(args []string, stdin []byte) (hcrun.Result, error) {
				task := strings.Contains(string(stdin), "T1")
				if task {
					reads++
				}
				if (stage == "版本" && !task) || (stage == "首次读取" && task) || (stage == "等待途中" && reads > 1) {
					b, _ := json.Marshal(c.out)
					return hcrun.Result{Stdout: b}, nil
				}
				return exec(args, stdin)
			}
			r := w.wait("--on", "home", "--project", pid, "--stall", "0", "--max-wait", "600")
			if strings.Contains(r.raw, path) || r.code == 0 || r.code == 17 {
				t.Fatal(name, stage, r.raw)
			}
			if stage == "首次读取" && (r.code != c.code || r.errCode() != c.want) {
				t.Fatal(name, r.raw)
			}
			if stage == "等待途中" && c.code == 8 && r.out["reason"] != "authority_unreachable" {
				t.Fatal(name, r.raw)
			}
		}
	}
}

// 每一种真实结论都能从远端读到。
func TestEveryGenuineRemoteOutcome(t *testing.T) {
	w, pid := remoteWaitWorld(t)
	on := []string{"--on", "home", "--project", pid}
	w.create("home/t3", on...)
	n := 0
	owner := func(kind, extra string) {
		t.Helper()
		n++
		if r := w.as("t1", append([]string{"append", "T1", "--input-file", "-"}, on...), fmt.Sprintf(`{"schema":1,"kind":%q,"event_id":"o%d"%s}`, kind, n, extra)); r.code != 0 {
			t.Fatal(r.raw)
		}
	}
	dev := func(args []string, in string) {
		t.Helper()
		if r := w.run(w.home, w.homeEnv, w.repo, in, args...); r.code != 0 {
			t.Fatal(r.raw)
		}
	}
	report := func(kind string) {
		t.Helper()
		n++
		dev([]string{"append", "T1", "--input-file", "-"}, fmt.Sprintf(`{"schema":1,"kind":%q,"event_id":"d%d"}`, kind, n))
	}
	seq := 1
	check := func(code int, reason string, viewers ...string) {
		t.Helper()
		seq++
		for _, viewer := range append(viewers, "t1") { // 空身份表示只读的旁观者
			r := w.as(viewer, append([]string{"wait", "T1", "--once", "--after", fmt.Sprint(seq - 1)}, on...), "")
			w.expect(r, code, reason, seq)
		}
	}
	owner("sent", `,"message_id":"m1"`)
	check(17, "pending", "")
	report("blocked")
	check(10, "blocked", "")
	report("awaiting_user")
	check(11, "awaiting_user")
	report("result")
	check(0, "result", "")
	owner("sent", `,"message_id":"m2"`)
	check(13, "rework")
	owner("close", "")
	check(0, "closed", "")
	owner("reopen", "")
	check(13, "reopened")
	owner("drop", "")
	check(12, "dropped")
	owner("reopen", "")
	check(13, "reopened")
}

// 接管只改变现在的发起方。历史事件仍按当时的身份判断，本机与跨机结论一致，接管前后也一致。
func TestRecoveryKeepsHistoricalRoles(t *testing.T) {
	type event struct{ terminal, kind string }
	for name, c := range map[string]struct {
		recipient, heir string
		events          []event
		want            []string // 从创建之后开始，每个游标应得的结论
	}{
		"接收方接管，原发起方自报过结果": {"t4", "t4", []event{{"t3", "sent"}, {"t3", "result"}}, []string{"pending", "pending", "pending"}},
		"接收方接管，自己已有结果":    {"t4", "t4", []event{{"t3", "sent"}, {"t4", "result"}}, []string{"result", "result", "pending"}},
		"自派任务由他人接管后重开":    {"t3", "t4", []event{{"t3", "close"}, {"t3", "reopen"}}, []string{"reopened", "reopened", "pending"}},
		"自派任务由他人接管后有结果":   {"t3", "t4", []event{{"t3", "sent"}, {"t3", "result"}}, []string{"result", "result", "pending"}},
		"自派任务再次派发后接管":     {"t3", "t4", []event{{"t3", "sent"}, {"t3", "result"}, {"t3", "sent"}}, []string{"rework", "rework", "rework", "pending"}},
		"第三方接管，双方都写过受阻":   {"t4", "t5", []event{{"t3", "sent"}, {"t4", "started"}, {"t3", "blocked"}}, []string{"blocked", "blocked", "blocked", "pending"}},
		"第三方接管已重开的任务":     {"t4", "t5", []event{{"t4", "result"}, {"t3", "close"}, {"t3", "reopen"}}, []string{"reopened", "reopened", "reopened", "pending"}},
	} {
		t.Run(name, func(t *testing.T) {
			w, pid := remoteWaitWorld(t)
			for i, id := range []string{"t4", "t5"} {
				w.home.Terms[id] = testutil.Term{CreatedMS: int64(4000 + i), PID: peerPID + 1 + int64(i), Status: "working", StatusMS: w.now.UnixMilli()}
			}
			home := func(terminal, in string, args ...string) result {
				t.Helper()
				env := maps.Clone(w.homeEnv)
				env["HC_TERMINAL_ID"] = terminal
				r := w.run(w.home, env, w.repo, in, args...)
				if r.code != 0 && args[0] != "wait" {
					t.Fatal(r.raw)
				}
				return r
			}
			r := home("t3", fmt.Sprintf(`{"schema":1,"kind":"handoff","title":"x","request":"x","recipient":{"terminal":%q},"source_kind":"user_direct","task_id":"T1","event_id":"c1"}`, c.recipient), "create", "--input-file", "-")
			owner, _ := get(home("t3", "", "show", "T1").out, "task", "owner", "id").(string)
			for i, e := range c.events {
				home(e.terminal, fmt.Sprintf(`{"schema":1,"kind":%q,"event_id":"e%d"}`, e.kind, i), "append", "T1", "--input-file", "-")
			}
			last := len(c.events) + 1
			verify := func(stage string, after int) {
				t.Helper()
				for i, reason := range c.want {
					args := []string{"wait", "T1", "--once", "--after", fmt.Sprint(i + 1)}
					local := home("t9", "", args...)
					remote := w.as("t9", append(args, "--on", "home", "--project", pid), "")
					for side, r := range map[string]result{"本机": local, "跨机": remote} {
						if r.out["reason"] != reason || r.out["after"] != float64(after) || local.code != remote.code {
							t.Fatalf("%s %s 游标 %d 应为 %s：%s", stage, side, i+1, reason, r.raw)
						}
					}
				}
			}
			verify("接管前", last)
			old := w.home.Terms["t3"]
			old.State = "finished"
			w.home.Terms["t3"] = old
			in, _ := json.Marshal(ledger.RecoverInput{Schema: 1, EventID: "recover", ExpectedOwner: owner, ExpectedSequence: int64(last), UserConfirmed: true, Reason: "x", SourceKind: "user_direct", SourceRef: "x"})
			if r = home(c.heir, string(in), "recover", "T1", "--input-file", "-"); r.code != 0 {
				t.Fatal(r.raw)
			}
			verify("接管后", last+1)
			// 新的发起方照常重新派发、关闭。
			home(c.heir, `{"schema":1,"kind":"close","event_id":"end"}`, "append", "T1", "--input-file", "-")
			if r := w.as("t9", []string{"wait", "T1", "--once", "--on", "home", "--project", pid}, ""); r.code != 0 || r.out["reason"] != "closed" {
				t.Fatal(r.raw)
			}
		})
	}
}

// 远端回复不属于这次读取，或结论与退出码不符时，不能当作结论，也不能把对方的原文带回。
func TestUnrecognizedRemoteRepliesAreRejected(t *testing.T) {
	const path = "/srv/remote-only/demo"
	set := func(key string, value any) func(map[string]any) {
		return func(m map[string]any) { m[key] = value }
	}
	type change struct {
		code int // -1 表示不改退出码
		edit func(map[string]any)
	}
	cases := map[string]change{
		"错误配成功退出码": {0, func(m map[string]any) {
			clear(m)
			m["error"] = map[string]any{"code": "project_not_found", "message": path}
		}},
		"错误配结论退出码": {10, func(m map[string]any) {
			clear(m)
			m["error"] = map[string]any{"code": "project_not_found", "message": path}
		}},
		"结果配失败退出码":   {8, func(map[string]any) {}},
		"结论配等待退出码":   {17, func(map[string]any) {}},
		"未知结论":       {8, set("reason", "failed: "+path)},
		"未知结论配零":     {0, set("reason", path)},
		"只属于本机的结论":   {14, set("reason", "peer_exited")},
		"格式版本不符":     {-1, set("schema", 2)},
		"别的任务":       {-1, set("task_id", "T2")},
		"别的项目":       {-1, set("project_id", "pother")},
		"缺少参与者":      {-1, set("parties", nil)},
		"缺少接收方":      {-1, set("parties", map[string]any{})},
		"序号倒退":       {-1, set("after", 0)},
		"正常回复附带多余文字": {-1, func(m map[string]any) { m["detail"], m["resume"], m["message_pending"] = path, []string{path}, true }},
	}
	for name, c := range cases {
		for _, later := range []bool{false, true} {
			w, pid := remoteWaitWorld(t)
			w.create("home/t3", "--on", "home", "--project", pid)
			finish := func() {
				in := `{"schema":1,"kind":"result","event_id":"r1"}`
				if r := w.run(w.home, w.homeEnv, w.repo, in, "append", "T1", "--input-file", "-"); r.code != 0 {
					t.Fatal(r.raw)
				}
			}
			if later {
				w.at[40] = finish
			} else {
				finish()
			}
			exec := w.laptop.Exec
			w.laptop.Exec = func(args []string, stdin []byte) (hcrun.Result, error) {
				res, err := exec(args, stdin)
				var m, body map[string]any
				json.Unmarshal(res.Stdout, &m)
				text, _ := m["stdout"].(string)
				raw, _ := base64.StdEncoding.DecodeString(text)
				if json.Unmarshal(raw, &body) != nil || body["reason"] != "result" {
					return res, err
				}
				c.edit(body)
				raw, _ = json.Marshal(body)
				m["stdout"] = base64.StdEncoding.EncodeToString(raw)
				if c.code >= 0 {
					m["code"] = c.code
				}
				res.Stdout, _ = json.Marshal(m)
				return res, err
			}
			r := w.wait("--on", "home", "--project", pid, "--stall", "0", "--max-wait", "600")
			if strings.Contains(r.raw, path) {
				t.Fatal(name, later, "带回了远端内容", r.raw)
			}
			if name == "正常回复附带多余文字" {
				if r.code != 0 || r.out["message_pending"] != nil {
					t.Fatal(name, later, r.raw)
				}
			} else if want := map[bool]string{true: "authority_unreachable"}[later]; r.code != 8 || (later && r.out["reason"] != want) || (!later && r.errCode() != "remote_failed") {
				t.Fatal(name, later, r.raw)
			}
		}
	}
}

// 序号以最近一次成功读取为准，权威机返回较旧的内容时不采用。
func TestRemoteSequenceNeverGoesBack(t *testing.T) {
	w, pid := remoteWaitWorld(t)
	w.create("home/t3", "--on", "home", "--project", pid)
	w.at[40] = func() {
		if r := w.run(w.home, w.homeEnv, w.repo, `{"schema":1,"kind":"started","event_id":"s1"}`, "append", "T1", "--input-file", "-"); r.code != 0 {
			t.Fatal(r.raw)
		}
	}
	exec, reads := w.laptop.Exec, 0
	var first hcrun.Result
	w.laptop.Exec = func(args []string, stdin []byte) (hcrun.Result, error) {
		res, err := exec(args, stdin)
		if strings.Contains(string(stdin), "T1") {
			if reads++; reads == 1 {
				first = res
			} else if w.now.Sub(w.start) > 100*time.Second {
				return first, nil
			}
		}
		return res, err
	}
	w.expect(w.wait("--on", "home", "--project", pid, "--stall", "0", "--max-wait", "600"), 8, "authority_unreachable", 2)
}

func stripWait(t *testing.T, encoded string) string {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(bytes.Replace(raw, []byte(`"task.wait",`), nil, 1))
}
