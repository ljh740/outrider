package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/ledger"
	"github.com/ljh740/outrider/internal/route"
	"github.com/ljh740/outrider/internal/strictjson"
)

// --via 只认本机授信别名。只有显式选择时才允许建立临时连接。
func via(c context.Context, env *Env, p *parsed, cmd *command) (any, error) {
	for _, k := range []string{"on", "state-dir", "root", "remote-bin", "human"} {
		if p.has(k) {
			return nil, apperr.Usage("--via cannot be combined with --%s", k)
		}
	}
	switch strings.Join(cmd.words, " ") {
	case "version", "capabilities":
	case "show", "list", "inbox", "outbox", "append", "wait":
		if p.vals["project"] == "" {
			return nil, apperr.Usage("--via requires --project for this command")
		}
	default:
		return nil, apperr.Usage("command does not support managed routes")
	}
	a, err := identity.Self(c, env.Runner, env.Getenv, env.Hostname)
	if err != nil {
		return nil, err
	}
	target, err := route.Lookup(env.Getenv, p.vals["via"], p.vals["project"])
	if err != nil {
		return nil, err
	}
	if p.has("core-id") && p.vals["core-id"] != target.CoreID {
		return nil, apperr.Permission("requested core differs from trusted route")
	}
	// 在建连前读完并检查手动输入，避免等待 stdin 期间保留连接。
	if cmd.words[0] == "append" {
		var in ledger.EventInput
		data, err := readInputBytes(env, p, "input-file")
		if err != nil {
			return nil, err
		}
		if err = strictjson.Decode(bytes.NewReader(data), &in); err != nil {
			return nil, err
		}
		if err = in.Validate(); err != nil {
			return nil, err
		}
		env.Stdin = bytes.NewReader(data)
		p.vals["input-file"] = "-"
	}
	c, stop := signal.NotifyContext(c, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	m, err := route.New(env.Runner, env.Getenv, a.MachineID, target.CoreID)
	if err != nil {
		return nil, err
	}
	lease, err := m.Acquire(c, target)
	if err != nil {
		return nil, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(c), 45*time.Second)
		defer cancel()
		if err := lease.Release(cleanup); err != nil {
			// 原请求可能已经生效，保留其回执、退出码，不诱导重发。
			fmt.Fprintf(env.Stderr, "handoff: route cleanup pending: %v; run handoff routes recover %s\n", err, target.CoreID)
		}
	}()
	peer, err := route.Connected(c, env.Runner, lease.Name)
	if err != nil {
		return nil, err
	}
	if peer.ID != target.CoreID {
		return nil, apperr.Permission("route target changed before dispatch")
	}
	p.alias = p.vals["via"]
	delete(p.vals, "via")
	p.vals["on"] = lease.Name
	for i, k := range p.order {
		if k == "via" {
			p.order[i] = "on"
		}
	}
	if cmd.words[0] == "wait" && !p.has("core-id") {
		p.vals["core-id"] = target.CoreID
		p.order = append(p.order, "core-id")
	}
	return dispatch(c, env, p, nil)
}

func cmdRoutes(x *ctx) (any, error) {
	if x.forwarded != nil {
		return nil, apperr.Permission("route recovery is local only")
	}
	a, err := x.selfActor(false)
	if err != nil {
		return nil, err
	}
	if x.p.pos[1] == "list" {
		ids, err := route.Pending(x.env.Getenv, a.MachineID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"local_core_id": a.MachineID, "managed_core_ids": ids}, nil
	}
	m, err := route.New(x.env.Runner, x.env.Getenv, a.MachineID, x.args[0])
	if err != nil {
		return nil, err
	}
	state, err := m.Recover(x)
	if err != nil {
		return nil, err
	}
	return map[string]string{"core_id": x.args[0], "state": state}, nil
}
