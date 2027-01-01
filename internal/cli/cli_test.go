package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/testutil"
)

const (
	laptopID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	homeID   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type world struct {
	t                   *testing.T
	root, repo          string
	laptop, home        *testutil.Core
	laptopEnv, homeEnv  map[string]string
	laptopState, remote string
	execArgs            [][]string
}

func newWorld(t *testing.T) *world {
	w := &world{t: t, root: t.TempDir()}
	w.repo = filepath.Join(w.root, "repo with space")
	os.MkdirAll(w.repo, 0o755)
	cmd := exec.Command("git", "-C", w.repo, "init", "-q")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	w.laptopState = filepath.Join(w.root, "laptop state")
	w.remote = filepath.Join(w.root, "home state")
	w.home = &testutil.Core{ID: homeID, Name: "home-box", Terms: map[string]testutil.Term{"t3": {Name: "worker", CreatedMS: 3000}}, Fallback: hcrun.Exec{}}
	w.laptop = &testutil.Core{ID: laptopID, Name: "laptop", Terms: map[string]testutil.Term{"t1": {Name: "lead", CreatedMS: 1000}},
		Machines: map[string]*testutil.Core{"home": w.home}, Fallback: hcrun.Exec{}}
	w.laptopEnv = map[string]string{"HOME": w.root, "XDG_STATE_HOME": w.laptopState, "HC_TERMINAL_ID": "t1"}
	w.homeEnv = map[string]string{"HOME": w.root, "XDG_STATE_HOME": w.remote, "HC_TERMINAL_ID": "t3"}
	// 模拟 hc exec --on home：在“远端”环境里运行同一 CLI
	w.laptop.Exec = func(args []string, stdin []byte) (hcrun.Result, error) {
		w.execArgs = append(w.execArgs, args)
		i := indexOf(args, "--")
		remoteArgs := args[i+2:] // 跳过 "--" 与 bin
		var out, errOut bytes.Buffer
		remoteEnv := map[string]string{"HOME": w.root, "XDG_STATE_HOME": w.remote} // 远端 exec 不继承 terminal 身份
		code := Main(context.Background(), Env{Args: remoteArgs, Stdin: bytes.NewReader(stdin), Stdout: &out, Stderr: &errOut,
			Getenv: mapEnv(remoteEnv), Runner: w.home, Hostname: "home-host", Cwd: "/"})
		b, _ := json.Marshal(map[string]any{"code": code, "stdout": base64.StdEncoding.EncodeToString(out.Bytes()),
			"stderr": base64.StdEncoding.EncodeToString(errOut.Bytes()), "timed_out": false})
		return hcrun.Result{Stdout: b}, nil
	}
	return w
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

func mapEnv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

type result struct {
	code int
	out  map[string]any
	raw  string
}

func (w *world) run(core *testutil.Core, env map[string]string, cwd, stdin string, args ...string) result {
	w.t.Helper()
	var out bytes.Buffer
	host := "laptop-host"
	if core == w.home {
		host = "home-host"
	}
	code := Main(context.Background(), Env{Args: args, Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &bytes.Buffer{},
		Getenv: mapEnv(env), Runner: core, Hostname: host, Cwd: cwd})
	r := result{code: code, raw: out.String()}
	json.Unmarshal(out.Bytes(), &r.out)
	return r
}

func (r result) errCode() string {
	e, _ := r.out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func get(v any, path ...string) any {
	for _, p := range path {
		m, _ := v.(map[string]any)
		v = m[p]
	}
	return v
}

func dirEmpty(t *testing.T, dir string) {
	t.Helper()
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		t.Fatalf("%s should not be written, has %d entries", dir, len(entries))
	}
}

const createJSON = `{"schema":1,"kind":"handoff","title":"fix it","request":"quote ' \" ; $(rm -rf /) ` + "`x`" + `","recipient":{"terminal":"home/t3"},"source_kind":"user_direct","task_id":"T1","event_id":"c1"}`

func TestMissingIdentityFailsSafely(t *testing.T) {
	w := newWorld(t)
	delete(w.laptopEnv, "HC_TERMINAL_ID")
	r := w.run(w.laptop, w.laptopEnv, w.repo, createJSON, "create", "--input-file", "-")
	if r.code != 6 || r.errCode() != "identity_missing" {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	dirEmpty(t, w.laptopState)
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "inbox", "--self")
	if r.code != 6 {
		t.Fatalf("inbox --self without identity: %s", r.raw)
	}
	// 只读查询不需要身份
	if r = w.run(w.laptop, w.laptopEnv, w.repo, "", "list"); r.code != 0 {
		t.Fatal(r.raw)
	}
	dirEmpty(t, w.laptopState)
}

func TestVerifiedFlowAcrossIdentities(t *testing.T) {
	w := newWorld(t)
	sd := filepath.Join(w.root, "authority") // 双方共用的权威台账
	r := w.run(w.laptop, w.laptopEnv, w.repo, createJSON, "--state-dir", sd, "create", "--input-file", "-")
	if r.code != 0 {
		t.Fatal(r.raw)
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "--state-dir", sd, "show", "T1")
	owner := get(r.out, "task", "owner", "id")
	recip := get(r.out, "task", "recipient", "id")
	if owner != "hc:"+laptopID+"/t1@1000" || recip != "hc:"+homeID+"/t3@3000" || get(r.out, "task", "owner", "verified") != true {
		t.Fatalf("owner %v recipient %v", owner, recip)
	}
	if !strings.Contains(r.raw, `$(rm -rf /)`) {
		t.Fatal("request text not preserved")
	}
	// 接收方（home 上的 t3）用自己的真实身份追加
	for _, k := range []string{"received", "started", "result"} {
		r = w.run(w.home, w.homeEnv, w.repo, `{"schema":1,"kind":"`+k+`","body":"ok"}`, "--state-dir", sd, "append", "T1", "--input-file", "-")
		if r.code != 0 {
			t.Fatalf("%s: %s", k, r.raw)
		}
	}
	if get(r.out, "receipt", "status") != "in_progress" || get(r.out, "receipt", "needs_review") != true {
		t.Fatalf("result receipt %s", r.raw)
	}
	r = w.run(w.home, w.homeEnv, w.repo, `{"schema":1,"kind":"close"}`, "--state-dir", sd, "append", "T1", "--input-file", "-")
	if r.code != 5 {
		t.Fatalf("recipient close: %s", r.raw)
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "--state-dir", sd, "outbox", "--self", "--open")
	tasks, _ := r.out["tasks"].([]any)
	if len(tasks) != 1 || get(tasks[0], "latest_result", "actor", "id") != recip {
		t.Fatalf("outbox: %s", r.raw)
	}
	r = w.run(w.home, w.homeEnv, w.repo, "", "--state-dir", sd, "inbox", "--self")
	if tasks, _ := r.out["tasks"].([]any); len(tasks) != 1 {
		t.Fatalf("inbox: %s", r.raw)
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "--state-dir", sd, "inbox", "--actor", recip.(string))
	if tasks, _ := r.out["tasks"].([]any); len(tasks) != 1 {
		t.Fatalf("inbox by id: %s", r.raw)
	}
	r = w.run(w.laptop, w.laptopEnv, w.repo, `{"schema":1,"kind":"close","body":"accepted"}`, "--state-dir", sd, "append", "T1", "--input-file", "-")
	if r.code != 0 || get(r.out, "receipt", "status") != "done" {
		t.Fatal(r.raw)
	}
	if r = w.run(w.laptop, w.laptopEnv, w.repo, "", "--state-dir", sd, "list", "--human"); !strings.Contains(r.raw, "done") {
		t.Fatal(r.raw)
	}
}

func TestInputAndUsageErrors(t *testing.T) {
	w := newWorld(t)
	cases := []struct {
		stdin string
		args  []string
		exit  int
		code  string
	}{
		{"", []string{"bogus"}, 2, "usage"},
		{"", []string{"list", "--nope"}, 2, "usage"},
		{"", []string{"show"}, 2, "usage"},
		{"", []string{"list", "--self"}, 2, "usage"},
		{`{"schema":1,"kind":"handoff","x":1}`, []string{"create", "--input-file", "-"}, 2, "invalid_input"},
		{`not json`, []string{"create", "--input-file", "-"}, 2, "invalid_input"},
		{createJSON, []string{"create", "--input-file", "-", "--actor", "hc:" + laptopID + "/t1@1000"}, 2, "invalid_input"},
		{"", []string{"list", "--project", "pnope"}, 7, "project_not_found"},
		{"", []string{"list", "--root", "/"}, 7, "not_git_repo"},
		{"", []string{"inbox", "--self", "--actor", "x"}, 2, "usage"},
		{"", []string{"list", "--limit", "0"}, 2, "usage"},
	}
	for _, c := range cases {
		r := w.run(w.laptop, w.laptopEnv, w.repo, c.stdin, append([]string{"--state-dir", w.laptopState}, c.args...)...)
		if r.code != c.exit || r.errCode() != c.code {
			t.Errorf("%v: exit %d %s", c.args, r.code, r.raw)
		}
	}
	dirEmpty(t, w.laptopState)
	if r := w.run(w.laptop, w.laptopEnv, w.repo, "", "--help"); r.code != 0 || !strings.Contains(r.raw, "outbox") {
		t.Fatal(r.raw)
	}
}

func (w *world) registerRemote() string {
	w.t.Helper()
	r := w.run(w.home, map[string]string{"XDG_STATE_HOME": w.remote}, w.repo, "", "project", "resolve")
	if r.code != 0 {
		w.t.Fatal(r.raw)
	}
	return get(r.out, "project", "project_id").(string)
}

func TestForwardToAuthority(t *testing.T) {
	w := newWorld(t)
	pid := w.registerRemote()
	inDir := filepath.Join(w.root, "in dir;$(x)")
	os.MkdirAll(inDir, 0o755)
	inFile := filepath.Join(inDir, "req 'a'.json")
	os.WriteFile(inFile, []byte(createJSON), 0o644)

	r := w.run(w.laptop, w.laptopEnv, w.repo, "", "--on", "home", "--project", pid, "create", "--input-file", inFile)
	if r.code != 0 {
		t.Fatal(r.raw)
	}
	dirEmpty(t, w.laptopState) // 不写本机副本
	args := w.execArgs[0]
	want := []string{"exec", "--on", "home", "--json", "-i", "--timeout", "60", "--", "handoff", "_forward"}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("hc args %q", args)
	}
	// 远端读取：请求原文、发起者身份完整保留
	r = w.run(w.home, map[string]string{"XDG_STATE_HOME": w.remote}, "/", "", "--project", pid, "show", "T1")
	if !strings.Contains(r.raw, "$(rm -rf /)") || get(r.out, "task", "owner", "id") != "hc:"+laptopID+"/t1@1000" ||
		get(r.out, "task", "owner", "verified_by") != "hc get@laptop-host" || get(r.out, "task", "recipient", "id") != "hc:"+homeID+"/t3@3000" {
		t.Fatalf("remote show: %s", r.raw)
	}
	// 同一请求重试：幂等
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "--on", "home", "--project", pid, "create", "--input-file", inFile)
	if r.code != 0 || get(r.out, "receipt", "duplicate") != true {
		t.Fatal(r.raw)
	}
	// --self 查询经转发
	r = w.run(w.laptop, w.laptopEnv, w.repo, "", "--on", "home", "--project", pid, "outbox", "--self")
	if tasks, _ := r.out["tasks"].([]any); r.code != 0 || len(tasks) != 1 {
		t.Fatal(r.raw)
	}
	// 远端业务错误原样透传退出码
	r = w.run(w.laptop, w.laptopEnv, w.repo, `{"schema":1,"kind":"note"}`, "--on", "home", "--project", pid, "append", "T9", "--input-file", "-")
	if r.code != 3 || r.errCode() != "not_found" {
		t.Fatal(r.raw)
	}
	// 本地路径参数与缺 --project 被拒绝
	for _, args := range [][]string{
		{"--on", "home", "list"},
		{"--on", "home", "--project", pid, "--root", w.repo, "list"},
		{"--on", "home", "--project", pid, "--state-dir", w.laptopState, "list"},
		{"--on", "home", "identity"},
		{"--on", "home;x", "--project", pid, "list"},
	} {
		if r := w.run(w.laptop, w.laptopEnv, w.repo, "", args...); r.code != 2 {
			t.Errorf("%v: %s", args, r.raw)
		}
	}
	dirEmpty(t, w.laptopState)
}

