package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/ledger"
	"github.com/ljh740/outrider/internal/testutil"
)

func recoveryFixture(t *testing.T) (*world, ledger.RecoverInput) {
	w := newWorld(t)
	r := w.run(w.laptop, w.laptopEnv, w.repo, createJSON, "create", "--input-file", "-")
	if r.code != 0 {
		t.Fatal(r.raw)
	}
	w.laptop.Terms["t2"] = testutil.Term{CreatedMS: 2000}
	w.laptopEnv["HC_TERMINAL_ID"] = "t2"
	in := ledger.RecoverInput{Schema: 1, EventID: "recover-1", ExpectedOwner: identity.TerminalID(laptopID, "t1", 1000), ExpectedSequence: 1, UserConfirmed: true, Reason: "operator requested recovery", SourceKind: "user_direct", SourceRef: "user-message-1"}
	return w, in
}
func recoverRun(w *world, in ledger.RecoverInput) result {
	b, _ := json.Marshal(in)
	return w.run(w.laptop, w.laptopEnv, w.repo, string(b), "recover", "T1", "--input-file", "-")
}
func TestRecoveryPreservesHistoryAndRequiresSeparateClose(t *testing.T) {
	w, in := recoveryFixture(t)
	w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000, State: "finished"}
	r := recoverRun(w, in)
	if r.code != 0 {
		t.Fatal(r.raw)
	}
	if get(r.out, "receipt", "kind") != "owner_recovered" || get(r.out, "receipt", "status") != "queued" {
		t.Fatal(r.raw)
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "show", "T1")
	if get(r.out, "task", "owner", "terminal") != "t2" {
		t.Fatal(r.raw)
	}
	events := get(r.out, "task", "events").([]any)
	if len(events) != 2 || get(events[0], "actor", "terminal") != "t1" {
		t.Fatal(r.raw)
	}
	body := get(events[1], "body").(string)
	if !strings.Contains(body, `"previous_owner"`) || !strings.Contains(body, `"owner_check"`) {
		t.Fatal(body)
	}
	r = recoverRun(w, in)
	if r.code != 0 || get(r.out, "receipt", "duplicate") != true {
		t.Fatal(r.raw)
	}
	changed := in
	changed.Reason = "different"
	if r = recoverRun(w, changed); r.errCode() != "idempotency_conflict" {
		t.Fatal(r.raw)
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, `{"schema":1,"kind":"close","event_id":"close-1","expected_sequence":2}`, "append", "T1", "--input-file", "-")
	if r.code != 0 || get(r.out, "receipt", "status") != "done" {
		t.Fatal(r.raw)
	}
	r = recoverRun(w, in)
	if r.code != 0 || get(r.out, "receipt", "duplicate") != true {
		t.Fatal(r.raw)
	}
	fresh := in
	fresh.EventID = "recover-2"
	fresh.ExpectedOwner = identity.TerminalID(laptopID, "t2", 2000)
	fresh.ExpectedSequence = 3
	if r = recoverRun(w, fresh); r.code == 0 {
		t.Fatal("closed task recovered")
	}
}
func TestRecoveryRefusalsDoNotMutateTask(t *testing.T) {
	for _, name := range []string{"live", "unknown", "sequence", "owner", "relay", "unconfirmed", "manual", "missing-self", "reserved-event", "remote"} {
		t.Run(name, func(t *testing.T) {
			w, in := recoveryFixture(t)
			w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000, State: "finished"}
			switch name {
			case "live":
				w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000}
			case "unknown":
				w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000, State: "restoring"}
			case "sequence":
				in.ExpectedSequence = 2
			case "owner":
				in.ExpectedOwner = identity.TerminalID(laptopID, "other", 1000)
			case "relay":
				in.SourceKind = "agent_relay"
			case "unconfirmed":
				in.UserConfirmed = false
			case "missing-self":
				delete(w.laptopEnv, "HC_TERMINAL_ID")
			}
			var r result
			switch name {
			case "manual":
				r = w.run(w.laptop, w.laptopEnv, w.repo, "{}", "recover", "T1", "--actor", "admin", "--input-file", "-")
			case "reserved-event":
				r = w.run(w.laptop, w.laptopEnv, w.repo, `{"schema":1,"kind":"owner_recovered"}`, "append", "T1", "--input-file", "-")
			case "remote":
				r = w.run(w.laptop, w.laptopEnv, w.repo, "{}", "recover", "T1", "--on", "home", "--project", "ptest", "--input-file", "-")
			default:
				r = recoverRun(w, in)
			}
			if r.code == 0 {
				t.Fatal("unexpected recovery", r.raw)
			}
			r = w.run(w.laptop, w.laptopEnv, w.repo, "", "show", "T1")
			if get(r.out, "task", "last_sequence") != float64(1) || get(r.out, "task", "owner", "terminal") != "t1" {
				t.Fatal(r.raw)
			}
		})
	}
}
func TestRecoveryAfterTerminalRemoval(t *testing.T) {
	w, in := recoveryFixture(t)
	delete(w.laptop.Terms, "t1")
	if r := recoverRun(w, in); r.code != 0 {
		t.Fatal(r.raw)
	}
}

