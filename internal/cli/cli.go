// Package cli 实现 handoff 命令行。所有输出为 JSON（--human 可选），错误为 {"error":{...}}。
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/identity"
	"github.com/ljh740/outrider/internal/ledger"
	"github.com/ljh740/outrider/internal/project"
	"github.com/ljh740/outrider/internal/strictjson"
)

// Env 是一次调用的全部外部依赖，测试可完全替换。
type Env struct {
	Args     []string
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Getenv   func(string) string
	Runner   hcrun.Runner
	Hostname string
	Cwd      string
	Now      func() time.Time
	After    func(time.Duration) <-chan time.Time // 等待用的计时器，默认 time.After
}

type command struct {
	words []string
	flags string // 允许的参数，空格分隔
	nargs int    // 额外位置参数个数
	run   func(*ctx) (any, error)
}

func commandTable() []command {
	return []command{
		{[]string{"version"}, "", 0, cmdVersion},
		{[]string{"capabilities"}, "require optional", 0, cmdCapabilities},
		{[]string{"routes", "list"}, "", 0, cmdRoutes},
		{[]string{"routes", "recover"}, "", 1, cmdRoutes},
		{[]string{"identity"}, "terminal actor", 0, cmdIdentity},
		{[]string{"project", "resolve"}, "root", 0, cmdProjectResolve},
		{[]string{"project", "list"}, "", 0, cmdProjectList},
		{[]string{"create"}, "project root input-file actor", 0, cmdCreate},
		{[]string{"recover"}, "project root input-file", 1, cmdRecover},
		{[]string{"append"}, "project root input-file actor", 1, cmdAppend},
		{[]string{"show"}, "project root", 1, cmdShow},
		{[]string{"wait"}, waitFlags, 1, cmdWait},
		{[]string{"list"}, "project root open status limit", 0, cmdList},
		{[]string{"inbox"}, "project root open status limit self actor", 0, cmdInbox},
		{[]string{"outbox"}, "project root open status limit self actor", 0, cmdOutbox},
		{[]string{"_forward"}, "", 0, nil}, // 远端入口，见 forward.go
	}
}

// 所有命令都接受的参数。
const globalFlags = "state-dir on via human json remote-bin timeout"

type ctx struct {
	context.Context
	env   *Env
	p     *parsed
	store *ledger.Store
	args  []string // 命令名之后的位置参数
	// 转发模式下由信封提供
	forwarded *envelope
}

// Main 运行 CLI 并返回退出码。
func Main(c context.Context, env Env) int {
	out, err := run(c, &env)
	if err != nil {
		e := apperr.From(err)
		writeJSON(env.Stdout, map[string]any{"error": e})
		return e.Exit
	}
	if raw, ok := out.(rawOutput); ok {
		env.Stdout.Write(raw.data)
		return raw.code
	}
	if humanOut, ok := out.(humanText); ok {
		io.WriteString(env.Stdout, string(humanOut))
		return 0
	}
	writeJSON(env.Stdout, out)
	return 0
}

func writeJSON(w io.Writer, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(w, "{\"error\":{\"code\":\"internal\",\"message\":%q}}\n", err.Error())
		return
	}
	w.Write(buf.Bytes())
}

type rawOutput struct {
	data []byte
	code int
}

type humanText string

func run(c context.Context, env *Env) (any, error) {
	if len(env.Args) == 1 && env.Args[0] == "--version" {
		return currentVersion()
	}
	for i, a := range env.Args {
		if a == "--" {
			break
		}
		if a == "--help" || a == "-h" || (i == 0 && a == "help") {
			return humanText(helpText), nil
		}
	}
	p, err := parseArgs(env.Args)
	if err != nil {
		return nil, err
	}
	return dispatch(c, env, p, nil)
}

func findCommand(pos []string) (*command, []string, error) {
	commands := commandTable()
	for i := range commands {
		cmd := &commands[i]
		if len(pos) < len(cmd.words) {
			continue
		}
		match := true
		for j, w := range cmd.words {
			if pos[j] != w {
				match = false
				break
			}
		}
		if match {
			rest := pos[len(cmd.words):]
			if len(rest) != cmd.nargs {
				return nil, nil, apperr.Usage("%s takes %d argument(s), got %d", strings.Join(cmd.words, " "), cmd.nargs, len(rest))
			}
			return cmd, rest, nil
		}
	}
	if len(pos) == 0 {
		return nil, nil, apperr.Usage("missing command; run `handoff --help` for usage")
	}
	return nil, nil, apperr.Usage("unknown command %q", strings.Join(pos, " "))
}

