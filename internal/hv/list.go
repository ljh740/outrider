package hv

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/route"
)

var (
	bareRE   = regexp.MustCompile(`^t[a-zA-Z0-9]+$`)
	bridgeRE = regexp.MustCompile(`(?:^|[/\s'";|&])(?:ssh|mosh(?:-client)?|hc|hv|herdr-mirror)(?:$|[\s'";|&])`)
)

// terminalFacts 是 hc 报告的一个终端。用于身份的值保留原文，远端核对时逐字比较。
type terminalFacts struct {
	Address   string
	State     string
	Created   json.RawMessage `json:"created_ms"`
	Labels    map[string]json.RawMessage
	Name      string
	Cwd       string
	Cols      int
	Rows      int
	Status    *struct{ App, State json.RawMessage }
	Foregound *struct {
		PID  json.RawMessage
		Name json.RawMessage
		Argv []json.RawMessage
	} `json:"foreground"`
}

type appPane struct{ Terminal, Pane, Name string }

type appTab struct {
	ID, Name  string
	Active    bool
	Terminals []appPane
}

type appSpace struct {
	ID, Name, Machine string
	Active            bool
	Tabs              []appTab
}

// row 是清单中的一个终端，也保存在映射记录中。不含命令参数和工作目录。
type row struct {
	Target      string `json:"target"` // 终端地址的摘要，同一终端换了程序也不变
	Cols        int    `json:"cols"`
	Rows        int    `json:"rows"`
	TabID       string `json:"tab_id"`
	PaneID      string `json:"pane_id"`
	SpaceID     string `json:"space_id"`
	Space       string `json:"space"`
	Tab         string `json:"tab"`
	Address     string `json:"address"`
	Token       string `json:"token"` // 身份的摘要，任何一项核对内容改变都会不同
	Name        string `json:"name"`
	Program     string `json:"program"`
	Agent       bool   `json:"agent"`
	Status      string `json:"status"`
	ViaHC       string `json:"via_hc,omitempty"`
	SourceHost  string `json:"source_host,omitempty"`
	SourceSpace string `json:"source_space,omitempty"`
	SourceTab   string `json:"source_tab,omitempty"`
}

func text(raw json.RawMessage) (s string) { json.Unmarshal(raw, &s); return }

func positive(raw json.RawMessage) bool {
	var n int64
	return json.Unmarshal(raw, &n) == nil && n > 0
}

// isBridge 判断终端是否正在访问另一台机器。程序名可能只显示为解释器或 shell，因此也看参数。
func isBridge(name string, argv []json.RawMessage) bool {
	switch strings.ToLower(filepath.Base(name)) {
	case "hc", "hv", "ssh", "mosh", "mosh-client", "herdr-mirror":
		return true
	}
	return len(argv) == 0 || slices.ContainsFunc(argv, func(a json.RawMessage) bool { return bridgeRE.MatchString(text(a)) })
}

// place 是终端所在的窗格。
type place struct {
	space appSpace
	tab   appTab
	pane  appPane
}

// placements 按地址列出窗格。同名不能作为身份。一个地址出现在多个窗格或其他机器的镜像中时都不采用。
func placements(spaces []appSpace) (order []string, at map[string]*place) {
	at = map[string]*place{}
	for _, sp := range spaces {
		for _, tb := range sp.Tabs {
			for _, p := range tb.Terminals {
				if !bareRE.MatchString(p.Terminal) {
					continue
				}
				if _, seen := at[p.Terminal]; seen || sp.Machine != "" {
					at[p.Terminal] = nil
					continue
				}
				order = append(order, p.Terminal)
				at[p.Terminal] = &place{sp, tb, p}
			}
		}
	}
	return
}

