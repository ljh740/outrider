package askhuman

import (
	"os"
	"strings"
	"testing"
)

func TestRequestsAlwaysUseTelegramWithoutMarker(t *testing.T) {
	te := newTestEnv(t, map[string]string{"ASK_HUMAN_BACKEND": "ntfy"})
	te.runner.fn = func(c Cmd) (Result, error) {
		return jsonResult(map[string]any{"status": "pending", "request_id": "tg_123456789abc"}), nil
	}
	if code := te.main("request", "--title", "测试", "--detail=d", "--ttl", "60"); code != 0 {
		t.Fatalf("exit %d %s", code, te.out)
	}
	c := te.runner.named("docker")[0]
	if strings.Join(c.Args, " ") != "exec -i ask-human-telegram /ask-human request" {
		t.Fatalf("argv %v", c.Args)
	}
	in := string(c.Stdin)
	if !strings.Contains(in, `"title":"测试"`) || !strings.Contains(in, `"ttl":60`) || !strings.Contains(in, `"detail":"d"`) || !strings.Contains(in, `"source":"unknown @ h\n目录：/work"`) {
		t.Fatalf("payload %s", in)
	}
}

func TestInvalidRequestIDNeverContactsBackend(t *testing.T) {
	te := newTestEnv(t, nil)
	for _, id := range []string{"r_123456789abc", "tg_bad"} {
		if code := te.main("wait", id); code != 3 || te.outJSON(t)["status"] != "error" {
			t.Fatalf("%s: %d %s", id, code, te.out)
		}
	}
	if len(te.runner.calls) != 0 {
		t.Fatal("backend contacted")
	}
}

func TestRemovedAndInvalidCommandsFailClosed(t *testing.T) {
	te := newTestEnv(t, nil)
	for _, args := range [][]string{{"init"}, {"telegram-enable"}, {"telegram-disable"}, {}, {"request"}, {"wait"}, {"wait", "tg_123456789abc", "--timeout", "x"},
		{"send", "--target", "a", "--text", "b", "--mode", "now"}, {"request", "--title", "x", "--bogus", "1"}} {
		if code := te.main(args...); code != 3 || te.outJSON(t)["status"] != "error" {
			t.Errorf("%v: exit %d %s", args, code, te.out)
		}
	}
	if len(te.runner.calls) != 0 {
		t.Fatal("backend contacted")
	}
	// argparse 前缀缩写仍可用
	te.runner.fn = func(c Cmd) (Result, error) {
		r := jsonResult(map[string]any{"status": "pending"})
		r.Code = 2
		return r, nil
	}
	if code := te.main("wait", "tg_123456789abc", "--time", "5"); code != 2 || te.runner.calls[0].Args[len(te.runner.calls[0].Args)-1] != "5" {
		t.Fatalf("abbrev: %d", code)
	}
}

func TestWaitPreservesExitCodesAndPayloadOnStdin(t *testing.T) {
	for _, tc := range []struct {
		code   int
		status string
	}{{0, "approved"}, {1, "denied"}, {2, "pending"}, {3, "expired"}, {125, "x"}} {
		te := newTestEnv(t, nil)
		te.runner.fn = func(c Cmd) (Result, error) {
			r := jsonResult(map[string]any{"status": tc.status})
			r.Code = tc.code
			return r, nil
		}
		code := te.main("wait", "tg_123456789abc", "--timeout", "30")
		want := tc.code
		if want > 3 {
			want = 3
		}
		c := te.runner.named("docker")[0]
		if code != want || strings.Contains(strings.Join(c.Args, " "), "tg_123456789abc") || !strings.Contains(string(c.Stdin), "tg_123456789abc") || c.Args[len(c.Args)-1] != "30" {
			t.Fatalf("code %d want %d args %v", code, want, c.Args)
		}
	}
}

func TestDockerErrorIsNotAuthorization(t *testing.T) {
	te := newTestEnv(t, nil)
	te.runner.fn = func(c Cmd) (Result, error) { return Result{Code: 125, Stderr: []byte("private daemon details")}, nil }
	if code := te.main("telegram-health"); code != 3 || strings.Contains(te.out.String()+te.errb.String(), "private daemon details") {
		t.Fatalf("%d %s %s", code, te.out, te.errb)
	}
	if c := te.runner.named("docker")[0]; strings.Join(c.Args, " ") != "exec ask-human-telegram /ask-human health" {
		t.Fatalf("health argv %v", c.Args)
	}
}

func TestHealthReportsReceiverVersionMismatch(t *testing.T) {
	for body, want := range map[string]int{`{"status":"ok","protocol":1}`: 0, `{"status":"ok","protocol":2}`: 3, `{"status":"ok"}`: 3} {
		te := newTestEnv(t, nil)
		te.runner.fn = func(Cmd) (Result, error) { return Result{Stdout: []byte(body)}, nil }
		if code := te.main("telegram-health"); code != want || (want == 3) != strings.Contains(te.out.String(), "版本不一致") {
			t.Fatalf("%s: %d %s", body, code, te.out)
		}
	}
}

