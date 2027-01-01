package askhuman

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type flagKind int

const (
	kString flagKind = iota
	kInt
	kBool
)

type flagSpec struct {
	kind     flagKind
	required bool
	def      string
	choices  []string
	help     string
}

type cmdSpec struct {
	help  string
	flags map[string]flagSpec
	pos   []string
}

var cmdSpecs = map[string]cmdSpec{
	"telegram": {"Telegram 功能开关：on/off/status（不启动服务）", nil, []string{"action"}},
	"request": {"发起批准请求，立即返回 request_id", map[string]flagSpec{
		"title":  {kind: kString, required: true, help: "一句话说明要做什么"},
		"detail": {kind: kString, help: "将执行的命令、影响范围和原因"},
		"ttl":    {kind: kInt, def: strconv.Itoa(DefaultTTL), help: "有效期（秒）"},
		"agent":  {kind: kString, help: "来源标签，默认自动识别；Herdr 注册名另行查询"},
	}, nil},
	"wait":            {"等待批准结果", map[string]flagSpec{"timeout": {kind: kInt, def: strconv.Itoa(DefaultWait), help: "本次最长等待（秒）"}}, []string{"request_id"}},
	"telegram-setup":  {"交互式保存 Telegram 凭据（隐藏输入）", nil, nil},
	"telegram-health": {"检查 Telegram 接收器", nil, nil},
	"telegram-serve":  {"前台运行本地接收器（需要 ASK_HUMAN_RUNTIME=local）", nil, nil},
	"identity":        {"预览当前来源身份，不发送消息", map[string]flagSpec{"agent": {kind: kString, help: "自定义来源标签，不注册 Herdr 名称"}}, nil},
	"messaging-setup": {"创建本机 API 与 MCP 接入凭据，不输出密钥", nil, nil},
	"agents":          {"列出消息服务中的 agent", nil, nil},
	"send": {"通过本机消息服务向指定 agent 投递", map[string]flagSpec{
		"target":          {kind: kString, required: true},
		"text":            {kind: kString, required: true},
		"mode":            {kind: kString, def: "when_idle", choices: []string{"when_idle", "immediate"}},
		"allow-interrupt": {kind: kBool},
		"message-key":     {kind: kString, help: "幂等键；自动化重试时必须复用同一个键"},
		"ttl":             {kind: kInt, def: "86400"},
	}, nil},
	"message-status": {"查询消息投递和回复状态", nil, []string{"message_id"}},
	"messages":       {"只读列出最近消息（投递/回执状态，不是业务任务完成）", nil, nil},
	"approvals":      {"只读列出最近审批申请摘要（不含 token；approved 不代表已执行）", nil, nil},
	"mcp":            {"启动 stdio MCP 与当前 agent 的投递接入进程", nil, nil},
}

// usageError 对应 argparse 的参数错误：退出码 3（不能与 pending 的 2 混淆）。
type usageError struct{ msg string }

func (u usageError) Error() string { return u.msg }

type parsedArgs struct {
	cmd  string
	vals map[string]string
	pos  []string
	help bool
}

