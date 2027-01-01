package identity

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/testutil"
)

type recoveryRunner func(context.Context, string, []string, []byte) (hcrun.Result, error)

func (f recoveryRunner) Run(c context.Context, n string, a []string, b []byte) (hcrun.Result, error) {
	return f(c, n, a, b)
}
func TestVerifyEndedFailsClosed(t *testing.T) {
	for _, name := range []string{"transport", "reported-error", "malformed", "missing-list", "hidden", "wrong-core", "live", "finished", "reused", "older", "absent"} {
		t.Run(name, func(t *testing.T) {
			core := &testutil.Core{ID: laptopID, Terms: map[string]testutil.Term{"t1": {CreatedMS: 1000, State: "finished"}}}
			actor := Actor{ID: TerminalID(laptopID, "t1", 1000), Kind: KindTerminal, MachineID: laptopID, Terminal: "t1", HostSession: "1000", Verified: true}
			switch name {
			case "wrong-core":
				core.ID = homeID
			case "live":
				core.Terms["t1"] = testutil.Term{CreatedMS: 1000}
			case "reused":
				core.Terms["t1"] = testutil.Term{CreatedMS: 2000}
			case "older":
				core.Terms["t1"] = testutil.Term{CreatedMS: 500, State: "finished"}
			case "absent":
				delete(core.Terms, "t1")
			}
			runner := recoveryRunner(func(c context.Context, n string, a []string, b []byte) (hcrun.Result, error) {
				if a[0] == "ls" {
					switch name {
					case "transport":
						return hcrun.Result{}, fmt.Errorf("offline")
					case "reported-error":
						return hcrun.Result{Stdout: []byte(`{"terminals":[],"hidden_finished":0,"errors":["core unavailable"]}`)}, nil
					case "malformed":
						return hcrun.Result{Stdout: []byte("{")}, nil
					case "missing-list":
						return hcrun.Result{Stdout: []byte(`{}`)}, nil
					case "hidden":
						return hcrun.Result{Stdout: []byte(`{"terminals":[],"hidden_finished":1}`)}, nil
					}
				}
				return core.Run(c, n, a, b)
			})
			proof, err := VerifyEnded(context.Background(), runner, actor)
			ok := name == "finished" || name == "reused" || name == "absent"
			if (err == nil) != ok || (ok && proof == "") {
				t.Fatalf("proof=%s err=%v", proof, err)
			}
		})
	}
}

// 同一终端中的 agent 重启后，只有全部条件都确认时才算原进程已经结束。
func TestVerifyRestarted(t *testing.T) {
	const self, shell, agent, old = 90, 80, 70, 60
	type setup struct {
		owner, requester Actor
		core             *testutil.Core
		parents          map[int]int
		gone             func(int) (bool, error)
		self             int
	}
	actor := func(pid int64) Actor {
		return Actor{ID: TerminalID(laptopID, "t1", 1000, pid), Kind: KindTerminal, MachineID: laptopID, Terminal: "t1", HostSession: "1000", ProcessID: pid, Verified: true}
	}
	for name, c := range map[string]struct {
		change func(*setup)
		want   string // 空表示允许
	}{
		"restarted":       {func(s *setup) {}, ""},
		"run by agent":    {func(s *setup) { s.self = agent }, ""},
		"no owner pid":    {func(s *setup) { s.owner = actor(0) }, "no usable process id"},
		"huge owner pid":  {func(s *setup) { s.owner = actor(1<<32 + old) }, "no usable process id"},
		"no new pid":      {func(s *setup) { s.requester = actor(0) }, "cannot be told apart"},
		"same pid":        {func(s *setup) { s.requester = s.owner }, "cannot be told apart"},
		"unverified":      {func(s *setup) { s.owner.Verified = false }, "not verified"},
		"other core":      {func(s *setup) { s.core.ID = homeID }, "on this authority"},
		"old exists":      {func(s *setup) { s.gone = func(int) (bool, error) { return false, nil } }, "Do not end that process"},
		"check fails":     {func(s *setup) { s.gone = func(int) (bool, error) { return false, fmt.Errorf("denied") } }, "cannot check"},
		"orphan command":  {func(s *setup) { s.parents[shell] = 1 }, "started by the foreground process"},
		"unreadable":      {func(s *setup) { delete(s.parents, shell) }, "started by the foreground process"},
		"process loop":    {func(s *setup) { s.parents[shell] = self }, "started by the foreground process"},
		"restarted again": {func(s *setup) { s.core.Terms["t1"] = testutil.Term{CreatedMS: 1000, PID: 71} }, "changed while checking"},
		"address reused":  {func(s *setup) { s.core.Terms["t1"] = testutil.Term{CreatedMS: 2000, PID: agent} }, "changed while checking"},
		"terminal ended":  {func(s *setup) { s.core.Terms["t1"] = testutil.Term{CreatedMS: 1000, PID: agent, State: "finished"} }, "not live"},
		"terminal absent": {func(s *setup) { delete(s.core.Terms, "t1") }, "hc get"},
	} {
		t.Run(name, func(t *testing.T) {
			s := setup{owner: actor(old), requester: actor(agent), self: self,
				core:    &testutil.Core{ID: laptopID, Terms: map[string]testutil.Term{"t1": {CreatedMS: 1000, PID: agent}}},
				parents: map[int]int{self: shell, shell: agent, agent: 50, 50: 1},
				gone:    func(pid int) (bool, error) { return pid == old, nil }}
			c.change(&s)
			read := func(pid int) (int, []string, bool) { p, ok := s.parents[pid]; return p, nil, ok }
			proof, err := verifyRestarted(t.Context(), s.core, s.owner, s.requester, s.self, read, s.gone)
			if c.want == "" {
				if err != nil || !strings.Contains(proof, "owner process 60 no longer exists") || !strings.Contains(proof, "foreground process 70") {
					t.Fatal(proof, err)
				}
			} else if err == nil || proof != "" || !strings.Contains(err.Error(), c.want) {
				t.Fatal(proof, err)
			}
		})
	}
}

func TestProcessGone(t *testing.T) {
	c := exec.Command("/bin/sleep", "20")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if gone, err := processGone(c.Process.Pid); gone || err != nil {
		t.Fatal(gone, err)
	}
	c.Process.Kill()
	c.Wait()
	if gone, err := processGone(c.Process.Pid); !gone || err != nil {
		t.Fatal(gone, err)
	}
	if gone, err := processGone(1); gone || err != nil { // 普通用户对它没有权限
		t.Fatal(gone, err)
	}
}
