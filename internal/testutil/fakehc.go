// Package testutil 提供测试用的假 hc，不触碰真实 herdr-core。
package testutil

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/testkit"
)

// Secret 是合成的正文标记。测试用它检查正文有没有泄漏，不会与临时目录等正常内容重合。
const Secret = "SYNTHETIC-BODY-7c1e" // gitleaks:allow

// Term 是假 core 中的 terminal。
type Term struct {
	Name      string
	CreatedMS int64
	State     string
	PID       int64  // 客户端进程，0 时不上报
	Status    string // 客户端状态，空表示不上报
	StatusMS  int64
	Turn      int64
}

// Core 模拟一台机器上的 herdr-core。
type Core struct {
	ID       string
	Name     string
	Terms    map[string]Term
	Machines map[string]*Core // hc machine ls 中的别名 → 远端 core
	// Exec 处理 hc exec（可为 nil）
	Exec func(args []string, stdin []byte) (hcrun.Result, error)
	// Fallback 处理 hc 以外的程序（例如 git）
	Fallback hcrun.Runner
}

func jsonResult(kind string, v any) (hcrun.Result, error) {
	if err := testkit.Herdr(kind, v); err != nil {
		return hcrun.Result{}, err
	}
	b, err := json.Marshal(v)
	return hcrun.Result{Stdout: b}, err
}

func notFound(addr string) hcrun.Result {
	return hcrun.Result{Code: 1, Stdout: []byte(fmt.Sprintf(`{"error":{"kind":"not_found","message":"no terminal %s"}}`, addr))}
}

func (c *Core) Run(ctx context.Context, name string, args []string, stdin []byte) (hcrun.Result, error) {
	if name != "hc" {
		if c.Fallback == nil {
			return hcrun.Result{}, fmt.Errorf("unexpected program %s", name)
		}
		return c.Fallback.Run(ctx, name, args, stdin)
	}
	switch {
	case len(args) >= 2 && args[0] == "get":
		addr := args[1]
		core, local := c, addr
		if i := strings.IndexByte(addr, '/'); i >= 0 {
			core = c.Machines[addr[:i]]
			local = addr[i+1:]
			if core == nil {
				return notFound(addr), nil
			}
		}
		t, ok := core.Terms[local]
		if !ok {
			return notFound(addr), nil
		}
		state := t.State
		if state == "" {
			state = "live"
		}
		v := map[string]any{"address": addr, "state": state, "created_ms": t.CreatedMS, "name": t.Name, "status_ms": t.StatusMS, "turn": t.Turn}
		if t.PID > 0 {
			v["foreground"] = map[string]any{"pid": t.PID}
		}
		if t.Status != "" {
			v["status"] = map[string]any{"app": "codex", "state": t.Status, "msg": Secret}
		}
		return jsonResult("hc get", v)
	case len(args) >= 1 && args[0] == "ls":
		terms := []map[string]any{}
		for addr := range c.Terms {
			terms = append(terms, map[string]any{"address": addr})
		}
		return jsonResult("hc ls", map[string]any{"terminals": terms, "hidden_finished": 0})
	case len(args) >= 2 && args[0] == "server" && args[1] == "status":
		return jsonResult("hc server status", map[string]any{"core": map[string]any{"id": c.ID, "name": c.Name}})
	case len(args) >= 2 && args[0] == "machine" && args[1] == "ls":
		ms := []map[string]any{}
		for alias, m := range c.Machines {
			ms = append(ms, map[string]any{"name": alias, "id": m.ID, "state": "connected"})
		}
		return jsonResult("hc machine ls", map[string]any{"machines": ms})
	case len(args) >= 1 && args[0] == "exec":
		if c.Exec == nil {
			return hcrun.Result{}, fmt.Errorf("hc exec not configured")
		}
		return c.Exec(args, stdin)
	}
	return hcrun.Result{Code: 2, Stdout: []byte(`{"error":{"kind":"usage","message":"fake hc"}}`)}, nil
}
