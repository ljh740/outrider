package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/ledger"
	"github.com/ljh740/outrider/internal/strictjson"
)

// ForwardProtocol 标识 --on 转发信封版本。
const ForwardProtocol = "herdr-handoff-forward/1"

// envelope 经 hc exec -i 的 stdin 传给权威机：argv 为数组，不经过 shell；
// 本机文件内容随信封传递，本机路径不会被当作远端路径。
type envelope struct {
	Protocol      string          `json:"protocol"`
	Argv          []string        `json:"argv"`
	Input         *string         `json:"input"`
	Actor         *identity.Actor `json:"actor"`
	Recipient     *identity.Actor `json:"recipient"`
	OriginMachine string          `json:"origin_machine"`
}

// maxEnvelope 限制信封大小。输入最多 1 MiB，作为字符串放进信封时，每个字节最多转义成 6 个。
const maxEnvelope = 8 << 20

// 远端不接受的参数：都与发起机的本地路径或再次转发有关。
var notForwardable = map[string]bool{"on": true, "state-dir": true, "root": true, "input-file": true, "remote-bin": true, "timeout": true, "human": true}

func forward(c context.Context, env *Env, p *parsed, cmd *command) (any, error) {
	machine := p.vals["on"]
	if !machineRe.MatchString(machine) {
		return nil, apperr.Usage("--on %q is not a machine name", machine)
	}
	name := strings.Join(cmd.words, " ")
	switch name {
	case "recover", "identity", "project resolve", "routes list", "routes recover":
		return nil, apperr.Usage("%s describes this machine and cannot run with --on", name)
	}
	for _, f := range []string{"state-dir", "root"} {
		if p.has(f) {
			return nil, apperr.Usage("--%s is a local path and cannot be used with --on", f)
		}
	}
	if p.bools["human"] {
		return nil, apperr.Usage("--human cannot be combined with --on; forwarded output is always JSON")
	}
	if strings.Contains(cmd.flags, "project") && !p.has("project") {
		return nil, apperr.Usage("--on requires --project <id>; local directories are not resolved on another machine")
	}
	timeout := 60
	if v, ok := p.vals["timeout"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 600 {
			return nil, apperr.Usage("--timeout must be 1..600 seconds")
		}
		timeout = n
	}
	bin := "handoff"
	if v, ok := p.vals["remote-bin"]; ok {
		if v == "" || strings.ContainsAny(v, "\x00\n") {
			return nil, apperr.Usage("--remote-bin is invalid")
		}
		bin = v
	}

	x := &ctx{Context: c, env: env, p: p}
	env2 := envelope{Protocol: ForwardProtocol, OriginMachine: env.Hostname}
	drop := map[string]bool{"on": true, "input-file": true, "remote-bin": true, "timeout": true}
	switch name {
	case "create", "append":
		data, err := readInputBytes(env, p, "input-file")
		if err != nil {
			return nil, err
		}
		s := string(data)
		env2.Input = &s
		actor, err := x.selfActor(true)
		if err != nil {
			return nil, err
		}
		env2.Actor = &actor
		drop["actor"] = true

		if name == "create" {
			var in ledger.CreateInput
			if err := strictjson.Decode(bytes.NewReader(data), &in); err != nil {
				return nil, err
			}
			if err := in.Validate(); err != nil {
				return nil, err
			}
			if in.Recipient.Terminal != "" { // terminal 地址按发起机视角解析
				r, err := identity.ResolveTerminal(c, env.Runner, in.Recipient.Terminal, env.Hostname)
				if err != nil {
					return nil, err
				}
				env2.Recipient = &r
			}
		}
	}
	if p.bools["self"] {
		actor, err := x.selfActor(false)
		if err != nil {
			return nil, err
		}
		env2.Actor = &actor
	}
	env2.Argv = p.argv(drop)
	return executeEnvelope(c, env, machine, bin, timeout, env2)
}

