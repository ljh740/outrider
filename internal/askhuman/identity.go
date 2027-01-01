package askhuman

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var hcKinds = map[string]string{"claude-code": "claude", "claude": "claude", "codex": "codex", "devin": "devin"}

var agentKinds = map[string]bool{"claude": true, "codex": true, "devin": true}

var addressRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Source 是审批来源与消息注册使用的身份快照。
type Source struct {
	Agent         string
	Host          string
	Cwd           string
	Herdr         *string
	HerdrWarning  string
	Workspace     string
	Tab           string
	AgentKind     string
	AgentName     *string
	AgentNameSet  bool // 核实位置后总写入 agent_name，没有名称时为 null
	AgentSession  map[string]any
	HerdrLocation string
}

func (s Source) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	n := 0
	add := func(k string, v any) {
		if n > 0 {
			b.WriteByte(',')
		}
		n++
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		b.Write(marshal(v))
	}
	add("agent", s.Agent)
	add("host", s.Host)
	add("cwd", s.Cwd)
	add("herdr", s.Herdr)
	if s.HerdrWarning != "" {
		add("herdr_warning", s.HerdrWarning)
	}
	if s.Workspace != "" {
		add("workspace", s.Workspace)
		add("tab", s.Tab)
	}
	if s.AgentKind != "" {
		add("agent_kind", s.AgentKind)
	}
	if s.AgentNameSet {
		add("agent_name", s.AgentName)
	}
	if s.AgentSession != nil {
		add("agent_session", s.AgentSession)
	}
	if s.HerdrLocation != "" {
		add("herdr_location", s.HerdrLocation)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// marshal 输出不转义 HTML 与非 ASCII 字符的 JSON。
func marshal(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return []byte(`null`)
	}
	return bytes.TrimRight(b.Bytes(), "\n")
}

func strp(s string) *string { return &s }

func (e *Env) detectAgent() string {
	if e.Getenv("CLAUDECODE") != "" {
		return "claude-code"
	}
	for _, kv := range e.Environ() {
		if strings.HasPrefix(kv, "CODEX_") {
			return "codex"
		}
	}
	return "unknown"
}

// hcMode 判断是否在 herdr-core/App 终端中运行。
func (e *Env) hcMode() bool { return e.Getenv("HC_TERMINAL_ID") != "" }

func (e *Env) queryJSON(name string, args []string, timeout time.Duration) (map[string]any, error) {
	res, err := e.Run(context.Background(), Cmd{Name: name, Args: args, Timeout: timeout})
	if err != nil {
		return nil, err
	}
	if res.Code != 0 {
		return nil, errors.New("query failed")
	}
	var v map[string]any
	dec := json.NewDecoder(bytes.NewReader(res.Stdout))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil || v == nil {
		return nil, errors.New("invalid response")
	}
	return v, nil
}