// endedPID 返回一个刚结束的进程的编号。
func endedPID(t *testing.T) int64 {
	t.Helper()
	c := exec.Command("true")
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	return int64(c.Process.Pid)
}

// restartFixture 在 t1 中以原进程建单，再让本测试进程成为 t1 的前台进程，即同一终端中的 agent 已经重启。
func restartFixture(t *testing.T, old int64) (*world, ledger.RecoverInput) {
	t.Helper()
	w := newWorld(t)
	w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000, PID: old}
	if r := w.run(w.laptop, w.laptopEnv, w.repo, createJSON, "create", "--input-file", "-"); r.code != 0 {
		t.Fatal(r.raw)
	}
	w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000, PID: int64(os.Getpid())}
	return w, ledger.RecoverInput{Schema: 1, EventID: "recover-1", ExpectedOwner: identity.TerminalID(laptopID, "t1", 1000, old), ExpectedSequence: 1, UserConfirmed: true, Reason: "restarted", SourceKind: "user_direct", SourceRef: "user-message-1"}
}

const closeJSON = `{"schema":1,"kind":"close","event_id":"close-1"}`

func TestRecoveryInRestartedTerminal(t *testing.T) {
	old := endedPID(t)
	w, in := restartFixture(t, old)
	r := w.run(w.laptop, w.laptopEnv, w.repo, closeJSON, "append", "T1", "--input-file", "-")
	if r.code != 5 || !strings.Contains(r.raw, "handoff recover") || !strings.Contains(r.raw, "user directly confirms") {
		t.Fatal("拒绝时没有说明下一步", r.raw)
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "outbox", "--self", "--open")
	if len(r.out["tasks"].([]any)) != 0 || len(get(r.out, "other_processes", "tasks").([]any)) != 1 || !strings.Contains(get(r.out, "other_processes", "note").(string), "handoff recover") {
		t.Fatal(r.raw)
	}
	if r = w.run(w.laptop, w.laptopEnv, w.repo, "", "outbox", "--self", "--open", "--human"); !strings.Contains(r.raw, "handoff recover") || !strings.Contains(r.raw, "T1") {
		t.Fatal(r.raw)
	}

	if r = recoverRun(w, in); r.code != 0 || get(r.out, "receipt", "kind") != "owner_recovered" {
		t.Fatal(r.raw)
	}
	if r = recoverRun(w, in); r.code != 0 || get(r.out, "receipt", "duplicate") != true {
		t.Fatal("重试没有返回原回执", r.raw)
	}
	again := in
	again.EventID, again.ExpectedOwner, again.ExpectedSequence = "recover-2", identity.TerminalID(laptopID, "t1", 1000, int64(os.Getpid())), 2
	if r = recoverRun(w, again); r.errCode() != "invalid_state" || !strings.Contains(r.raw, "already owns") {
		t.Fatal(r.raw)
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "show", "T1")
	events := get(r.out, "task", "events").([]any)
	body := get(events[1], "body").(string)
	if len(events) != 2 || get(r.out, "task", "status") != "queued" || get(r.out, "task", "owner", "process_id") != float64(os.Getpid()) ||
		!strings.Contains(body, fmt.Sprintf("owner process %d no longer exists", old)) || !strings.Contains(body, fmt.Sprintf(`"process_id":%d`, old)) {
		t.Fatal(r.raw)
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "outbox", "--self", "--open")
	if len(r.out["tasks"].([]any)) != 1 || r.out["other_processes"] != nil {
		t.Fatal(r.raw)
	}
	if r = w.run(w.laptop, w.laptopEnv, w.repo, closeJSON, "append", "T1", "--input-file", "-"); r.code != 0 || get(r.out, "receipt", "status") != "done" {
		t.Fatal(r.raw)
	}
}

