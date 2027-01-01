package askhuman

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/bridgewire"
	"github.com/ljh740/outrider/internal/buildinfo"
)

// mockHub 是离线消息服务替身（不访问 Telegram 或真实配置）。
type mockHub struct {
	mu       sync.Mutex
	srv      *httptest.Server
	agent    map[string]any
	queue    []map[string]any
	reports  []map[string]any
	paths    []string
	failNext map[string]bool
	protocol string // 空表示不报告协议号的接收器
}

func newMockHub(t *testing.T, te *testEnv) *mockHub {
	h := &mockHub{failNext: map[string]bool{}, protocol: strconv.Itoa(bridgewire.Protocol)}
	cfg := te.dir + "/cfg"
	writeFile(t, cfg+"/api-token", strings.Repeat("a", 64))
	writeFile(t, cfg+"/bridge-token", strings.Repeat("b", 64))
	te.vars["ASK_HUMAN_TELEGRAM_CONFIG_DIR"] = cfg
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.paths = append(h.paths, r.URL.Path)
		if h.protocol != "" {
			w.Header().Set(bridgewire.ProtocolHeader, h.protocol)
		}
		fail := func(code int, msg string) {
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(map[string]string{"status": "error", "error": msg})
		}
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if strings.HasPrefix(r.URL.Path, "/v1/bridge/") && tok != strings.Repeat("b", 64) {
			fail(403, "无接入进程权限")
			return
		}
		if h.failNext[r.URL.Path] {
			delete(h.failNext, r.URL.Path)
			fail(409, "暂时失败")
			return
		}
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		ok := func(v map[string]any) { v["status"] = "ok"; json.NewEncoder(w).Encode(v) }
		switch r.URL.Path {
		case "/v1/bridge/register":
			a := in["agent"].(map[string]any)
			a["id"] = "a_self"
			h.agent = a
			ok(map[string]any{"agent": h.agent})
		case "/v1/bridge/tick":
			if in["agent_id"] != "a_self" || in["owner"] != h.agent["owner"] {
				w.WriteHeader(409)
				json.NewEncoder(w).Encode(map[string]string{"status": "error", "error": "连接已失效", "code": "owner_lost"})
				return
			}
			out := map[string]any{"agent": h.agent}
			if len(h.queue) > 0 {
				out["message"] = h.queue[0]
				h.queue = h.queue[1:]
			}
			ok(out)
		case "/v1/bridge/renew":
			ok(map[string]any{"agent": h.agent})
		case "/v1/bridge/report":
			h.reports = append(h.reports, in)
			ok(map[string]any{})
		case "/v1/bridge/update":
			for _, k := range []string{"name", "description", "paused"} {
				if v, has := in[k]; has {
					h.agent[k] = v
				}
			}
			ok(map[string]any{"agent": h.agent})
		case "/v1/bridge/ack":
			ok(map[string]any{"message": map[string]any{"id": in["message_id"], "status": "acknowledged", "source": "local-api", "mode": "when_idle", "text": "做 X"}})
		case "/v1/bridge/reply":
			st := "acknowledged"
			if in["complete"] == true {
				st = "completed"
			}
			ok(map[string]any{"message": map[string]any{"id": in["message_id"], "status": st, "reply": in["text"], "source": "local-api", "mode": "when_idle", "text": "做 X"}})
		case "/v1/bridge/disconnect":
			ok(map[string]any{})
		case "/v1/agents":
			ok(map[string]any{"agents": []any{}, "links": []any{}})
		case "/v1/messages/send", "/v1/messages/list":
			ok(map[string]any{"messages": []any{}, "echo": in})
		default:
			fail(404, "未知")
		}
	}))
	t.Cleanup(h.srv.Close)
	te.vars["ASK_HUMAN_API_URL"] = h.srv.URL
	return h
}

func (h *mockHub) seen(path string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, p := range h.paths {
		if p == path {
			n++
		}
	}
	return n
}

type mcpClient struct {
	t    *testing.T
	in   *io.PipeWriter
	out  *bufio.Reader
	done chan int
}

