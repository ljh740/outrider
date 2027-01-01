package askhuman

import (
	"strings"
	"testing"
	"time"
)

func TestQueueRequiresRepeatedFaultAndSingleGrant(t *testing.T) {
	q := newQueue()
	targets := []enrolled{{Terminal: "t3", PID: 33}}
	h := health{Processes: true, Registry: true, Links: []LinkHealth{{Parent: 33, Pane: "t3", State: "missing"}}}
	now := time.Now()
	for i := 0; i < 2; i++ {
		q.update(h, targets, now)
	}
	if len(q.slot) != 0 {
		t.Fatal("短暂断开不应操作终端")
	}
	h.Registry = false
	q.update(h, targets, now)
	h.Registry = true
	for i := 0; i < 3; i++ {
		q.update(h, targets, now)
	}
	if len(q.slot) != 1 || q.allow(9) || !q.allow(33) || q.allow(33) {
		t.Fatal("重复或越权恢复")
	}
	q.update(h, targets, now)
	if len(q.slot) != 0 {
		t.Fatal("未冷却")
	}
	h.Links = append(h.Links, h.Links[0])
	q.update(h, targets, now.Add(time.Hour))
	if len(q.slot) != 0 {
		t.Fatal("重复绑定")
	}
}

func TestRecoveryRejectsBusyChangedOrNonemptyTerminal(t *testing.T) {
	for _, scenario := range []string{"ready", "busy", "replaced", "draft", "changed", "remote", "blocked"} {
		t.Run(scenario, func(t *testing.T) {
			te := hcEnv(t, "claude-code", 4242)
			own, err := te.agentSnapshot()
			if err != nil {
				t.Fatal(err)
			}
			original := te.runner.fn
			typed, entered := false, false
			te.runner.fn = func(c Cmd) (Result, error) {
				if c.Name == "herdr-app" {
					return Result{Stdout: []byte(`{"spaces":[{"id":"s","name":"Demo","tabs":[{"id":"tab","name":"3","terminals":[{"terminal":"t3","app":"claude-code","status":"done"}]}]}]}`)}, nil
				}
				if c.Name != "hc" || len(c.Args) < 2 || c.Args[1] != "t3" {
					return original(c)
				}
				switch c.Args[0] {
				case "get":
					pid := 33
					if scenario == "replaced" {
						pid++
					}
					j := hcTerminalJSON("claude-code", pid)
					j["address"] = "t3"
					j["screen"] = "exact"
					if scenario == "busy" || scenario == "blocked" {
						j["status"] = map[string]any{"app": "claude-code", "state": scenario}
					}
					return jsonResult(j), nil
				case "read":
					text := ""
					if typed {
						text = reconnectCommand
					}
					if scenario == "draft" || typed && scenario == "changed" {
						text += "draft"
					}
					return jsonResult(map[string]any{"text": "──────\n❯ " + text + "\n──────\n", "how": "screen", "complete": true}), nil
				case "keys":
					if c.Args[2] == "enter" {
						entered = true
					} else {
						if strings.ReplaceAll(strings.Join(c.Args[2:], ""), "space", " ") != reconnectCommand {
							t.Fatal("命令异常")
						}
						typed = true
					}
					return Result{}, nil
				}
				return Result{}, errNotFound
			}
			target := enrolled{"t3", 33, 17, "s", "tab"}
			if scenario == "remote" {
				target.Terminal = "remote/t3"
			}
			ok := te.reconnectIdle(target, own)
			if ok != (scenario == "ready") || entered != ok || typed != (ok || scenario == "changed") {
				t.Fatal(scenario, ok, typed, entered)
			}
		})
	}
}