func TestRestartRecoveryRefusals(t *testing.T) {
	living := exec.Command("/bin/sleep", "20")
	if err := living.Start(); err != nil {
		t.Fatal(err)
	}
	defer living.Wait()
	defer living.Process.Kill()
	dead := endedPID(t)
	for name, c := range map[string]struct {
		old    int64
		change func(*world, *ledger.RecoverInput)
		want   string
	}{
		"old process exists": {int64(living.Process.Pid), func(*world, *ledger.RecoverInput) {}, "still exists"},
		"no permission":      {1, func(*world, *ledger.RecoverInput) {}, "still exists"},
		"no process id":      {0, func(*world, *ledger.RecoverInput) {}, "no usable process id"},
		"not the foreground process": {dead, func(w *world, _ *ledger.RecoverInput) {
			w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000, PID: int64(living.Process.Pid)}
		}, "started by the foreground process"},
		"other terminal": {dead, func(w *world, _ *ledger.RecoverInput) {
			w.laptop.Terms["t2"] = testutil.Term{CreatedMS: 2000, PID: int64(os.Getpid())}
			w.laptopEnv["HC_TERMINAL_ID"] = "t2"
		}, "run recover from that terminal"},
		"unconfirmed":  {dead, func(_ *world, in *ledger.RecoverInput) { in.UserConfirmed = false }, "user_confirmed"},
		"no source":    {dead, func(_ *world, in *ledger.RecoverInput) { in.SourceRef = "" }, "source_ref"},
		"old sequence": {dead, func(_ *world, in *ledger.RecoverInput) { in.ExpectedSequence = 2 }, "sequence_conflict"},
		"wrong owner": {dead, func(_ *world, in *ledger.RecoverInput) {
			in.ExpectedOwner = identity.TerminalID(laptopID, "t1", 1000, 1)
		}, "sequence_conflict"},
	} {
		t.Run(name, func(t *testing.T) {
			w, in := restartFixture(t, c.old)
			c.change(w, &in)
			if r := recoverRun(w, in); r.code == 0 || !strings.Contains(r.raw, c.want) {
				t.Fatal(r.raw)
			}
			r := w.run(w.laptop, w.laptopEnv, w.repo, "", "show", "T1")
			if get(r.out, "task", "last_sequence") != float64(1) || get(r.out, "task", "owner", "id") != identity.TerminalID(laptopID, "t1", 1000, c.old) {
				t.Fatal(r.raw)
			}
		})
	}
}

func TestConcurrentRecoveryInRestartedTerminal(t *testing.T) {
	w, in := restartFixture(t, endedPID(t))
	results := make(chan result, 4)
	for i := range cap(results) {
		go func() {
			in := in
			in.EventID = fmt.Sprint("recover-", i)
			results <- recoverRun(w, in)
		}()
	}
	won := 0
	for range cap(results) {
		if r := <-results; r.code == 0 {
			won++
		} else if r.errCode() != "sequence_conflict" {
			t.Error(r.raw)
		}
	}
	if r := w.run(w.laptop, w.laptopEnv, w.repo, "", "show", "T1"); won != 1 || get(r.out, "task", "last_sequence") != float64(2) {
		t.Fatal(won, r.raw)
	}
}