func (e *Env) hcQuery(args ...string) (map[string]any, error) {
	return e.queryJSON("hc", append(args, "--json"), 3*time.Second)
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func intOf(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

// hcTerm 是经核验的 herdr-core 终端。
type hcTerm struct {
	WorkspaceID, TabID, Pane, Workspace, Tab, Kind, State, Cwd string
	Name                                                       *string
	Session                                                    map[string]any
}

// hcTerminal 读取 core 终端并确认其前台程序正是本进程的祖先，UI 焦点或继承变量都不能冒充。
func (e *Env) hcTerminal(address string) (hcTerm, error) {
	if !addressRe.MatchString(address) {
		return hcTerm{}, errors.New("终端地址无效")
	}
	t, err := e.hcQuery("get", address)
	if err != nil {
		return hcTerm{}, err
	}
	fg := obj(t["foreground"])
	created, ok := intOf(t["created_ms"])
	if str(t["address"]) != address || str(t["state"]) != "live" || !ok || created == 0 {
		return hcTerm{}, errors.New("终端状态不一致")
	}
	pid, ok := intOf(fg["pid"])
	if !ok || !e.Ancestors()[int(pid)] {
		return hcTerm{}, errors.New("终端前台程序不是当前进程的调用方")
	}
	labels, status := obj(t["labels"]), obj(t["status"])
	where := strings.SplitN(str(labels["where"]), " / ", 2)
	out := hcTerm{WorkspaceID: or(str(labels["herdr.space"]), "none"), TabID: or(str(labels["herdr.tab"]), "none"),
		Pane: address, Workspace: or(where[0], "工作区名称不可用"), Tab: "Tab 名称不可用",
		State: or(str(status["state"]), "unknown"), Cwd: str(fg["cwd"]),
		Session: map[string]any{"kind": "id", "value": fmt.Sprintf("hc-%s-%d-%d", address, created, pid)}}
	if len(where) == 2 && where[1] != "" {
		out.Tab = where[1]
	}
	app := str(status["app"])
	out.Kind = or(hcKinds[app], or(app, or(str(fg["name"]), "unknown")))
	if agentKinds[out.Kind] && !isClient(fg, out.Kind) {
		return hcTerm{}, errors.New("终端前台程序尚未切换到客户端")
	}
	if n := str(t["name"]); n != "" {
		out.Name = &n
	}
	if out.WorkspaceID == "none" && out.TabID == "none" {
		if data, err := e.queryJSON("herdr-app", []string{"ls"}, 2*time.Second); err == nil {
			if sid, tid := appLocation(data, address, out.Workspace+" / "+out.Tab); sid != "" {
				out.WorkspaceID, out.TabID = sid, tid
			}
		}
	}
	return out, nil
}

// isClient 核对前台程序就是客户端。启动时 Core 可能先更新状态，前台程序仍是同为祖先的外层 shell。
// 文件名可能是版本号，因此也看 argv[0]。只有 node 才看它运行的脚本，shell 包装脚本不算客户端。
func isClient(fg map[string]any, kind string) bool {
	names := []any{fg["name"]}
	argv, _ := fg["argv"].([]any)
	n := 1
	if str(fg["name"]) == "node" {
		n = 2
	}
	for _, v := range append(names, argv[:min(len(argv), n)]...) {
		if hcKinds[strings.TrimSuffix(filepath.Base(str(v)), ".exe")] == kind {
			return true
		}
	}
	return false
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// 旧版 core 只有可读位置。仅补全展示信息，不用 App 焦点推断身份。
func appLocation(data map[string]any, address, where string) (string, string) {
	spaces, _ := data["spaces"].([]any)
	var sid, tid string
	matches := 0
	for _, v := range spaces {
		space := obj(v)
		if str(space["machine"]) != "" {
			continue
		}
		tabs, _ := space["tabs"].([]any)
		for _, t := range tabs {
			tab := obj(t)
			terms, _ := tab["terminals"].([]any)
			for _, p := range terms {
				if str(obj(p)["terminal"]) != address {
					continue
				}
				matches++
				if where == str(space["name"])+" / "+str(tab["name"]) {
					sid, tid = str(space["id"]), str(tab["id"])
				}
			}
		}
	}
	if matches != 1 || sid == "" || tid == "" {
		return "", ""
	}
	return sid, tid
}

func (e *Env) hcIdentity(src Source) Source {
	address := e.Getenv("HC_TERMINAL_ID")
	src.Herdr = strp("-/-/" + address)
	if e.Getenv("HC_TERMINAL_SOCKET") == "" {
		src.HerdrWarning = "herdr-core 上下文不完整，位置未核实"
		return src
	}
	t, err := e.hcTerminal(address)
	if err != nil {
		src.HerdrWarning = "herdr-core 终端身份未核实，仅保留继承的终端地址"
		return src
	}
	if src.Agent == "unknown" && t.Kind != "" {
		src.Agent = t.Kind
	}
	src.Herdr = strp(strings.Join([]string{t.WorkspaceID, t.TabID, address}, "/"))
	src.Workspace, src.Tab = t.Workspace, t.Tab
	src.AgentKind, src.AgentName, src.AgentNameSet = t.Kind, t.Name, true
	src.AgentSession = t.Session
	src.HerdrLocation = t.Workspace + " / " + t.Tab
	return src
}

// Identity 解析调用方身份；任何查询失败只降级为警告，不阻断审批申请。
func (e *Env) Identity(agent string) Source {
	if agent == "" {
		agent = e.detectAgent()
	}
	src := Source{Agent: agent, Host: e.Hostname, Cwd: e.Cwd}
	if e.hcMode() {
		return e.hcIdentity(src)
	}
	return src
}

func jsonEqual(a, b any) bool { return bytes.Equal(marshal(a), marshal(b)) }

// FormatSource 生成审批消息中的来源文本。
func FormatSource(s Source) string {
	out := s.Agent + " @ " + s.Host + "\n目录：" + s.Cwd
	if s.HerdrLocation != "" {
		name := "未命名"
		if s.AgentName != nil && *s.AgentName != "" {
			name = *s.AgentName
		}
		out += "\n位置：" + s.HerdrLocation + "\nAgent：" + s.AgentKind + " / " + name
	}
	if s.Herdr != nil && *s.Herdr != "" {
		out += "\nHerdr ID：" + *s.Herdr
	}
	if s.HerdrWarning != "" {
		out += "\n定位状态：" + s.HerdrWarning
	}
	return out
}