func TestForwardFailuresDoNotWriteLocally(t *testing.T) {
	cases := map[string]struct {
		res  hcrun.Result
		code string
	}{
		"not installed": {hcrun.Result{Code: 1, Stdout: []byte(`{"error":{"kind":"spawn_failed","message":"cannot start handoff"}}`)}, "remote_not_installed"},
		"offline":       {hcrun.Result{Code: 1, Stdout: []byte(`{"error":{"kind":"unreachable","message":"machine offline"}}`)}, "remote_unavailable"},
		"garbage":       {hcrun.Result{Code: 1, Stderr: []byte("boom")}, "remote_unavailable"},
		"timeout":       {hcrun.Result{Stdout: []byte(`{"code":null,"stdout":"","stderr":"","timed_out":true}`)}, "remote_timeout"},
		"non-json":      {hcrun.Result{Stdout: []byte(`{"code":127,"stdout":"` + base64.StdEncoding.EncodeToString([]byte("sh: nope")) + `","stderr":"","timed_out":false}`)}, "remote_failed"},
	}
	for name, c := range cases {
		w := newWorld(t)
		w.laptop.Exec = func([]string, []byte) (hcrun.Result, error) { return c.res, nil }
		r := w.run(w.laptop, w.laptopEnv, w.repo, createJSON, "--on", "home", "--project", "p1", "create", "--input-file", "-")
		if r.code != 8 || r.errCode() != c.code {
			t.Errorf("%s: %d %s", name, r.code, r.raw)
		}
		dirEmpty(t, w.laptopState)
	}
}