// 接收方重启后仍不能写旧单，只提示下一步。
func TestRestartedRecipientIsTold(t *testing.T) {
	w := newWorld(t)
	w.laptop.Terms["t2"] = testutil.Term{CreatedMS: 2000, PID: endedPID(t)}
	r := w.run(w.laptop, w.laptopEnv, w.repo, strings.Replace(createJSON, "home/t3", "t2", 1), "create", "--input-file", "-")
	if r.code != 0 {
		t.Fatal(r.raw)
	}
	project := get(r.out, "receipt", "project_id").(string)
	w.laptop.Terms["t2"] = testutil.Term{CreatedMS: 2000, PID: int64(os.Getpid())}
	w.laptopEnv["HC_TERMINAL_ID"] = "t2"
	for _, kind := range []string{"started", "blocked", "result"} {
		r = w.run(w.laptop, w.laptopEnv, w.repo, `{"schema":1,"kind":"`+kind+`","body":"x"}`, "append", "T1", "--input-file", "-")
		if r.code != 5 || !strings.Contains(r.raw, "Tell the owner") || strings.Contains(r.raw, "handoff recover") {
			t.Fatal(kind, r.raw)
		}
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "inbox", "--self", "--open")
	if len(r.out["tasks"].([]any)) != 0 || len(get(r.out, "other_processes", "tasks").([]any)) != 1 {
		t.Fatal(r.raw)
	}
	// 终端地址被新会话重用时不算重启，也不列出。
	w.laptop.Terms["t2"] = testutil.Term{CreatedMS: 2001, PID: int64(os.Getpid())}
	if r = w.run(w.laptop, w.laptopEnv, w.repo, "", "inbox", "--self", "--project", project); r.out["other_processes"] != nil {
		t.Fatal(r.raw)
	}
	if r = w.run(w.laptop, w.laptopEnv, w.repo, `{"schema":1,"kind":"result","body":"x"}`, "append", "T1", "--input-file", "-"); r.code != 5 || strings.Contains(r.raw, "another process") {
		t.Fatal(r.raw)
	}
}

// 台账在其他机器时不能接管，提示不能让人去运行 recover。
func TestRestartNoteForRemoteLedger(t *testing.T) {
	w := newWorld(t)
	r := w.run(w.home, w.homeEnv, w.repo, "", "project", "resolve")
	id := get(r.out, "project", "project_id")
	if id == nil {
		t.Fatal(r.raw)
	}
	at := []string{"--on", "home", "--project", id.(string)}
	w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000, PID: endedPID(t)}
	if r = w.run(w.laptop, w.laptopEnv, w.repo, createJSON, append([]string{"create", "--input-file", "-"}, at...)...); r.code != 0 {
		t.Fatal(r.raw)
	}
	w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000, PID: int64(os.Getpid())}
	r = w.run(w.laptop, w.laptopEnv, w.repo, closeJSON, append([]string{"append", "T1", "--input-file", "-"}, at...)...)
	if r.code != 5 || !strings.Contains(r.raw, "cannot be taken over from here") || strings.Contains(r.raw, "handoff recover") {
		t.Fatal(r.raw)
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", append([]string{"outbox", "--self"}, at...)...)
	if !strings.Contains(r.raw, "cannot be taken over from here") {
		t.Fatal(r.raw)
	}
}

// 已经结束的任务仍列出，但不建议接管或联系对方。
func TestClosedTasksOfOtherProcessesHaveNoNextStep(t *testing.T) {
	w := newWorld(t)
	old := endedPID(t)
	w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000, PID: old}
	for _, in := range []string{strings.Replace(createJSON, "home/t3", "t1", 1), closeJSON} {
		args := []string{"create", "--input-file", "-"}
		if in == closeJSON {
			args = []string{"append", "T1", "--input-file", "-"}
		}
		if r := w.run(w.laptop, w.laptopEnv, w.repo, in, args...); r.code != 0 {
			t.Fatal(r.raw)
		}
	}
	w.laptop.Terms["t1"] = testutil.Term{CreatedMS: 1000, PID: int64(os.Getpid())}
	check := func(r result, tasks int) {
		t.Helper()
		other := get(r.out, "other_processes")
		if strings.Contains(r.raw, "handoff recover") || strings.Contains(r.raw, "Tell the owner") || get(other, "note") != nil {
			t.Fatal(r.raw)
		}
		if found, _ := get(other, "tasks").([]any); len(found) != tasks {
			t.Fatal(r.raw)
		}
	}
	for _, box := range []string{"inbox", "outbox"} {
		check(w.run(w.laptop, w.laptopEnv, w.repo, "", box, "--self", "--status", "done"), 1)
		check(w.run(w.laptop, w.laptopEnv, w.repo, "", box, "--self", "--open"), 0)
		r := w.run(w.laptop, w.laptopEnv, w.repo, "", box, "--self", "--human")
		check(r, 0)
		if !strings.Contains(r.raw, "T1") {
			t.Fatal(r.raw)
		}
	}
	for _, kind := range []string{"reopen", "note"} {
		r := w.run(w.laptop, w.laptopEnv, w.repo, `{"schema":1,"kind":"`+kind+`","body":"x"}`, "append", "T1", "--input-file", "-")
		if r.code != 5 {
			t.Fatal(r.raw)
		}
		check(r, 0)
	}
}
