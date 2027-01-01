package cli

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ljh740/outrider/internal/hcrun"
)

func TestCapabilityRegistry(t *testing.T) {
	all := commandTable()
	got := compiledCapabilities(all)
	if !slices.IsSorted(got) || slices.Contains(got, "_forward") {
		t.Fatal(got)
	}
	for _, entry := range all {
		name := strings.Join(entry.words, ".")
		if name == "wait" {
			name = "task.wait"
		}
		if entry.run != nil && !slices.Contains(got, name) {
			t.Fatal(entry.words)
		}
	}
	for _, id := range []string{"recovery", "handoff", "task.wait"} {
		if !slices.Contains(got, id) {
			t.Fatal(id)
		}
	}
	partial := slices.DeleteFunc(all, func(c command) bool {
		return c.words[0] == "append" || c.words[0] == "recover"
	})
	caps := compiledCapabilities(partial)
	if slices.Contains(caps, "handoff") || slices.Contains(caps, "recovery") {
		t.Fatal(caps)
	}
}

func TestCapabilitiesAcrossVersions(t *testing.T) {
	w := newWorld(t)
	run := func(args ...string) result {
		return w.run(w.laptop, w.laptopEnv, w.repo, "", append([]string{"capabilities"}, args...)...)
	}
	for _, on := range [][]string{nil, {"--on", "home"}} {
		r := run(append(on, "--require", "handoff,task.wait", "--optional", "future")...)
		if r.code != 0 || r.out["state"] != "known" || len(r.out["binary_sha256"].(string)) != 64 || !slices.Equal(r.out["missing_optional"].([]any), []any{"future"}) {
			t.Fatal(r.raw)
		}
	}
	for _, bad := range []string{"", ",", "!", "show,show", "show,*"} {
		if r := run("--require", bad); r.code != 2 {
			t.Fatal(r.raw)
		}
	}
	for _, flags := range [][]string{nil, {"--on", "home"}} {
		if r := run(append(flags, "--require", "mcp.lease.renew,mcp.health.links")...); r.code != 4 || r.errCode() != "capability_conflict" {
			t.Fatal(r.raw)
		}
	}
	remoteResponse := func(payload string) {
		w.laptop.Exec = func(args []string, stdin []byte) (hcrun.Result, error) {
			var req envelope
			if json.Unmarshal(stdin, &req) != nil || !slices.Equal(req.Argv, []string{"--", "version"}) || req.Actor != nil || req.Input != nil {
				t.Fatalf("unexpected request %s", stdin)
			}
			out, _ := json.Marshal(map[string]any{"code": 0, "stdout": base64.StdEncoding.EncodeToString([]byte(payload))})
			return hcrun.Result{Stdout: out}, nil
		}
	}
	remoteResponse(`{"version":"0.1.0","schema_version":1,"input_schema":1}`)
	if r := run("--on", "home", "--optional", "handoff"); r.code != 4 || r.out["state"] != "incompatible" || r.out["capabilities"] != nil {
		t.Fatal(r.raw)
	}
	if r := run("--on", "home", "--require", "handoff"); r.code != 4 || r.errCode() != "capability_conflict" {
		t.Fatal(r.raw)
	}
	remoteResponse(`{"version":"0.0.0+dirty","schema_version":1,"input_schema":1,"forward_protocol":"herdr-handoff-forward/1","capabilities":["handoff","version"]}`)
	if r := run("--on", "home", "--require", "mcp.lease.renew", "--optional", "mcp.health.links"); r.code != 4 || r.errCode() != "capability_conflict" {
		t.Fatal("不能按版本号推断对端支持续租：", r.raw)
	}
	remoteResponse(`{"version":"0.1.0","schema_version":1,"input_schema":2,"forward_protocol":"herdr-handoff-forward/1","capabilities":["handoff"]}`)
	if r := run("--on", "home", "--require", "handoff"); r.code != 4 || r.out["state"] != "incompatible" {
		t.Fatal(r.raw)
	}
	// 协议和能力都要由对端声明，缺少任何一项都按不可用处理。
	for fields, state := range map[string]string{
		`"forward_protocol":"herdr-handoff-forward/1","capabilities":["handoff"]`: "known",
		`"forward_protocol":"herdr-handoff-forward/2","capabilities":["handoff"]`: "incompatible",
		`"capabilities":["handoff"]`:                   "incompatible",
		`"forward_protocol":"herdr-handoff-forward/1"`: "incompatible",
	} {
		remoteResponse(`{"version":"0.5.0","component":"handoff","schema_version":1,"input_schema":1,` + fields + `}`)
		if r := run("--on", "home", "--require", "handoff"); (r.code == 0) != (state == "known") || r.out["state"] != state {
			t.Fatal(r.raw)
		}
	}
	remoteResponse(`{"version":"0.5.0","component":"ask-human","schema_version":1,"input_schema":1,"capabilities":["mcp"]}`)
	if r := run("--on", "home"); r.code != 8 || r.errCode() != "invalid_version" {
		t.Fatal("审批组件不能充当远端台账：", r.raw)
	}
	remoteResponse(`{}`)
	if r := run("--on", "home"); r.code != 8 || r.errCode() != "invalid_version" {
		t.Fatal(r.raw)
	}
	dirEmpty(t, w.laptopState)
	dirEmpty(t, w.remote)
}