func startMCP(t *testing.T, te *testEnv) *mcpClient {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	te.Stdin, te.Stdout = inR, outW
	c := &mcpClient{t: t, in: inW, out: bufio.NewReader(outR), done: make(chan int, 1)}
	go func() { c.done <- te.ServeMCP(); outW.Close() }()
	return c
}

func (c *mcpClient) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, line+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *mcpClient) recv() map[string]any {
	c.t.Helper()
	line, err := c.out.ReadString('\n')
	if err != nil {
		c.t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(line), &v); err != nil {
		c.t.Fatalf("bad line %q", line)
	}
	return v
}

func (c *mcpClient) call(id int, name string, args string) map[string]any {
	c.t.Helper()
	c.send(`{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`)
	r := c.recv()
	return r["result"].(map[string]any)
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

func toolText(r map[string]any) string {
	return r["content"].([]any)[0].(map[string]any)["text"].(string)
}

func (c *mcpClient) close() int {
	c.in.Close()
	select {
	case code := <-c.done:
		return code
	case <-time.After(10 * time.Second):
		c.t.Fatal("mcp did not exit")
	}
	return -1
}

func TestMCPProtocolAndSchema(t *testing.T) {
	te, _ := dispatchEnv(t, "codex", func(c Cmd) (Result, error) { return Result{}, nil })
	newMockHub(t, te)
	c := startMCP(t, te)
	c.send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if r := c.recv(); r["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatal("tools/list before initialize")
	}
	c.send(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	r := c.recv()["result"].(map[string]any)
	if r["protocolVersion"] != "2025-11-25" || r["serverInfo"].(map[string]any)["name"] != "ask-human" {
		t.Fatal(r)
	}
	if r["serverInfo"].(map[string]any)["version"] != buildinfo.Current().Version {
		t.Fatal("MCP server version differs from the executable build")
	}
	c.send(`{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if c.recv()["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatal("protocol not echoed")
	}
	c.send(`{"jsonrpc":"2.0","id":4,"method":"tools/list"}`)
	tools := c.recv()["result"].(map[string]any)["tools"].([]any)
	var names []string
	for _, x := range tools {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "agent_register,agent_rename,agent_update,agent_status,agents_list,message_send,message_ack,message_reply,approval_request,approval_wait" {
		t.Fatal(names)
	}
	c.send(`not json`)
	if r := c.recv(); r["error"].(map[string]any)["code"].(float64) != -32700 || r["id"] != nil {
		t.Fatal(r)
	}
	c.send(`{"jsonrpc":"2.0","id":5,"method":"nope"}`)
	if r := c.recv(); r["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatal(r)
	}
	c.send(`{"jsonrpc":"2.0","id":6,"method":"ping"}`)
	if r := c.recv(); r["id"].(float64) != 6 {
		t.Fatal(r)
	}
	c.send(`{"jsonrpc":"2.0","method":"notifications/cancelled"}`) // 通知无响应
	// 参数严格校验：不能覆盖连接绑定字段、类型错误、未知工具
	for _, tc := range []struct{ name, args string }{
		{"agent_update", `{"owner":"other"}`},
		{"message_ack", `{"message_id":"m","agent_id":"other"}`},
		{"agent_update", `{"paused":1}`},
		{"message_send", `{"target":"a","text":"x"}`},
		{"message_send", `{"target":"a","text":"x","client_message_id":"k","mode":"now"}`},
		{"message_send", `{"target":"a","text":"x","client_message_id":"k","ttl":1.5}`},
		{"approval_wait", `{"request_id":"tg_bad"}`},
		{"bogus", `{}`},
		{"agent_status", `[1]`},
	} {
		if r := c.call(7, tc.name, tc.args); r["isError"] != true {
			t.Errorf("%s %s accepted: %v", tc.name, tc.args, r)
		}
	}
	if code := c.close(); code != 0 {
		t.Fatal(code)
	}
}

func TestMCPDeliveryAckReplyAndLedger(t *testing.T) {
	te, _ := dispatchEnv(t, "codex", func(c Cmd) (Result, error) { return Result{}, nil })
	te.Tick = 20 * time.Millisecond
	hub := newMockHub(t, te)
	hub.queue = []map[string]any{msg("m1")}
	c := startMCP(t, te)
	c.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	c.recv()
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	deadline := time.Now().Add(5 * time.Second)
	for {
		hub.mu.Lock()
		n := len(hub.reports)
		hub.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	hub.mu.Lock()
	report := hub.reports[0]
	owner := hub.agent["owner"]
	hub.mu.Unlock()
	if report["outcome"] != "delivered" || report["message_id"] != "m1" || report["owner"] != owner || report["agent_id"] != "a_self" {
		t.Fatalf("report %v", report)
	}
	if got := strings.Join(te.ledger.got(), ","); got != "queued:m1,sent:m1" {
		t.Fatalf("ledger %s", got)
	}
	if countSends(te) != 1 {
		t.Fatal("sends")
	}
	if r := c.call(2, "message_ack", `{"message_id":"m1"}`); r["isError"] != false || !strings.Contains(toolText(r), "acknowledged") || !strings.Contains(toolText(r), `"ledger_task_id":"msg-`) {
		t.Fatal(r)
	}
	// 中间回复 + 最终回复：都只记 result（待 owner 验收），永不关闭任务
	if r := c.call(3, "message_reply", `{"message_id":"m1","text":"进展","complete":false}`); r["isError"] != false {
		t.Fatal(r)
	}
	te.ledger.mu.Lock()
	te.ledger.fail["result"] = true
	te.ledger.mu.Unlock()
	r := c.call(4, "message_reply", `{"message_id":"m1","text":"完成"}`)
	if r["isError"] != false || !strings.Contains(toolText(r), "已保存待补记录") || !strings.Contains(toolText(r), "completed") {
		t.Fatal(toolText(r))
	}
	if files := pendingFiles(t, te); len(files) != 1 || !strings.HasPrefix(files[0], "result-") {
		t.Fatalf("pending %v", files)
	}
	te.ledger.mu.Lock()
	te.ledger.fail["result"] = false
	te.ledger.mu.Unlock()
	// 下一轮循环补记，不重发消息
	deadline = time.Now().Add(5 * time.Second)
	for len(pendingFiles(t, te)) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := strings.Join(te.ledger.got(), ","); got != "queued:m1,sent:m1,received:m1,result:m1,result:m1" || countSends(te) != 1 {
		t.Fatalf("ledger %s sends %d", got, countSends(te))
	}
	// 绑定字段由连接决定
	if r := c.call(5, "agent_rename", `{"name":"worker"}`); !strings.Contains(toolText(r), `"name":"worker"`) {
		t.Fatal(toolText(r))
	}
	c.close()
	if hub.seen("/v1/bridge/disconnect") != 1 {
		t.Fatal("no disconnect")
	}
}

func TestBridgeRejectsReplacedSessionAndKeepsFailedReport(t *testing.T) {
	te, _ := dispatchEnv(t, "codex", func(c Cmd) (Result, error) { return Result{}, nil })
	hub := newMockHub(t, te)
	b := NewBridge(te.Env)
	if err := b.step(); err != nil {
		t.Fatal(err)
	}
	if hub.seen("/v1/bridge/register") != 1 || hub.seen("/v1/bridge/tick") != 1 {
		t.Fatal(hub.paths)
	}
	// terminal 重建（created_ms 变化）→ 会话已更换，不能接管
	get := te.runner.fn
	te.runner.fn = func(c Cmd) (Result, error) {
		if c.Args[0] == "get" {
			j := hcTerminalJSON("codex", 4242)
			j["created_ms"] = 99
			return jsonResult(j), nil
		}
		return get(c)
	}
	if err := b.step(); err == nil || hub.seen("/v1/bridge/tick") != 1 {
		t.Fatal("replaced session accepted")
	}
	te.runner.fn = get
	// report 失败：保留待发回报，不领取下一条消息
	hub.queue = []map[string]any{msg("m1"), msg("m2")}
	hub.failNext["/v1/bridge/report"] = true
	if err := b.step(); err == nil {
		t.Fatal("report failure hidden")
	}
	if b.pendingReport == nil || b.pendingReport["message_id"] != "m1" {
		t.Fatal(b.pendingReport)
	}
	hub.failNext["/v1/bridge/report"] = true
	ticks := hub.seen("/v1/bridge/tick")
	if err := b.step(); err == nil || hub.seen("/v1/bridge/tick") != ticks {
		t.Fatal("claimed another message while a report was pending")
	}
	if err := b.step(); err != nil || b.pendingReport != nil {
		t.Fatal(err, b.pendingReport)
	}
	if countSends(te) != 2 { // m1 一次，恢复后领取 m2 一次；m1 不重发
		t.Fatal(countSends(te))
	}
}

// 终端以 shell 包装启动客户端时，首次查询可能仍返回 shell。
func TestBridgeWaitsForClientForeground(t *testing.T) {
	for _, argv := range [][]any{nil, {"/bin/zsh", "/opt/tools/claude"}} {
		bridgeWaits(t, argv)
	}
}

func bridgeWaits(t *testing.T, argv []any) {
	t.Helper()
	te, _ := dispatchEnv(t, "claude-code", func(c Cmd) (Result, error) { return Result{}, nil })
	hub, get, starting := newMockHub(t, te), te.runner.fn, true
	te.runner.fn = func(c Cmd) (Result, error) {
		if starting && c.Name == "hc" && c.Args[0] == "get" {
			v := hcShellJSON("claude-code")
			if argv != nil {
				v["foreground"].(map[string]any)["argv"] = argv
			}
			return jsonResult(v), nil
		}
		return get(c)
	}
	b := NewBridge(te.Env)
	if err := b.step(); err == nil || b.binding != nil || hub.seen("/v1/bridge/register") != 0 {
		t.Fatal("外层 shell 被登记", err, b.binding)
	}
	starting = false
	for range 2 {
		if err := b.step(); err != nil {
			t.Fatal(err)
		}
	}
	if s := str(b.binding["session"]); s != "hc-t1d-17-4242" || hub.seen("/v1/bridge/register") != 1 || hub.seen("/v1/bridge/tick") != 2 {
		t.Fatal(s, hub.paths)
	}
}

func TestReadOnlyListsDoNotWrite(t *testing.T) {
	te := newTestEnv(t, nil)
	hub := newMockHub(t, te)
	if code := te.main("messages"); code != 0 || hub.seen("/v1/messages/list") != 1 {
		t.Fatal(te.out.String())
	}
	te.runner.fn = func(c Cmd) (Result, error) {
		if strings.Join(c.Args, " ") != "exec ask-human-telegram /ask-human list" || c.Stdin != nil {
			t.Fatalf("argv %v", c.Args)
		}
		return jsonResult(map[string]any{"status": "ok", "requests": []any{}}), nil
	}
	if code := te.main("approvals"); code != 0 {
		t.Fatal(te.out.String())
	}
}

// 防止客户端规则更新后又被旧模板或 MCP 描述引导到重复审批。
func TestApprovalPolicy(t *testing.T) {
	data, err := os.ReadFile("../../prompts/ask-human-rule.md")
	if err != nil {
		t.Fatal(err)
	}
	rule := string(data)
	const principle = "先核对已有授权。用户在当前对话中直接下达的明确指令、对具体方案的确认或在确认框作出的明确选择，都可授权对应操作。范围和风险未变且授权仍有效时直接执行，不重复申请。"
	for label, s := range map[string]string{"模板": rule, "初始化说明": mcpInstructions} {
		for _, want := range []string{principle, "独立二次确认", "request_id", "approved", "转述"} {
			if !strings.Contains(s, want) {
				t.Errorf("%s 缺少 %s", label, want)
			}
		}
	}
	if strings.Count(rule, "<!-- user:ask-human:start -->") != 1 || strings.Count(rule, "<!-- user:ask-human:end -->") != 1 || strings.Index(rule, principle) > strings.Index(rule, "ask-human telegram status") {
		t.Fatal("规则块或判断顺序异常")
	}
	for _, tool := range MCPTools() {
		if tool.Name == "approval_request" && (!strings.Contains(tool.Description, "不重复申请") || !strings.Contains(tool.Description, "pending")) {
			t.Fatal(tool.Name)
		}
		if tool.Name == "approval_wait" && (!strings.Contains(tool.Description, "已发起的手机审批") || !strings.Contains(tool.Description, "approved")) {
			t.Fatal(tool.Name)
		}
	}
}