func digest(v any) string {
	data, _ := json.Marshal(v)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// fingerprint 是身份原文的 SHA-256，remote/visit.sh 用同样的方法计算。原文含远端程序的参数，
// 不能放进本机 ssh 的命令行，同机的其他用户能看到它。
func fingerprint(lines []string) string {
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// describe 核对终端的标签与 App 布局一致，不能确认时返回假。
func describe(core string, p *place, t terminalFacts) (row, bool) {
	f := t.Foregound
	if t.State != "live" || p.space.ID == "" || p.tab.ID == "" || p.pane.Pane == "" || f == nil ||
		text(t.Labels["herdr.space"]) != p.space.ID || text(t.Labels["herdr.tab"]) != p.tab.ID ||
		!positive(t.Created) || !positive(f.PID) || text(f.Name) == "" || isBridge(text(f.Name), f.Argv) {
		return row{}, false
	}
	// hc 的 agent 字段也可能是 shell。仅把有程序状态记录的终端列为 agent。
	var app, state json.RawMessage
	if t.Status != nil {
		app, state = t.Status.App, t.Status.State
	}
	agent := text(app) != "" && text(state) != ""
	word := "idle"
	if text(state) != "" {
		word = "agent"
	}
	// 与 remote/visit.sh 的输出逐行对应。程序可以在不换进程号的情况下替换自己，因此包含参数，
	// 但不包含随时变化的工作状态。
	lines := []string{quoted(core), quoted(p.space.ID) + " " + quoted(p.tab.ID) + " " + quoted(p.pane.Pane),
		quoted(t.Address), quoted(t.State), string(t.Created), string(t.Labels["herdr.space"]), string(t.Labels["herdr.tab"]), string(f.PID), string(f.Name), string(app), word}
	for _, a := range f.Argv {
		lines = append(lines, string(a))
	}
	r := row{
		Target: digest([]string{core, t.Address}), Cols: t.Cols, Rows: t.Rows, TabID: p.tab.ID, PaneID: p.pane.Pane, SpaceID: p.space.ID,
		Space: p.space.Name, Tab: p.tab.Name, Address: t.Address, Token: fingerprint(lines), Name: t.Name, Program: text(f.Name),
		Agent: agent, Status: text(state),
	}
	if r.Space == "" {
		r.Space = r.SpaceID
	}
	if r.Tab == "" {
		r.Tab = r.TabID
	}
	if r.Name == "" {
		r.Name = p.pane.Name
	}
	if agent {
		r.Program = text(app)
	}
	return r, true
}

// quoted 是不含特殊字符的值的 JSON 原文。ID 由 Herdr 生成，含特殊字符时与远端原文不同，按身份不符处理。
func quoted(s string) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(s)
	return strings.TrimSpace(b.String())
}

// 一次本地管道读取 Core 的身份和全部终端。
const listRequests = `{"jsonrpc":"2.0","id":0,"method":"server.status","params":{}}
{"jsonrpc":"2.0","id":1,"method":"terminal.list","params":{}}`

type coreList struct {
	core     string
	terms    []terminalFacts
	machines []route.Machine
}

func parseCore(out []byte) (l coreList, err error) {
	seen := 0
	for line := range bytes.Lines(bytes.TrimSpace(out)) {
		var reply struct {
			ID     int
			Result struct {
				Core      struct{ ID string }
				Terminals []terminalFacts
				Machines  []route.Machine
			}
		}
		if json.Unmarshal(line, &reply) != nil || reply.ID != seen {
			return l, errors.New(textListFormat)
		}
		seen++
		if reply.ID == 0 {
			l.core = reply.Result.Core.ID
		} else {
			l.terms, l.machines = reply.Result.Terminals, reply.Result.Machines
		}
	}
	if seen != 2 || l.core == "" {
		return l, errors.New(textListFormat)
	}
	return l, nil
}

func parseApp(out []byte) ([]appSpace, error) {
	var doc struct{ Spaces []appSpace }
	if json.Unmarshal(out, &doc) != nil || doc.Spaces == nil {
		return nil, errors.New(textListFormat)
	}
	return doc.Spaces, nil
}

// listSSH 读取未登记设备的清单。
func (a *app) listSSH(host, origin string) ([]row, error) {
	out, err := a.sshOutput(20*time.Second, host, coreScript+listScript, listRequests)
	if err != nil {
		return nil, explain(err)
	}
	head, tail, ok := bytes.Cut(out, []byte("\nHV/1\n"))
	if !ok {
		return nil, errors.New(textListFormat)
	}
	l, err := parseCore(head)
	if err != nil {
		return nil, err
	}
	spaces, err := parseApp(tail)
	if err != nil {
		return nil, err
	}
	if l.core == origin {
		return nil, errors.New(textOwnCore)
	}
	order, at := placements(spaces)
	return assemble(l.core, "", l.terms, order, at), nil
}

var refusal = regexp.MustCompile(`HV/1 ([a-z-]+)`)

// explain 把远端脚本给出的原因换成说明，其余错误原样返回。
func explain(err error) error {
	if m := refusal.FindStringSubmatch(err.Error()); m != nil {
		if text := refusals[m[1]]; text != "" {
			return errors.New(text)
		}
	}
	return err
}

func assemble(core, prefix string, terms []terminalFacts, order []string, at map[string]*place) []row {
	live := map[string]terminalFacts{}
	for _, t := range terms {
		if bare, ok := strings.CutPrefix(t.Address, prefix); ok && bareRE.MatchString(bare) {
			t.Address = bare
			live[bare] = t
		}
	}
	rows := []row{}
	for _, address := range order {
		t, found := live[address]
		if p := at[address]; p != nil && found {
			if r, ok := describe(core, p, t); ok {
				rows = append(rows, r)
			}
		}
	}
	return rows
}

// listHC 经已取得的连接读取清单。kind 为 app 时按 App 的布局，否则按目录分组。
func (a *app) listHC(origin string, l link, kind string) ([]row, error) {
	out, err := a.feed(8*time.Second, []byte(listRequests+"\n"), "hc", "connect")
	if err != nil {
		return nil, err
	}
	list, err := parseCore(out)
	if err != nil {
		return nil, err
	}
	m := slices.IndexFunc(list.machines, func(m route.Machine) bool { return m.Name == l.Name })
	if list.core != origin || m < 0 || list.machines[m].State != "connected" || list.machines[m].Temporary != l.Temporary ||
		!list.machines[m].Matches(route.Target{CoreID: l.CoreID, SSHHost: l.SSHHost}) {
		return nil, errors.New(textRouteChanged)
	}
	if l.CoreID == origin {
		return nil, errors.New(textOwnCore)
	}
	var order []string
	var at map[string]*place
	prefix := l.Name + "/"
	if kind == "app" {
		// 未命名 Space 的标题会变化，只以 App 的输出为准。
		out, err := a.capture(10*time.Second, "hc", "exec", "--on", l.Name, "--", "herdr-app", "ls")
		if err != nil {
			if final(err) {
				return nil, err
			}
			return nil, errors.New(textNoLayout)
		}
		spaces, err := parseApp(out)
		if err != nil {
			return nil, err
		}
		order, at = placements(spaces)
	} else {
		order, at = folders(l.CoreID, prefix, list.terms)
	}
	rows := assemble(l.CoreID, prefix, list.terms, order, at)
	for i := range rows {
		rows[i].ViaHC = l.CoreID
	}
	return rows, nil
}

// folders 为没有 App 的 Core 按目录分组。分组只在本机使用，不写远端标签。
func folders(core, prefix string, terms []terminalFacts) (order []string, at map[string]*place) {
	at = map[string]*place{}
	for i, t := range terms {
		bare, ok := strings.CutPrefix(t.Address, prefix)
		if !ok {
			continue
		}
		id := "group-" + digest([]string{core, t.Cwd})
		name := filepath.Base(t.Cwd)
		if t.Cwd == "" || name == "/" {
			name = "Core"
		}
		title := t.Name
		if title == "" {
			title = bare
		}
		order = append(order, bare)
		at[bare] = &place{appSpace{ID: id, Name: name}, appTab{ID: bare, Name: title}, appPane{Terminal: bare, Pane: bare}}
		terms[i].Labels = map[string]json.RawMessage{"herdr.space": json.RawMessage(quoted(id)), "herdr.tab": json.RawMessage(quoted(bare))}
	}
	return
}

// catalog 读取设备的清单。已登记的设备经 HC 连接，l 为空时临时取得一条。
func (a *app) catalog(host, origin string, l *link) ([]row, error) {
	t, known, err := a.target(host)
	if err != nil {
		return nil, err
	}
	if !known {
		if l != nil {
			return nil, errors.New(textConfigChanged)
		}
		return a.listSSH(host, origin)
	}
	var rows []row
	err = a.with(host, t, origin, l, func(l link) (err error) { rows, err = a.listHC(origin, l, t.Kind); return })
	return rows, err
}

// with 使用给定的连接，没有时临时取得一条到 t 的连接，用完释放。
func (a *app) with(host string, t target, origin string, l *link, run func(link) error) error {
	if l != nil {
		if !l.reaches(t) {
			return errors.New(textConfigChanged)
		}
		return run(*l)
	}
	h, err := a.lease(host, t, origin)
	if err != nil {
		return err
	}
	defer h.release()
	return run(h.link)
}

// verify 在接入前重新核对经 HC 连接访问的终端。
func (a *app) verify(origin string, l link, kind, address, token string) (row, error) {
	rows, err := a.listHC(origin, l, kind)
	if err != nil {
		return row{}, err
	}
	for _, r := range rows {
		if r.Address == address && r.Token == token {
			return r, nil
		}
	}
	return row{}, errors.New(refusals["changed"])
}

// frame 是一屏文字快照。
type frame struct {
	Text     string          `json:"text"`
	Complete bool            `json:"complete"`
	How      json.RawMessage `json:"how"`
	Why      json.RawMessage `json:"why"`
}

func parseFrame(out []byte) (f frame, err error) {
	var check struct{ Text *string }
	if json.Unmarshal(out, &check) != nil || check.Text == nil || json.Unmarshal(out, &f) != nil {
		return f, errors.New(textNoFrame)
	}
	return f, nil
}

// peek 读取一屏，不订阅也不接入。
func (a *app) peek(host, origin string, r row, l *link) (f frame, err error) {
	t, known, err := a.target(host)
	if err != nil {
		return f, err
	}
	if r.ViaHC != "" || known {
		if !known || t.CoreID != r.ViaHC {
			return f, errors.New(textConfigChanged)
		}
		err = a.with(host, t, origin, l, func(l link) error {
			if _, err := a.verify(origin, l, t.Kind, r.Address, r.Token); err != nil {
				return err
			}
			out, err := a.capture(5*time.Second, "hc", "read", l.Name+"/"+r.Address, "--lines", "0", "--json")
			if err == nil {
				f, err = parseFrame(out)
			}
			return err
		})
		return f, err
	}
	out, err := a.sshOutput(20*time.Second, host, coreScript+visitScript, r.Address, r.Token, "peek")
	if err != nil {
		return f, explain(err)
	}
	return parseFrame(out)
}

// screenInfo 是快照的输出。
type screenInfo struct {
	Address string `json:"address"`
	Space   string `json:"space"`
	Tab     string `json:"tab"`
	Name    string `json:"name,omitempty"`
	Program string `json:"program"`
	Status  string `json:"status"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
	Host    string `json:"host,omitempty"`
	At      string `json:"at,omitempty"`
	*frame
}

func now() string { return time.Now().Format("2006-01-02T15:04:05-07:00") }

func (i screenInfo) print() {
	fmt.Println(clean(strings.Join([]string{i.Host, i.Space, i.Tab, i.Address}, " / ")))
	size := textNoSize
	if i.Cols > 0 && i.Rows > 0 {
		size = fmt.Sprintf("%d×%d", i.Cols, i.Rows)
	}
	fmt.Println(clean(fmt.Sprintf(textSnapshotLine, i.At, size, orUnknown(i.Status))))
	if !i.Complete {
		fmt.Println(textIncomplete)
	}
	for _, line := range strings.Split(strings.TrimRight(i.Text, "\n"), "\n") {
		fmt.Println(printable(line))
	}
}

func orUnknown(s string) string {
	if s == "" {
		return textUnknown
	}
	return s
}
