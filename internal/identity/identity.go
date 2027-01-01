// Package identity 解析协作身份。身份用于协作归属，不是认证。
package identity

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/hcrun"
)

// Actor 是事件与任务的参与者。ID 是唯一比较键；其余字段仅用于展示与跳转核对。
type Actor struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`                 // herdr_terminal | manual
	MachineID   string `json:"machine_id,omitempty"` // herdr-core id，本机与远端视角一致
	Machine     string `json:"machine,omitempty"`    // 展示用名称/路由别名，不参与比较
	Terminal    string `json:"terminal,omitempty"`
	HostSession string `json:"host_session,omitempty"` // terminal 的 created_ms，区分 id 复用
	Name        string `json:"name,omitempty"`
	ProcessID   int64  `json:"process_id,omitempty"` // 区分同一 terminal 中重启后的 agent
	Verified    bool   `json:"verified"`
	VerifiedBy  string `json:"verified_by,omitempty"`
}

const (
	KindTerminal = "herdr_terminal"
	KindManual   = "manual"
)

var (
	terminalRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	coreIDRe   = regexp.MustCompile(`^[A-Za-z0-9]{8,64}$`)
	machineRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	nameRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	idRe       = regexp.MustCompile(`^(hc:[A-Za-z0-9]{8,64}/[A-Za-z0-9][A-Za-z0-9._-]{0,63}@[0-9]{1,20}(~[0-9]{1,20})?|manual:[A-Za-z0-9][A-Za-z0-9._-]{0,63})$`)
)

// TerminalID 由 herdr-core id、terminal 地址与创建时间组成。
// core id 在本机（hc server status）与远端（hc machine ls）视角一致；
// 路由别名不进入身份，created_ms 区分同一 core 上的 terminal id 复用。
func TerminalID(coreID, terminal string, createdMS int64, processID ...int64) string {
	id := fmt.Sprintf("hc:%s/%s@%d", coreID, terminal, createdMS)
	if len(processID) > 0 && processID[0] > 0 {
		id += fmt.Sprintf("~%d", processID[0])
	}
	return id
}

type hcTerminal struct {
	Address    string `json:"address"`
	State      string `json:"state"`
	CreatedMS  int64  `json:"created_ms"`
	Name       string `json:"name"`
	PID        int64  `json:"pid"` // 终端的根进程
	Foreground struct {
		PID int64 `json:"pid"`
	} `json:"foreground"`
}

// Self 读取实际继承的 HC_TERMINAL_ID，用 hc get 验证它是 live terminal，并拒绝能确认来自别处的命令。
func Self(ctx context.Context, runner hcrun.Runner, getenv func(string) string, hostname string) (Actor, error) {
	term := getenv("HC_TERMINAL_ID")
	if term == "" {
		return Actor{}, apperr.New(apperr.ExitIdentity, "identity_missing",
			"HC_TERMINAL_ID is not available, so the inherited Herdr identity cannot be verified (it may be filtered by the parent process); pass --actor <name> for an unverified headless actor")
	}
	if !terminalRe.MatchString(term) {
		return Actor{}, apperr.New(apperr.ExitIdentity, "identity_invalid", "HC_TERMINAL_ID has an unexpected format")
	}
	t, err := hcGet(ctx, runner, term)
	if err != nil {
		return Actor{}, err
	}
	if t.Address != term {
		return Actor{}, apperr.New(apperr.ExitIdentity, "identity_unverified", "hc get returned address %q for %q", t.Address, term)
	}
	if err := checkOrigin(readProcess, os.Getpid(), t.PID, term); err != nil {
		return Actor{}, err
	}
	coreID, coreName, err := localCore(ctx, runner)
	if err != nil {
		return Actor{}, err
	}
	if coreName == "" {
		coreName = hostname
	}
	return Actor{
		ID: TerminalID(coreID, term, t.CreatedMS, t.Foreground.PID), Kind: KindTerminal, MachineID: coreID, Machine: coreName, Terminal: term,
		HostSession: fmt.Sprint(t.CreatedMS), ProcessID: t.Foreground.PID, Name: t.Name, Verified: true, VerifiedBy: "hc get",
	}, nil
}

// ResolveTerminal 把 "t3" 或 "machine/t3" 解析为该 terminal 的协作身份（如交接对象）。
func ResolveTerminal(ctx context.Context, runner hcrun.Runner, addr, hostname string) (Actor, error) {
	machine, term := "", addr
	if i := strings.IndexByte(addr, '/'); i >= 0 {
		machine, term = addr[:i], addr[i+1:]
		if !machineRe.MatchString(machine) {
			return Actor{}, apperr.Invalid("recipient terminal %q has an invalid machine", addr)
		}
	}
	if !terminalRe.MatchString(term) {
		return Actor{}, apperr.Invalid("recipient terminal %q is not a terminal address", addr)
	}
	t, err := hcGet(ctx, runner, addr)
	if err != nil {
		return Actor{}, err
	}
	if bare := t.Address[strings.LastIndexByte(t.Address, '/')+1:]; bare != term {
		return Actor{}, apperr.New(apperr.ExitIdentity, "identity_unverified", "hc get returned address %q for %q", t.Address, addr)
	}
	var coreID string
	if machine == "" {
		coreID, machine, err = localCore(ctx, runner)
		if machine == "" {
			machine = hostname
		}
	} else {
		coreID, err = remoteCore(ctx, runner, machine)
	}
	if err != nil {
		return Actor{}, err
	}
	return Actor{
		ID: TerminalID(coreID, term, t.CreatedMS, t.Foreground.PID), Kind: KindTerminal, MachineID: coreID, Machine: machine, Terminal: term,
		HostSession: fmt.Sprint(t.CreatedMS), ProcessID: t.Foreground.PID, Name: t.Name, Verified: true, VerifiedBy: "hc get",
	}, nil
}

// CoreID 返回当前设备的稳定身份，不依赖临时路由名或终端焦点。
func CoreID(ctx context.Context, runner hcrun.Runner) (string, error) {
	id, _, err := localCore(ctx, runner)
	return id, err
}

// localCore 读取本机 herdr-core 的稳定 id。
func localCore(ctx context.Context, runner hcrun.Runner) (string, string, error) {
	var st struct {
		Core struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"core"`
	}
	if err := hcJSON(ctx, runner, []string{"server", "status", "--json"}, &st); err != nil {
		return "", "", err
	}
	if !coreIDRe.MatchString(st.Core.ID) {
		return "", "", apperr.New(apperr.ExitIdentity, "identity_unverified", "hc server status did not report a core id")
	}
	return st.Core.ID, st.Core.Name, nil
}