func dispatch(c context.Context, env *Env, p *parsed, fwd *envelope) (any, error) {
	cmd, rest, err := findCommand(p.pos)
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	for _, f := range strings.Fields(cmd.flags + " " + globalFlags) {
		allowed[f] = true
	}
	for _, name := range p.order {
		if !allowed[name] {
			return nil, apperr.Usage("--%s is not valid for %s", name, strings.Join(cmd.words, " "))
		}
	}
	if cmd.words[0] == "_forward" {
		if fwd != nil || len(p.order) > 0 {
			return nil, apperr.Usage("_forward takes no options and cannot be nested")
		}
		return serveForward(c, env)
	}
	if p.has("via") {
		if fwd != nil {
			return nil, apperr.Usage("--via cannot be forwarded")
		}
		return via(c, env, p, cmd)
	}
	if p.has("on") && cmd.words[0] != "capabilities" {
		if fwd != nil {
			return nil, apperr.Usage("--on cannot be forwarded again")
		}
		if cmd.words[0] == "wait" {
			return waitRemote(c, env, p, rest[0])
		}
		return forward(c, env, p, cmd)
	}
	if !p.has("on") && (p.has("remote-bin") || p.has("timeout")) {
		return nil, apperr.Usage("--remote-bin/--timeout only apply with --on")
	}
	root, err := stateRoot(env, p)
	if err != nil {
		return nil, err
	}
	x := &ctx{Context: c, env: env, p: p, args: rest, forwarded: fwd,
		store: &ledger.Store{Root: root, Hostname: env.Hostname, Now: env.Now}}
	return cmd.run(x)
}

func stateRoot(env *Env, p *parsed) (string, error) {
	if v, ok := p.vals["state-dir"]; ok {
		if v == "" {
			return "", apperr.Usage("--state-dir is empty")
		}
		return filepath.Abs(v)
	}
	return ledger.DefaultRoot(env.Getenv)
}

// ---- 项目与身份 ----

// resolveProject：--project 只接受已注册项目；否则按 --root/cwd 的 Git common dir 解析。
// register=true 时把项目写入注册表（仅写操作与 project resolve）。
func (x *ctx) resolveProject(register bool) (project.Project, error) {
	if id, ok := x.p.vals["project"]; ok {
		if x.p.has("root") {
			return project.Project{}, apperr.Usage("use either --project or --root")
		}
		rec, err := x.store.Lookup(x, id)
		return rec.Project, err
	}
	if x.forwarded != nil {
		return project.Project{}, apperr.Usage("forwarded requests must name --project")
	}
	dir := x.env.Cwd
	if r, ok := x.p.vals["root"]; ok {
		dir = r
	}
	pr, err := project.Resolve(x, x.env.Runner, dir)
	if err != nil {
		return project.Project{}, err
	}
	if register {
		if _, err := x.store.Register(x, pr); err != nil {
			return project.Project{}, err
		}
	}
	return pr, nil
}

// writer 打开可写台账。
func (x *ctx) writer() (*ledger.Ledger, error) {
	pr, err := x.resolveProject(true)
	if err != nil {
		return nil, err
	}
	return x.store.OpenLedger(x, pr.ID, false)
}

// reader 只读打开台账；台账尚不存在时返回 nil（视为空）。
func (x *ctx) reader() (*ledger.Ledger, string, error) {
	pr, err := x.resolveProject(false)
	if err != nil {
		return nil, "", err
	}
	l, err := x.store.OpenLedger(x, pr.ID, true)
	if errors.Is(err, ledger.ErrNoLedger) {
		return nil, pr.ID, nil
	}
	return l, pr.ID, err
}

// selfActor 返回调用者身份：转发信封 > 显式 --actor（manual, unverified）> HC_TERMINAL_ID + hc get。
func (x *ctx) selfActor(allowManual bool) (identity.Actor, error) {
	if x.forwarded != nil {
		if x.forwarded.Actor == nil {
			return identity.Actor{}, apperr.New(apperr.ExitIdentity, "identity_missing", "forwarded request carried no actor identity")
		}
		return *x.forwarded.Actor, nil
	}
	if name, ok := x.p.vals["actor"]; ok && allowManual {
		return identity.Manual(name)
	}
	return identity.Self(x, x.env.Runner, x.env.Getenv, x.env.Hostname)
}