func TestLocalTransportUsesBinaryPathsAndReceiverRole(t *testing.T) {
	te := newTestEnv(t, map[string]string{"ASK_HUMAN_RUNTIME": "local", "ASK_HUMAN_LOCAL_BIN": "/test/receiver",
		"ASK_HUMAN_TELEGRAM_CONFIG_DIR": "/test/config", "ASK_HUMAN_DATA": "/test/state"})
	te.runner.fn = func(c Cmd) (Result, error) {
		r := jsonResult(map[string]any{"status": "pending"})
		r.Code = 2
		return r, nil
	}
	if code := te.main("wait", "tg_123456789abc", "--timeout", "30"); code != 2 {
		t.Fatal(code)
	}
	c := te.runner.named("/test/receiver")[0]
	env := strings.Join(c.Env, "\n")
	if strings.Join(c.Args, " ") != "wait 30" || !strings.Contains(env, "ASK_HUMAN_DATA=/test/state") ||
		!strings.Contains(env, "ASK_HUMAN_TOKEN_FILE=/test/config/bot-token") || !strings.Contains(env, "ASK_HUMAN_IDENTITY_FILE=/test/config/identity.json") ||
		!strings.Contains(env, "ASK_HUMAN_ROLE=receiver") {
		t.Fatalf("args %v env %s", c.Args, env)
	}
	// 默认使用统一二进制自身
	delete(te.vars, "ASK_HUMAN_LOCAL_BIN")
	te.main("telegram-health")
	if len(te.runner.named("/self/ask-human")) != 1 {
		t.Fatal("default local binary is not self")
	}
}

func TestRuntimeAndServeFailClosed(t *testing.T) {
	te := newTestEnv(t, map[string]string{"ASK_HUMAN_RUNTIME": "invalid"})
	if code := te.main("telegram-health"); code != 3 || len(te.runner.calls) != 0 {
		t.Fatal("unknown runtime fell back")
	}
	te.vars["ASK_HUMAN_RUNTIME"] = "docker"
	if code := te.main("telegram-serve"); code != 3 {
		t.Fatal("serve without local")
	}
	te.vars["ASK_HUMAN_RUNTIME"] = "local"
	te.runner.fn = func(c Cmd) (Result, error) { return Result{}, errNotFound }
	if code := te.main("telegram-health"); code != 3 || !strings.Contains(te.out.String(), "build.sh local") {
		t.Fatal(te.out.String())
	}
	te.IsTTY = func() bool { return false }
	if code := te.main("telegram-setup"); code != 3 {
		t.Fatal("setup without tty")
	}
}

func TestMessagingSetupNeverOverwrites(t *testing.T) {
	te := newTestEnv(t, nil)
	cfg := te.dir + "/cfg"
	te.vars["ASK_HUMAN_TELEGRAM_CONFIG_DIR"] = cfg
	writeFile(t, cfg+"/api-token", "existing")
	if code := te.main("messaging-setup"); code != 0 {
		t.Fatal(te.out.String())
	}
	if got := readFile(t, cfg+"/api-token"); got != "existing" {
		t.Fatal("overwrote secret")
	}
	if got := readFile(t, cfg+"/bridge-token"); len(got) != 64 {
		t.Fatalf("bridge token %q", got)
	}
	if strings.Contains(te.out.String(), readFile(t, cfg+"/bridge-token")) {
		t.Fatal("printed secret")
	}
}

func TestReadSecretRefusesWhenEchoCannotBeDisabled(t *testing.T) {
	var calls []string
	read := 0
	readLine := func(string) (string, error) { read++; return "123:abc", nil }
	stty := func(fail string) func(args ...string) (string, error) {
		return func(args ...string) (string, error) {
			calls = append(calls, strings.Join(args, " "))
			if args[0] == fail {
				return "", errNotFound
			}
			if args[0] == "-g" {
				return "gfmt1:saved\n", nil
			}
			return "", nil
		}
	}
	for _, f := range []string{"-g", "-echo"} {
		calls, read = nil, 0
		if _, err := ReadSecretWith("p", stty(f), readLine); err == nil || read != 0 || !strings.Contains(err.Error(), "拒绝明文") {
			t.Fatalf("%s: err %v read %d", f, err, read)
		}
	}
	if calls[len(calls)-1] != "gfmt1:saved" {
		t.Fatalf("echo failure must restore saved state: %v", calls)
	}
	calls, read = nil, 0
	if s, err := ReadSecretWith("p", stty("none"), readLine); err != nil || s != "123:abc" || strings.Join(calls, "|") != "-g|-echo|gfmt1:saved" {
		t.Fatalf("%v %v", err, calls)
	}
	// setup 把拒绝原因原样返回，且不写任何凭据
	te := newTestEnv(t, map[string]string{"ASK_HUMAN_TELEGRAM_CONFIG_DIR": t.TempDir() + "/cfg"})
	te.IsTTY = func() bool { return true }
	te.ReadSecret = func(p string) (string, error) { return ReadSecretWith(p, stty("-echo"), readLine) }
	if code := te.main("telegram-setup"); code != 3 || !strings.Contains(te.out.String(), "拒绝明文") {
		t.Fatal(te.out.String())
	}
	if _, err := os.Stat(te.vars["ASK_HUMAN_TELEGRAM_CONFIG_DIR"]); err == nil {
		t.Fatal("setup wrote config after refusing")
	}
}