// remoteCore 把路由别名（hc machine ls 的 name）映射为该机器的 core id。
func remoteCore(ctx context.Context, runner hcrun.Runner, name string) (string, error) {
	var ls struct {
		Machines []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"machines"`
	}
	if err := hcJSON(ctx, runner, []string{"machine", "ls", "--json"}, &ls); err != nil {
		return "", err
	}
	for _, m := range ls.Machines {
		if m.Name == name {
			if !coreIDRe.MatchString(m.ID) {
				return "", apperr.New(apperr.ExitIdentity, "identity_unverified", "machine %s has no core id", name)
			}
			return m.ID, nil
		}
	}
	return "", apperr.New(apperr.ExitIdentity, "identity_unverified", "machine %s is not in hc machine ls", name)
}

func hcJSON(ctx context.Context, runner hcrun.Runner, args []string, v any) error {
	res, err := runner.Run(ctx, "hc", args, nil)
	if err != nil {
		return apperr.New(apperr.ExitIdentity, "identity_unverified", "cannot run hc: %v", err)
	}
	if res.Code != 0 {
		return apperr.New(apperr.ExitIdentity, "identity_unverified", "hc %s failed (exit %d): %s", strings.Join(args, " "), res.Code, excerpt(res.Stdout, res.Stderr))
	}
	if err := json.Unmarshal(res.Stdout, v); err != nil {
		return apperr.New(apperr.ExitIdentity, "identity_unverified", "hc %s returned invalid JSON: %v", strings.Join(args, " "), err)
	}
	return nil
}

func hcGet(ctx context.Context, runner hcrun.Runner, addr string) (hcTerminal, error) {
	var t hcTerminal
	if err := hcJSON(ctx, runner, []string{"get", addr, "--json"}, &t); err != nil {
		return hcTerminal{}, err
	}
	if t.State != "live" {
		return hcTerminal{}, apperr.New(apperr.ExitIdentity, "identity_unverified", "terminal %s is not live (state %q)", addr, t.State)
	}
	if t.CreatedMS <= 0 || t.Address == "" {
		return hcTerminal{}, apperr.New(apperr.ExitIdentity, "identity_unverified", "hc get did not report address/created_ms for %s", addr)
	}
	return t, nil
}

// Manual 构造显式的 headless 身份：始终 unverified，且不可能与 hc: 身份相等。
func Manual(name string) (Actor, error) {
	if !nameRe.MatchString(name) {
		return Actor{}, apperr.Invalid("--actor must be a bare name matching [A-Za-z0-9._-] (got %q)", name)
	}
	return Actor{ID: "manual:" + name, Kind: KindManual, Name: name, Verified: false}, nil
}

// QueryID 解析只读查询的 --actor：完整 id 原样使用，裸名视为 manual。
func QueryID(v string) (string, error) {
	if strings.Contains(v, ":") {
		if !idRe.MatchString(v) {
			return "", apperr.Invalid("actor id %q is not hc:<terminal>@<created_ms> or manual:<name>", v)
		}
		return v, nil
	}
	a, err := Manual(v)
	return a.ID, err
}

// ValidID 校验已存储/传入的完整 actor id。
func ValidID(v string) bool { return idRe.MatchString(v) }

// Validate 检查转发信封中携带的 actor 是否自洽。
func (a Actor) Validate() error {
	if !idRe.MatchString(a.ID) {
		return apperr.Invalid("actor id %q is invalid", a.ID)
	}
	switch a.Kind {
	case KindTerminal:
		if TerminalID(a.MachineID, a.Terminal, parseInt(a.HostSession), a.ProcessID) != a.ID {
			return apperr.Invalid("terminal actor fields do not match id %q", a.ID)
		}
	case KindManual:
		if a.ID != "manual:"+a.Name || a.Verified {
			return apperr.Invalid("manual actor %q must be unverified and match its name", a.ID)
		}
	default:
		return apperr.Invalid("actor kind %q is invalid", a.Kind)
	}
	return nil
}

func parseInt(s string) int64 {
	var n int64
	if _, err := fmt.Sscan(s, &n); err != nil {
		return -1
	}
	return n
}

func excerpt(parts ...[]byte) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(strings.TrimSpace(string(p)))
		b.WriteByte(' ')
	}
	s := strings.TrimSpace(b.String())
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