func TestServeForwardIsStrict(t *testing.T) {
	w := newWorld(t)
	pid := w.registerRemote()
	env := func(argv []string, extra string) string {
		b, _ := json.Marshal(envelope{Protocol: ForwardProtocol, Argv: argv})
		return string(b) + extra
	}
	cases := map[string]string{
		"trailing":    env([]string{"--project", pid, "list"}, ` {}`),
		"unknown":     `{"protocol":"` + ForwardProtocol + `","argv":["list"],"x":1}`,
		"protocol":    `{"protocol":"v0","argv":["list"]}`,
		"state-dir":   env([]string{"--state-dir", "/tmp", "--project", pid, "list"}, ""),
		"nested on":   env([]string{"--on", "x", "--project", pid, "list"}, ""),
		"human":       env([]string{"--human", "--project", pid, "list"}, ""),
		"no project":  env([]string{"list"}, ""),
		"no identity": env([]string{"--project", pid, "inbox", "--self"}, ""),
		"nested fwd":  env([]string{"_forward"}, ""),
	}
	for name, stdin := range cases {
		r := w.run(w.home, map[string]string{"XDG_STATE_HOME": w.remote}, "/", stdin, "_forward")
		if r.code == 0 {
			t.Errorf("%s accepted: %s", name, r.raw)
		}
	}
	r := w.run(w.home, map[string]string{"XDG_STATE_HOME": w.remote}, "/", env([]string{"--project", pid, "list"}, ""), "_forward")
	if r.code != 0 {
		t.Fatal(r.raw)
	}
	if r := w.run(w.home, map[string]string{"XDG_STATE_HOME": w.remote}, "/", "", "_forward", "--project", pid); r.code != 2 {
		t.Fatal(r.raw)
	}
}
