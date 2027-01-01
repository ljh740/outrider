package hr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/ljh740/outrider/internal/hcrun"
)

// terminal 是 hc get 返回的终端现状。
type terminal struct {
	Address    string         `json:"address"`
	State      string         `json:"state"`
	CreatedMS  int64          `json:"created_ms"`
	FinishedMS int64          `json:"finished_ms"`
	PID        int            `json:"pid"` // 终端的根进程
	Keep       bool           `json:"keep"`
	Argv       []string       `json:"argv"`
	Cwd        string         `json:"cwd"`
	Labels     map[string]any `json:"labels"`
	Status     map[string]any `json:"status"`
	Foreground foreground     `json:"foreground"`
}

type foreground struct {
	PID  int      `json:"pid"`
	Name string   `json:"name"`
	Argv []string `json:"argv"`
	Cwd  string   `json:"cwd"`
}

func text(m map[string]any, key string) string { s, _ := m[key].(string); return s }

func (t *terminal) app() string { return text(t.Status, "app") }

// cwd 是终端当前所在的目录。
func (t *terminal) cwd() string {
	if t.Foreground.Cwd != "" {
		return t.Foreground.Cwd
	}
	return t.Cwd
}

// space、tab、pane 是 herdr-app ls 返回的布局。
type space struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Folder  string `json:"folder"`
	Machine any    `json:"machine"`
	Tabs    []*tab `json:"tabs"`
}

func (s *space) remote() bool { return s.Machine != nil && s.Machine != "" && s.Machine != false }

type tab struct {
	ID        string  `json:"id"`
	Title     *string `json:"name"`
	Terminals []pane  `json:"terminals"`
}

func (t *tab) name() string {
	if t.Title == nil {
		return ""
	}
	return *t.Title
}

// pane 保留全部字段，列出时原样输出。
type pane struct {
	Terminal  string
	Status    any
	SubAgents any
	raw       json.RawMessage
}

func (p *pane) UnmarshalJSON(data []byte) error {
	var v struct {
		Terminal  string `json:"terminal"`
		Status    any    `json:"status"`
		SubAgents any    `json:"sub_agents"`
	}
	if err := exact(data, &v); err != nil {
		return err
	}
	*p = pane{v.Terminal, v.Status, v.SubAgents, bytes.Clone(data)}
	return nil
}

func (p pane) MarshalJSON() ([]byte, error) { return p.raw, nil }

// quiet 表示 App 没有报告正在运行的 agent。
func (p *pane) quiet() bool { return empty(p.Status) && empty(p.SubAgents) }

func empty(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case bool:
		return !v
	case float64:
		return v == 0
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

func terminals(t *tab) string {
	var all []string
	for _, p := range t.Terminals {
		all = append(all, p.Terminal)
	}
	return strings.Join(all, ",")
}

// terminalGone 仅代表 hc get 返回结构化的 not_found。
type terminalGone struct{ problem }

func (g terminalGone) Unwrap() error { return g.problem }

var errorKind = regexp.MustCompile(`^[a-z_]{1,48}$`)

// query 执行命令并解析返回的 JSON 对象。只显示结构化错误类别，避免输出命令参数或原始日志。
func query(v any, args ...string) error {
	get := len(args) > 2 && args[0] == "hc" && args[1] == "get"
	label := strings.Join(args[:2], " ")
	if get {
		label = strings.Join(args[:3], " ")
	}
	res, err := hcrun.Exec{Timeout: 10 * time.Second}.Run(context.Background(), args[0], args[1:], nil)
	if errors.Is(err, context.DeadlineExceeded) || err != nil && strings.Contains(err.Error(), "signal: killed") {
		return problemf(textTimeout, label)
	}
	if err != nil {
		return problemf(textCannotRun, label, reason(err))
	}
	out := res.Stdout
	if res.Code != 0 && len(bytes.TrimSpace(res.Stderr)) > 0 {
		out = res.Stderr
	}
	if !json.Valid(out) {
		if res.Code != 0 {
			return problemf(textFailedCode, label, res.Code)
		}
		return problemf(textNotJSON, label)
	}
	var head struct {
		Error json.RawMessage `json:"error"`
	}
	if err := exact(out, &head); err != nil {
		return problemf(textNotJSONObject, label)
	}
	var failed any
	json.Unmarshal(head.Error, &failed)
	if res.Code == 0 && empty(failed) {
		if bytes.Equal(bytes.TrimSpace(out), []byte("null")) || exact(out, v) != nil {
			return problemf(textNotJSONObject, label)
		}
		return nil
	}
	why := textReturnedError
	if res.Code != 0 {
		why = sprintf(textExitCode, res.Code)
	}
	details, _ := failed.(map[string]any)
	kind := text(details, "kind")
	if get && kind == "not_found" {
		return terminalGone{problem(sprintf(textTerminalGone, label, why))}
	}
	if errorKind.MatchString(kind) {
		why += "，" + kind
	}
	return problemf(textFailed, label, why)
}

// reason 取出系统错误本身，不带路径和操作名。
func reason(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno.Error()
	}
	if errors.Is(err, exec.ErrNotFound) {
		return textNoProgram
	}
	return err.Error()
}