func cmdIdentity(x *ctx) (any, error) {
	if t, ok := x.p.vals["terminal"]; ok {
		a, err := identity.ResolveTerminal(x, x.env.Runner, t, x.env.Hostname)
		return map[string]any{"actor": a}, err
	}
	a, err := x.selfActor(true)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"actor": a}
	if !a.Verified {
		out["note"] = "explicit --actor is unverified and cannot be used for terminal control"
	}
	return out, nil
}

func cmdProjectResolve(x *ctx) (any, error) {
	pr, err := x.resolveProject(false)
	if err != nil {
		return nil, err
	}
	rec, err := x.store.Register(x, pr)
	if err != nil {
		return nil, err
	}
	return map[string]any{"project": rec, "ledger": x.store.LedgerPath(pr.ID)}, nil
}

func cmdProjectList(x *ctx) (any, error) {
	ps, err := x.store.Projects(x)
	if err != nil {
		return nil, err
	}
	if x.p.bools["human"] {
		return humanProjects(ps), nil
	}
	return map[string]any{"state_dir": x.store.Root, "projects": ps}, nil
}

// ---- 输入 ----

var machineRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// readInput 读取 --input-file（"-" 为 stdin）；转发模式下来自信封。
func (x *ctx) readInput(v any) error {
	if x.forwarded != nil {
		if x.forwarded.Input == nil {
			return apperr.Usage("forwarded request carried no input")
		}
		return strictjson.Decode(strings.NewReader(*x.forwarded.Input), v)
	}
	data, err := readInputBytes(x.env, x.p, "input-file")
	if err != nil {
		return err
	}
	return strictjson.Decode(bytes.NewReader(data), v)
}

func readInputBytes(env *Env, p *parsed, flag string) ([]byte, error) {
	path, ok := p.vals[flag]
	if !ok {
		return nil, apperr.Usage("--%s is required (use - for stdin)", flag)
	}
	var r io.Reader
	if path == "-" {
		r = env.Stdin
	} else {
		f, err := os.Open(resolvePath(env, path))
		if err != nil {
			return nil, apperr.Invalid("cannot open %s: %v", path, err)
		}
		defer f.Close()
		r = f
	}
	// 多读一个字节，超长内容由后面的解析明确拒绝，不会被悄悄截断。
	data, err := io.ReadAll(io.LimitReader(r, strictjson.MaxInput+1))
	if err != nil {
		return nil, apperr.Invalid("cannot read input: %v", err)
	}
	return data, nil
}

func resolvePath(env *Env, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(env.Cwd, p)
}

// ---- 任务命令 ----

// resolveRecipient：terminal 地址经 hc 解析为带 machine 的身份；id 原样使用但标记 unverified。
func (x *ctx) resolveRecipient(in ledger.RecipientInput) (identity.Actor, error) {
	if x.forwarded != nil && x.forwarded.Recipient != nil {
		if in.Terminal == "" {
			return identity.Actor{}, apperr.Invalid("forwarded recipient without recipient.terminal")
		}
		return *x.forwarded.Recipient, nil
	}
	if in.Terminal != "" {
		if x.forwarded != nil {
			return identity.Actor{}, apperr.Invalid("forwarded recipient.terminal was not resolved at origin")
		}
		return identity.ResolveTerminal(x, x.env.Runner, in.Terminal, x.env.Hostname)
	}
	if !identity.ValidID(in.ID) {
		return identity.Actor{}, apperr.Invalid("recipient.id %q is not hc:<core_id>/<terminal>@<created_ms> or manual:<name>", in.ID)
	}
	kind := identity.KindManual
	if strings.HasPrefix(in.ID, "hc:") {
		kind = identity.KindTerminal
	}
	return identity.Actor{ID: in.ID, Kind: kind, Verified: false}, nil
}

func cmdCreate(x *ctx) (any, error) {
	var in ledger.CreateInput
	if err := x.readInput(&in); err != nil {
		return nil, err
	}
	if err := in.Validate(); err != nil {
		return nil, err
	}
	owner, err := x.selfActor(true)
	if err != nil {
		return nil, err
	}
	recipient, err := x.resolveRecipient(in.Recipient)
	if err != nil {
		return nil, err
	}
	l, err := x.writer()
	if err != nil {
		return nil, err
	}
	defer l.Close()
	r, err := l.Create(x, owner, recipient, in)
	if err != nil {
		return nil, err
	}
	return map[string]any{"receipt": r}, nil
}