func executeEnvelope(c context.Context, env *Env, machine, bin string, timeout int, env2 envelope) (any, error) {
	payload, err := json.Marshal(env2)
	if err != nil {
		return nil, err
	}
	args := []string{"exec", "--on", machine, "--json", "-i", "--timeout", strconv.Itoa(timeout), "--", bin, "_forward"}
	res, err := env.Runner.Run(c, "hc", args, payload)
	if err != nil {
		return nil, remoteErr("remote_unavailable", "cannot run hc: %v", err)
	}
	return decodeExec(machine, bin, res.Stdout, res.Stderr, res.Code)
}

func remoteErr(code, format string, args ...any) error {
	return apperr.New(apperr.ExitRemote, code, format, args...)
}

type execResult struct {
	Code     *int   `json:"code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	TimedOut bool   `json:"timed_out"`
	Error    *struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
	} `json:"error"`
}

// decodeExec 区分：hc 自身失败（离线、未安装）/ 远端超时 / 远端 CLI 的 JSON 结果。
// 任何失败都不会回退到写本机副本。
func decodeExec(machine, bin string, stdout, stderr []byte, code int) (any, error) {
	var r execResult
	if err := json.Unmarshal(stdout, &r); err != nil {
		return nil, remoteErr("remote_unavailable", "hc exec --on %s failed (exit %d): %s", machine, code, clip(stdout, stderr))
	}
	if r.Error != nil {
		if r.Error.Kind == "spawn_failed" {
			return nil, remoteErr("remote_not_installed", "%s cannot be started on %s: %s (install it there or pass --remote-bin <absolute path>)", bin, machine, r.Error.Message)
		}
		return nil, remoteErr("remote_unavailable", "hc exec --on %s: %s: %s", machine, r.Error.Kind, r.Error.Message)
	}
	if r.TimedOut {
		return nil, remoteErr("remote_timeout", "%s on %s timed out; the request may or may not have been applied — retry with the same event_id/task_id", bin, machine)
	}
	if r.Code == nil {
		return nil, remoteErr("remote_unavailable", "hc exec --on %s returned no exit code", machine)
	}
	out, err1 := base64.StdEncoding.DecodeString(r.Stdout)
	errOut, _ := base64.StdEncoding.DecodeString(r.Stderr)
	var probe map[string]json.RawMessage
	if err1 != nil || json.Unmarshal(out, &probe) != nil {
		return nil, remoteErr("remote_failed", "%s on %s exited %d without JSON output: %s", bin, machine, *r.Code, clip(out, errOut))
	}
	return rawOutput{data: out, code: *r.Code}, nil
}

func clip(parts ...[]byte) string {
	s := strings.TrimSpace(string(bytes.Join(parts, []byte(" "))))
	if len(s) > 500 {
		s = s[:500] + "…"
	}
	return s
}

// serveForward 是权威机入口：只从 stdin 读取信封，参数按数组解析。
func serveForward(c context.Context, env *Env) (any, error) {
	var e envelope
	if err := strictjson.DecodeLimit(env.Stdin, &e, maxEnvelope); err != nil {
		return nil, err
	}
	if e.Protocol != ForwardProtocol {
		return nil, apperr.Invalid("unsupported forward protocol %q (this side speaks %s)", e.Protocol, ForwardProtocol)
	}
	for _, a := range []*identity.Actor{e.Actor, e.Recipient} {
		if a == nil {
			continue
		}
		if err := a.Validate(); err != nil {
			return nil, err
		}
	}
	if e.Actor != nil && e.Actor.Verified {
		// 身份由发起机验证；权威机无法再次核验，只作为协作归属。
		e.Actor.VerifiedBy = "hc get@" + e.OriginMachine
	}
	p, err := parseArgs(e.Argv)
	if err != nil {
		return nil, err
	}
	for _, name := range p.order {
		if notForwardable[name] {
			return nil, apperr.Usage("--%s cannot be forwarded", name)
		}
	}
	return dispatch(c, env, p, &e)
}