func getTerminal(address string) (*terminal, error) {
	t := &terminal{}
	return t, query(t, "hc", "get", address, "--json")
}

func listSpaces() ([]*space, error) {
	var v struct {
		Spaces []*space `json:"spaces"`
	}
	err := query(&v, "herdr-app", "ls")
	return v.Spaces, err
}

func coreID() (string, error) {
	var v struct {
		Core struct {
			ID string `json:"id"`
		} `json:"core"`
	}
	if err := query(&v, "hc", "server", "status", "--json"); err != nil {
		return "", err
	}
	if v.Core.ID == "" {
		return "", problem(textNoCore)
	}
	return v.Core.ID, nil
}

// placed 核对 core 记录的位置与 App 布局一致。
func placed(t *terminal, s *space, b *tab) bool {
	if s.ID == "" || b.ID == "" {
		return false
	}
	inSpace, inTab := text(t.Labels, "herdr.space"), text(t.Labels, "herdr.tab")
	if inSpace != "" && inTab != "" {
		return inSpace == s.ID && inTab == b.ID
	}
	// 老版 core 仅有 where，调用者还须通过唯一终端地址核对。
	return inSpace == "" && inTab == "" && text(t.Labels, "where") == s.Name+" / "+b.name()
}

// place 是一个终端和它在 App 中的位置。
type place struct {
	actor *terminal
	space *space
	tab   *tab
}

// locate 返回终端的实际位置。address 为空时取调用者自己的终端。
func locate(address string) (place, error) {
	if address == "" {
		address = os.Getenv("HC_TERMINAL_ID")
	}
	if address == "" {
		return place{}, problem(textNoTerminal)
	}
	actor, err := getTerminal(address)
	if err != nil {
		return place{}, err
	}
	if actor.State != "live" || actor.CreatedMS == 0 {
		return place{}, problem(textCallerGone)
	}
	if actor.Address != address {
		return place{}, problem(textCallerAddress)
	}
	spaces, err := listSpaces()
	if err != nil {
		return place{}, err
	}
	var found []place
	for _, s := range spaces {
		for _, b := range s.Tabs {
			for _, p := range b.Terminals {
				if p.Terminal == address {
					found = append(found, place{actor, s, b})
				}
			}
		}
	}
	if len(found) != 1 {
		return place{}, problem(textCallerNotMapped)
	}
	if !placed(actor, found[0].space, found[0].tab) {
		return place{}, problem(textCallerMismatch)
	}
	return found[0], nil
}

// caller 是调用者的位置、所在项目和仓库目录。
type caller struct {
	place
	project *project
	folder  string // 保留 worktree 的顶层目录，主仓库仅用于匹配项目
}

func whereAmI(r *registry) (caller, error) {
	p, err := locate("")
	if err != nil {
		return caller{}, err
	}
	if p.space.remote() || strings.Contains(p.actor.Address, "/") {
		return caller{}, problem(textRemoteCaller)
	}
	cwd := p.actor.cwd()
	if cwd == "" || !isDir(cwd) {
		return caller{}, problem(textNoCwd)
	}
	folder := worktree(cwd)
	owner := r.byRoot(mainRepo(folder))
	if !owner.in(p.space.Name) {
		return caller{}, problem(textWrongSpace)
	}
	return caller{p, owner, realPath(folder)}, nil
}
