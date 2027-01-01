package askhuman

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/ljh740/outrider/internal/bridgeledger"
	"github.com/ljh740/outrider/internal/testkit"
)

type call struct {
	Cmd
}

// fakeRunner 按程序名返回预设结果，记录全部调用。
type fakeRunner struct {
	mu    sync.Mutex
	calls []Cmd
	fn    func(c Cmd) (Result, error)
}

func (f *fakeRunner) run(_ context.Context, c Cmd) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if f.fn == nil {
		return Result{}, errors.New("unexpected call " + c.Name)
	}
	r, err := f.fn(c)
	name := filepath.Base(c.Name)
	if len(c.Args) > 0 {
		name += " " + c.Args[0]
	}
	if err == nil && r.Code == 0 && json.Valid(r.Stdout) && (name == "hc get" || name == "herdr-app ls") {
		if err := testkit.Herdr(name, json.RawMessage(r.Stdout)); err != nil {
			panic(err)
		}
	}
	return r, err
}

func (f *fakeRunner) named(name string) []Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Cmd
	for _, c := range f.calls {
		if c.Name == name {
			out = append(out, c)
		}
	}
	return out
}

type fakeLedger struct {
	mu      sync.Mutex
	fail    map[string]bool // phase -> 失败
	records []string        // "phase:message"
}

func (l *fakeLedger) Record(_ context.Context, a bridgeledger.Agent, m bridgeledger.Message, phase string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail[phase] {
		return errors.New("ledger down")
	}
	if a.Session == "" || a.Cwd == "" || m.ID == "" {
		return errors.New("missing binding")
	}
	l.records = append(l.records, phase+":"+m.ID)
	return nil
}

func (l *fakeLedger) got() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.records...)
}

type testEnv struct {
	*Env
	vars   map[string]string
	runner *fakeRunner
	ledger *fakeLedger
	out    *bytes.Buffer
	errb   *bytes.Buffer
	dir    string
}

func newTestEnv(t *testing.T, vars map[string]string) *testEnv {
	t.Helper()
	dir := t.TempDir()
	if vars == nil {
		vars = map[string]string{}
	}
	if _, ok := vars["HOME"]; !ok {
		vars["HOME"] = dir // 绝不读取真实 ~/.config
	}
	if _, ok := vars["HANDOFF_STATE_DIR"]; !ok {
		vars["HANDOFF_STATE_DIR"] = filepath.Join(dir, "handoff-state")
	}
	te := &testEnv{vars: vars, runner: &fakeRunner{}, ledger: &fakeLedger{fail: map[string]bool{}}, out: &bytes.Buffer{}, errb: &bytes.Buffer{}, dir: dir}
	te.Env = &Env{
		Stdin: strings.NewReader(""), Stdout: te.out, Stderr: te.errb,
		Getenv: func(k string) string { return te.vars[k] },
		Environ: func() []string {
			var out []string
			for k, v := range te.vars {
				out = append(out, k+"="+v)
			}
			return out
		},
		Run: te.runner.run, Hostname: "h", Cwd: "/work", Exe: "/self/ask-human",
		Ancestors: func() map[int]bool { return map[int]bool{1: true, 77: true, 4242: true} },
		Ledger:    te.ledger,
		Spawn:     func(Cmd) (int, error) { return 0, errors.New("unexpected spawn") },
	}
	return te
}

func (te *testEnv) main(args ...string) int {
	te.out.Reset()
	te.Args = args
	return te.Main()
}

func (te *testEnv) outJSON(t *testing.T) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(te.out.Bytes()), &v); err != nil {
		t.Fatalf("stdout not JSON: %q", te.out.String())
	}
	return v
}

func jsonResult(v any) Result {
	b, _ := json.Marshal(v)
	return Result{Stdout: b}
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var agentNameRe = regexpMust(`^[a-z][a-z0-9_-]{0,31}$`)

func regexpMust(p string) *regexp.Regexp { return regexp.MustCompile(p) }