func parseCommand(args []string) (*parsedArgs, error) {
	if len(args) == 0 {
		return nil, usageError{"the following arguments are required: cmd"}
	}
	if args[0] == "-h" || args[0] == "--help" {
		return &parsedArgs{help: true}, nil
	}
	spec, ok := cmdSpecs[args[0]]
	if !ok {
		names := make([]string, 0, len(cmdSpecs))
		for k := range cmdSpecs {
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, usageError{fmt.Sprintf("argument cmd: invalid choice: '%s' (choose from %s)", args[0], strings.Join(names, ", "))}
	}
	p := &parsedArgs{cmd: args[0], vals: map[string]string{}}
	rest := args[1:]
	onlyPos := false
	for i := 0; i < len(rest); i++ {
		a := rest[i]
		if onlyPos || !strings.HasPrefix(a, "-") || a == "-" || isNegativeNumber(a) {
			p.pos = append(p.pos, a)
			continue
		}
		if a == "--" {
			onlyPos = true
			continue
		}
		if a == "-h" || a == "--help" {
			p.help = true
			return p, nil
		}
		if !strings.HasPrefix(a, "--") {
			return nil, usageError{"unrecognized arguments: " + a}
		}
		name, val, hasVal := strings.Cut(a[2:], "=")
		full, err := matchFlag(spec, name)
		if err != nil {
			return nil, err
		}
		f := spec.flags[full]
		if f.kind == kBool {
			if hasVal {
				return nil, usageError{fmt.Sprintf("argument --%s: ignored explicit argument '%s'", full, val)}
			}
			p.vals[full] = "true"
			continue
		}
		if !hasVal {
			if i+1 >= len(rest) || (strings.HasPrefix(rest[i+1], "-") && !isNegativeNumber(rest[i+1])) {
				return nil, usageError{fmt.Sprintf("argument --%s: expected one argument", full)}
			}
			i++
			val = rest[i]
		}
		if f.kind == kInt {
			if _, err := strconv.Atoi(val); err != nil {
				return nil, usageError{fmt.Sprintf("argument --%s: invalid int value: '%s'", full, val)}
			}
		}
		if len(f.choices) > 0 && !contains(f.choices, val) {
			return nil, usageError{fmt.Sprintf("argument --%s: invalid choice: '%s' (choose from %s)", full, val, strings.Join(f.choices, ", "))}
		}
		p.vals[full] = val
	}
	if len(p.pos) > len(spec.pos) {
		return nil, usageError{"unrecognized arguments: " + strings.Join(p.pos[len(spec.pos):], " ")}
	}
	var missing []string
	for _, name := range sortedKeys(spec.flags) {
		f := spec.flags[name]
		if _, ok := p.vals[name]; !ok {
			if f.required {
				missing = append(missing, "--"+name)
			} else if f.def != "" {
				p.vals[name] = f.def
			}
		}
	}
	for i := len(p.pos); i < len(spec.pos); i++ {
		missing = append(missing, spec.pos[i])
	}
	if len(missing) > 0 {
		return nil, usageError{"the following arguments are required: " + strings.Join(missing, ", ")}
	}
	return p, nil
}

func isNegativeNumber(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil && strings.HasPrefix(s, "-")
}

// matchFlag 支持 argparse 的唯一前缀缩写。
func matchFlag(spec cmdSpec, name string) (string, error) {
	if _, ok := spec.flags[name]; ok {
		return name, nil
	}
	var hits []string
	for k := range spec.flags {
		if name != "" && strings.HasPrefix(k, name) {
			hits = append(hits, k)
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	if len(hits) > 1 {
		sort.Strings(hits)
		return "", usageError{fmt.Sprintf("ambiguous option: --%s could match --%s", name, strings.Join(hits, ", --"))}
	}
	return "", usageError{"unrecognized arguments: --" + name}
}

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]flagSpec) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func usageText() string {
	names := make([]string, 0, len(cmdSpecs))
	for k := range cmdSpecs {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("usage: ask-human {" + strings.Join(names, ",") + "} ...\n\n通过 Telegram 向用户请求明确批准\n\n")
	for _, n := range names {
		fmt.Fprintf(&b, "  %-16s %s\n", n, cmdSpecs[n].help)
	}
	b.WriteString("\n  version          ask-human 的版本、摘要和编译能力\n  mcp-health       查看本机巡检结果，异常退出码 3\n  mcp-watch        运行用户级巡检服务，由 launchd 托管\n")
	b.WriteString("\n  receiver ...     Telegram 接收器（serve/request/wait/health），宿主一般无需直接调用\n")
	b.WriteString("\n退出码：0 已批准，1 已拒绝，2 仍在等待，3 过期或出错（按未批准处理）。\n")
	return b.String()
}

// Main 运行 ask-human 宿主命令并返回退出码。
func (e *Env) Main() int {
	p, err := parseCommand(e.Args)
	if err != nil {
		fmt.Fprint(e.Stderr, strings.SplitN(usageText(), "\n", 2)[0]+"\n")
		fmt.Fprintf(e.Stderr, "ask-human: error: %s\n", err)
		e.printJSON(errorOut{"error", err.Error()})
		return ExitError
	}
	if p.help {
		fmt.Fprint(e.Stdout, usageText())
		return 0
	}
	code, err := e.dispatch(p)
	if err != nil {
		e.printJSON(errorOut{"error", err.Error()})
		fmt.Fprintf(e.Stderr, "ask-human: %s\n", err)
		return ExitError
	}
	return code
}

func (e *Env) dispatch(p *parsedArgs) (int, error) {
	if p.cmd != "telegram" && p.cmd != "identity" {
		if err := e.RequireTelegram(); err != nil {
			return ExitError, err
		}
	}
	v := p.vals
	atoi := func(k string) int { n, _ := strconv.Atoi(v[k]); return n }
	switch p.cmd {
	case "telegram":
		return e.cmdTelegramFeature(p.pos[0])
	case "request":
		return e.cmdRequest(v["title"], v["detail"], v["agent"], atoi("ttl"))
	case "wait":
		return e.cmdWait(p.pos[0], atoi("timeout"))
	case "telegram-setup":
		return e.cmdTelegramSetup()
	case "telegram-health":
		return e.telegramHealth()
	case "telegram-serve":
		return e.cmdTelegramServe()
	case "identity":
		e.printJSON(e.Identity(v["agent"]))
		return 0, nil
	case "messaging-setup":
		return e.cmdMessagingSetup()
	case "agents":
		return e.apiPrint("/v1/agents", nil)
	case "send":
		key := v["message-key"]
		if key == "" {
			key = randomHex(16)
		}
		return e.apiPrint("/v1/messages/send", map[string]any{"target": v["target"], "text": v["text"], "mode": v["mode"],
			"allow_interrupt": v["allow-interrupt"] == "true", "ttl": atoi("ttl"), "client_message_id": key})
	case "message-status":
		return e.apiPrint("/v1/messages/get", map[string]any{"message_id": p.pos[0]})
	case "messages":
		return e.apiPrint("/v1/messages/list", nil)
	case "approvals":
		return e.telegramCall("list", nil, nil)
	case "mcp":
		return e.ServeMCP(), nil
	}
	return ExitError, fail("未知命令")
}

// errorOut 保持旧输出的键顺序：{"status":"error","error":...}。
type errorOut struct {
	Status string `json:"status"`
	Error  string `json:"error"`
}
