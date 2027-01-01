package cli

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/buildinfo"
	"github.com/ljh740/outrider/internal/ledger"
)

type versionInfo struct {
	buildinfo.Info
	ledger.Versions
	Protocol     string   `json:"forward_protocol,omitempty"`
	Capabilities []string `json:"capabilities"`
}

// 从已注册的命令导出能力。不把可执行程序的存在当成授权。
func compiledCapabilities(table []command) []string {
	seen := map[string]bool{}
	for _, cmd := range table {
		if cmd.run == nil || strings.HasPrefix(cmd.words[0], "_") {
			continue
		}
		seen[strings.Join(cmd.words, ".")] = true
	}
	if seen["create"] && seen["append"] && seen["show"] {
		seen["handoff"] = true
	}
	if seen["wait"] { // ask-human 的 wait 是等待审批，能力名须能区分
		delete(seen, "wait")
		seen["task.wait"] = true
	}
	if seen["recover"] {
		seen["recovery"] = true
	}
	caps := make([]string, 0, len(seen))
	for name := range seen {
		caps = append(caps, name)
	}
	slices.Sort(caps)
	return caps
}

func currentVersion() (versionInfo, error) {
	info, err := buildinfo.Fingerprint()
	if err != nil {
		return versionInfo{}, err
	}
	// handoff 只报告自身编译进来的命令，不能代替独立的审批组件声明能力。
	caps := compiledCapabilities(commandTable())
	return versionInfo{Info: info, Versions: ledger.CompiledVersions(), Protocol: ForwardProtocol, Capabilities: caps}, nil
}

func cmdVersion(*ctx) (any, error) { return currentVersion() }

var capabilityID = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

func capabilityFlags(p *parsed) (required, optional []string, err error) {
	seen := map[string]bool{}
	for _, flag := range []string{"require", "optional"} {
		if !p.has(flag) {
			continue
		}
		for _, name := range strings.Split(p.vals[flag], ",") {
			if !capabilityID.MatchString(name) || seen[name] {
				return nil, nil, apperr.Usage("invalid or repeated capability %q", name)
			}
			seen[name] = true
			if flag == "require" {
				required = append(required, name)
			} else {
				optional = append(optional, name)
			}
		}
	}
	return
}

// probeVersion 先查询对端的 version，只用本机规则判定兼容性，不靠发送命令试错。
func probeVersion(x *ctx) (versionInfo, error) {
	if !x.p.has("on") {
		return currentVersion()
	}
	p := &parsed{pos: []string{"version"}, vals: map[string]string{}}
	for _, k := range []string{"on", "timeout", "remote-bin"} {
		if x.p.has(k) {
			p.order = append(p.order, k)
			p.vals[k] = x.p.vals[k]
		}
	}
	v, err := forward(x, x.env, p, &command{words: p.pos})
	if err != nil {
		return versionInfo{}, err
	}
	raw, ok := v.(rawOutput)
	var info versionInfo
	if !ok || raw.code != 0 || json.Unmarshal(raw.data, &info) != nil || info.Version == "" || (info.Component != "" && info.Component != "handoff") || info.Schema < 1 || info.Input < 1 {
		return info, remoteErr("invalid_version", "remote version request failed or returned an invalid report")
	}
	for _, s := range info.Capabilities {
		if !capabilityID.MatchString(s) {
			return info, remoteErr("invalid_version", "invalid remote capability")
		}
	}
	return info, nil
}

func (v versionInfo) state() string {
	if v.Schema != ledger.SchemaVersion || v.Input != ledger.InputSchema || v.Protocol != ForwardProtocol || v.Capabilities == nil {
		return "incompatible"
	}
	return "known"
}

func cmdCapabilities(x *ctx) (any, error) {
	if x.p.has("on") && (x.p.has("state-dir") || x.p.has("human")) {
		return nil, apperr.Usage("remote capabilities do not accept --state-dir or --human")
	}
	required, optional, err := capabilityFlags(x.p)
	if err != nil {
		return nil, err
	}
	v, err := probeVersion(x)
	if err != nil {
		return nil, err
	}
	state := v.state()
	unavailable := func(names []string) []string {
		out := []string{}
		for _, name := range names {
			if state != "known" || !slices.Contains(v.Capabilities, name) {
				out = append(out, name)
			}
		}
		return out
	}
	blocked, degraded := unavailable(required), unavailable(optional)
	report := struct {
		versionInfo
		State    string        `json:"state"`
		Missing  []string      `json:"missing_required"`
		Degraded []string      `json:"missing_optional"`
		Error    *apperr.Error `json:"error,omitempty"`
	}{versionInfo: v, State: state, Missing: blocked, Degraded: degraded}
	if len(blocked) != 0 || state == "incompatible" {
		report.Error = apperr.New(apperr.ExitConflict, "capability_conflict", "protocol incompatible or required capabilities unconfirmed")
		b, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return nil, err
		}
		return rawOutput{data: append(b, '\n'), code: report.Error.Exit}, nil
	}
	return report, nil
}