func cmdAppend(x *ctx) (any, error) {
	var in ledger.EventInput
	if err := x.readInput(&in); err != nil {
		return nil, err
	}
	if err := in.Validate(); err != nil {
		return nil, err
	}
	actor, err := x.selfActor(true)
	if err != nil {
		return nil, err
	}
	l, err := x.writer()
	if err != nil {
		return nil, err
	}
	defer l.Close()
	r, err := l.Append(x, x.args[0], actor, in)
	if err != nil {
		return nil, x.explainDenied(l, x.args[0], actor, err)
	}
	return map[string]any{"receipt": r}, nil
}

func cmdShow(x *ctx) (any, error) {
	l, _, err := x.reader()
	if err != nil {
		return nil, err
	}
	if l == nil {
		return nil, apperr.NotFound("task %s not found (project ledger is empty)", x.args[0])
	}
	defer l.Close()
	t, err := l.Show(x, x.args[0])
	if err != nil {
		return nil, err
	}
	if x.p.bools["human"] {
		return humanShow(t), nil
	}
	return map[string]any{"task": t}, nil
}

func (x *ctx) filter() (ledger.Filter, error) {
	f := ledger.Filter{OpenOnly: x.p.bools["open"], Status: x.p.vals["status"]}
	if f.Status != "" {
		valid := map[string]bool{"done": true, "dropped": true}
		if !ledger.IsOpen(f.Status) && !valid[f.Status] {
			return f, apperr.Usage("--status must be queued|in_progress|blocked|awaiting_user|done|dropped")
		}
	}
	if v, ok := x.p.vals["limit"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 10000 {
			return f, apperr.Usage("--limit must be 1..10000")
		}
		f.Limit = n
	}
	return f, nil
}

func (x *ctx) listWith(f ledger.Filter, extra map[string]any) (any, error) {
	l, pid, err := x.reader()
	if err != nil {
		return nil, err
	}
	out := map[string]any{"project_id": pid}
	tasks := []ledger.Task{}
	if l != nil {
		defer l.Close()
		if tasks, err = l.List(x, f); err != nil {
			return nil, err
		}
		if x.p.bools["self"] {
			role := "recipient"
			if f.OwnerID != "" {
				role = "owner"
			}
			if err = x.addOtherProcesses(l, f, role, out); err != nil {
				return nil, err
			}
		}
	}
	if x.p.bools["human"] {
		text := humanList(tasks)
		if other, ok := out["other_processes"].(map[string]any); ok {
			note, open := other["note"].(string)
			if !open {
				note = "Closed tasks of other processes of this terminal:"
			}
			text += "\n" + humanText(note) + "\n" + humanList(other["tasks"].([]ledger.Task))
		}
		return text, nil
	}
	out["tasks"] = tasks
	for k, v := range extra {
		out[k] = v
	}
	return out, nil
}

func cmdList(x *ctx) (any, error) {
	f, err := x.filter()
	if err != nil {
		return nil, err
	}
	return x.listWith(f, nil)
}

// queryActor：--self 用真实身份；--actor 接受完整 id（只读查询）或裸名。
func (x *ctx) queryActor() (string, error) {
	self, named := x.p.bools["self"], x.p.has("actor")
	if self == named {
		return "", apperr.Usage("use exactly one of --self or --actor <id>")
	}
	if self {
		a, err := x.selfActor(false)
		return a.ID, err
	}
	return identity.QueryID(x.p.vals["actor"])
}

func cmdInbox(x *ctx) (any, error) {
	f, err := x.filter()
	if err != nil {
		return nil, err
	}
	if f.RecipientID, err = x.queryActor(); err != nil {
		return nil, err
	}
	return x.listWith(f, map[string]any{"actor_id": f.RecipientID, "box": "inbox"})
}

// outbox 先按 owner 筛任务，再附带全部参与者的最近事件与 result。
func cmdOutbox(x *ctx) (any, error) {
	f, err := x.filter()
	if err != nil {
		return nil, err
	}
	if f.OwnerID, err = x.queryActor(); err != nil {
		return nil, err
	}
	return x.listWith(f, map[string]any{"actor_id": f.OwnerID, "box": "outbox"})
}
