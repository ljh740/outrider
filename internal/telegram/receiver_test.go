package telegram

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	var mu sync.Mutex
	id := int64(100)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "sendMessage") {
			id++
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]int64{"message_id": id}})
		} else {
			w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	t.Cleanup(api.Close)
	// macOS Unix socket 路径长度有限，不把完整测试名称嵌入目录。
	dir, err := os.MkdirTemp("", "ah-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return &Server{dir: dir, base: api.URL, client: api.Client(), identity: Identity{UserID: 42, ChatID: 42}, state: State{Requests: map[string]*Request{}}}
}
func callback(t *testing.T, r Request, token string, uid, chat, msg int64, action string) Update {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"update_id": 100, "callback_query": map[string]any{"id": "c1", "from": map[string]int64{"id": uid}, "message": map[string]any{"message_id": msg, "chat": map[string]any{"id": chat, "type": "private"}}, "data": r.ID + ":" + action + ":" + token}})
	var u Update
	if e := json.Unmarshal(b, &u); e != nil {
		t.Fatal(e)
	}
	return u
}
func TestAuthorizationBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name           string
		uid, chat, msg int64
		token, action  string
		expired        bool
	}{
		{"valid", 42, 42, 101, "valid", "a", false}, {"deny", 42, 42, 101, "valid", "d", false},
		{"wrong_user", 43, 42, 101, "valid", "a", false}, {"wrong_chat", 42, 43, 101, "valid", "a", false},
		{"wrong_message", 42, 42, 102, "valid", "a", false}, {"wrong_token", 42, 42, 101, "wrong", "a", false},
		{"expired", 42, 42, 101, "valid", "a", true}, {"unknown_action", 42, 42, 101, "valid", "x", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			r, e := s.create(Input{Title: "测试", TTL: 60})
			if e != nil {
				t.Fatal(e)
			}
			if r.Token != "" {
				t.Fatal("公开输出泄漏 token")
			}
			token := tc.token
			if token == "valid" {
				token = s.state.Requests[r.ID].Token
			}
			now := time.Now().Unix()
			if tc.expired {
				now = r.Expires
			}
			s.decision(callback(t, r, token, tc.uid, tc.chat, tc.msg, tc.action), now)
			want := "pending"
			if tc.name == "valid" {
				want = "approved"
			}
			if tc.name == "deny" {
				want = "denied"
			}
			if tc.expired {
				want = "expired"
			}
			if got := s.state.Requests[r.ID].Status; got != want {
				t.Fatalf("got %s want %s", got, want)
			}
		})
	}
}
func TestReplayAndPersistence(t *testing.T) {
	s := testServer(t)
	r, e := s.create(Input{Title: "批准一次", TTL: 60})
	if e != nil {
		t.Fatal(e)
	}
	token := s.state.Requests[r.ID].Token
	u := callback(t, r, token, 42, 42, r.MessageID, "a")
	if e = s.process(u); e != nil {
		t.Fatal(e)
	}
	u.ID++
	u.Callback.Data = r.ID + ":d:" + token
	if e = s.process(u); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(filepath.Join(s.dir, "state.json"))
	if e != nil {
		t.Fatal(e)
	}
	var disk State
	if e = json.Unmarshal(b, &disk); e != nil {
		t.Fatal(e)
	}
	if disk.Requests[r.ID].Status != "approved" || disk.Offset != 102 {
		t.Fatal("决定或游标未持久化")
	}
	s.state = disk
	if e = s.process(u); e != nil {
		t.Fatal(e)
	}
	if s.state.Requests[r.ID].Status != "approved" {
		t.Fatal("重放改写决定")
	}
}
func TestConcurrentRequests(t *testing.T) {
	s := testServer(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := s.create(Input{Title: "并发", TTL: 60}); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if len(s.state.Requests) != 20 {
		t.Fatal("丢失请求")
	}
	for _, r := range s.state.Requests {
		if r.Status != "pending" || r.MessageID == 0 {
			t.Fatal("请求状态不完整")
		}
	}
}
func TestFailClosed(t *testing.T) {
	s := testServer(t)
	for _, in := range []Input{{Title: "x", TTL: 0}, {Title: "x", TTL: 86401}, {Title: strings.Repeat("字", 4100), TTL: 60}, {Title: "", TTL: 60}} {
		if _, e := s.create(in); e == nil {
			t.Fatal("应拒绝无效输入")
		}
	}
	s.base = "http://127.0.0.1:1"
	if _, e := s.create(Input{Title: "发送失败", TTL: 60}); e == nil {
		t.Fatal("发送失败未返回错误")
	}
	for _, r := range s.state.Requests {
		if r.Status != "error" {
			t.Fatal("发送失败留下可授权状态")
		}
	}
}
func TestStorageFailureDoesNotAuthorize(t *testing.T) {
	s := testServer(t)
	r, e := s.create(Input{Title: "磁盘故障", TTL: 60})
	if e != nil {
		t.Fatal(e)
	}
	s.dir = filepath.Join(s.dir, "missing")
	if e = s.process(callback(t, r, s.state.Requests[r.ID].Token, 42, 42, r.MessageID, "a")); e == nil {
		t.Fatal("应报告持久化失败")
	}
	if !s.fault {
		t.Fatal("必须封锁后续读取")
	}
	body := strings.NewReader(`{"request_id":"` + r.ID + `"}`)
	w := httptest.NewRecorder()
	s.handler(w, httptest.NewRequest("POST", "/status", body))
	if w.Code == 200 || strings.Contains(w.Body.String(), `"approved"`) {
		t.Fatal("未落盘授权不得暴露")
	}
}
func TestExpiryAndFeedback(t *testing.T) {
	s := testServer(t)
	r, e := s.create(Input{Title: "到期", TTL: 60})
	if e != nil {
		t.Fatal(e)
	}
	s.state.Requests[r.ID].Expires = time.Now().Unix() - 1
	if e = s.maintain(); e != nil {
		t.Fatal(e)
	}
	if s.state.Requests[r.ID].Status != "expired" || !s.state.Requests[r.ID].Notified {
		t.Fatal("未过期或未反馈")
	}
}

func TestUnixRPC(t *testing.T) {
	s := testServer(t)
	sock := filepath.Join(s.dir, "control.sock")
	l, e := net.Listen("unix", sock)
	if e != nil {
		t.Fatal(e)
	}
	server := &http.Server{Handler: http.HandlerFunc(s.handler)}
	go server.Serve(l)
	t.Cleanup(func() { server.Close() })
	t.Setenv("ASK_HUMAN_DATA", s.dir)
	out, e := rpc("request", []byte(`{"title":"端到端请求","ttl":60}`))
	if e != nil {
		t.Fatal(e)
	}
	var r Request
	if e = json.Unmarshal(out, &r); e != nil || r.Status != "pending" || r.Token != "" {
		t.Fatalf("请求结果无效：%s", out)
	}
	s.mu.Lock()
	token := s.state.Requests[r.ID].Token
	s.mu.Unlock()
	if e = s.process(callback(t, r, token, 42, 42, r.MessageID, "a")); e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(Input{ID: r.ID})
	out, e = rpc("status", b)
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(out, &r); e != nil || r.Status != "approved" || r.Token != "" {
		t.Fatalf("回执结果无效：%s", out)
	}
}

func TestFeedbackRetryIsIdempotent(t *testing.T) {
	s := testServer(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: message is not modified"}`))
	}))
	defer api.Close()
	s.base = api.URL
	if e := s.api("editMessageText", map[string]any{}, nil); e != nil {
		t.Fatal(e)
	}
	if e := s.api("sendMessage", map[string]any{}, nil); e == nil {
		t.Fatal("不得忽略其他接口的错误")
	}
}

func TestWaitingHealthAndRecovery(t *testing.T) {
	s := testServer(t)
	r, e := s.create(Input{Title: "断线恢复", TTL: 600})
	if e != nil {
		t.Fatal(e)
	}
	query := func(path string) (int, map[string]any) {
		t.Helper()
		w := httptest.NewRecorder()
		s.handler(w, httptest.NewRequest("POST", path, strings.NewReader(`{"request_id":"`+r.ID+`"}`)))
		var out map[string]any
		if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
		return w.Code, out
	}
	for _, stamp := range []time.Time{{}, time.Now().Add(-91 * time.Second)} {
		s.lastPoll = stamp
		code, out := query("/status")
		if code != 503 || out["status"] != "error" || out["request_id"] != r.ID || !strings.Contains(out["error"].(string), "恢复后可再次 wait") {
			t.Fatalf("断线未明确报告：%v", out)
		}
		if s.state.Requests[r.ID].Status != "pending" {
			t.Fatal("断线不应结束请求")
		}
		b, e := os.ReadFile(filepath.Join(s.dir, "state.json"))
		if e != nil {
			t.Fatal(e)
		}
		var saved State
		if e = json.Unmarshal(b, &saved); e != nil {
			t.Fatal(e)
		}
		if saved.Requests[r.ID].Status != "pending" {
			t.Fatal("断线不应更改持久化状态")
		}
		if code, _ := query("/health"); code != 503 {
			t.Fatal("健康判断不一致")
		}
	}
	s.lastPoll = time.Now()
	if code, out := query("/status"); code != 200 || out["status"] != "pending" {
		t.Fatal("恢复后应继续等待")
	}
	if code, _ := query("/health"); code != 200 {
		t.Fatal("恢复后应健康")
	}
	s.lastPoll = time.Now().Add(-91 * time.Second)
	s.state.Requests[r.ID].Expires = time.Now().Unix() - 1
	if _, out := query("/status"); out["status"] != "expired" {
		t.Fatal("已过期结果应优先返回")
	}
}

func TestTerminalDecisionReadableWhileOffline(t *testing.T) {
	for _, decision := range []string{"a", "d"} {
		t.Run(decision, func(t *testing.T) {
			s := testServer(t)
			r, e := s.create(Input{Title: "已完成请求", TTL: 600})
			if e != nil {
				t.Fatal(e)
			}
			if e = s.process(callback(t, r, s.state.Requests[r.ID].Token, 42, 42, r.MessageID, decision)); e != nil {
				t.Fatal(e)
			}
			s.lastPoll = time.Now().Add(-time.Hour)
			w := httptest.NewRecorder()
			s.handler(w, httptest.NewRequest("POST", "/status", strings.NewReader(`{"request_id":"`+r.ID+`"}`)))
			var got Request
			if e = json.Unmarshal(w.Body.Bytes(), &got); e != nil {
				t.Fatal(e)
			}
			want := map[string]string{"a": "approved", "d": "denied"}[decision]
			if w.Code != 200 || got.Status != want {
				t.Fatalf("离线覆盖已持久化的决定：%s", w.Body.String())
			}
		})
	}
}

func TestWaitSecondsFitDuration(t *testing.T) {
	for arg, want := range map[string]int{"0": 0, "30": 30, "9223372036": 9223372036} {
		if method, got, err := parseArgs([]string{"wait", arg}); err != nil || method != "wait" || got != want {
			t.Fatal(arg, method, got, err)
		}
	}
	for _, arg := range []string{"9223372037", "9223372036854775807", "9223372036854775808", "-1", "1s", ""} {
		if _, _, err := parseArgs([]string{"wait", arg}); err == nil {
			t.Fatal(arg)
		}
	}
}

func TestCLIProcess(t *testing.T) {
	if os.Getenv("ASK_HUMAN_TEST_CLI") != "1" {
		return
	}
	os.Exit(Run([]string{"wait", "0"}, os.Stdin, os.Stdout))
}

func TestWaitExitCodesAcrossOutage(t *testing.T) {
	s := testServer(t)
	l, e := net.Listen("unix", filepath.Join(s.dir, "control.sock"))
	if e != nil {
		t.Fatal(e)
	}
	server := &http.Server{Handler: http.HandlerFunc(s.handler)}
	go server.Serve(l)
	t.Cleanup(func() { server.Close() })
	r, e := s.create(Input{Title: "CLI 故障回报", TTL: 600})
	if e != nil {
		t.Fatal(e)
	}
	check := func(want int, status string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestCLIProcess$")
		cmd.Env = append(os.Environ(), "ASK_HUMAN_TEST_CLI=1", "ASK_HUMAN_DATA="+s.dir)
		cmd.Stdin = strings.NewReader(`{"request_id":"` + r.ID + `"}`)
		out, err := cmd.CombinedOutput()
		code := 0
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				code = exit.ExitCode()
			} else {
				t.Fatal(err)
			}
		}
		var result map[string]any
		if e = json.Unmarshal(out, &result); e != nil {
			t.Fatalf("%v: %s", e, out)
		}
		if code != want || result["status"] != status {
			t.Fatalf("退出码 %d 输出 %s", code, out)
		}
	}
	check(3, "error")
	s.mu.Lock()
	s.lastPoll = time.Now()
	s.mu.Unlock()
	check(2, "pending")
	s.mu.Lock()
	s.lastPoll = time.Now().Add(-91 * time.Second)
	s.mu.Unlock()
	check(3, "error")
	if e = s.process(callback(t, r, s.state.Requests[r.ID].Token, 42, 42, r.MessageID, "a")); e != nil {
		t.Fatal(e)
	}
	check(0, "approved")
}

func TestLocalCredentialPaths(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "bot-token")
	identity := filepath.Join(dir, "identity.json")
	if e := os.WriteFile(token, []byte("offline-test-token"), 0600); e != nil {
		t.Fatal(e)
	}
	// 在发起网络请求之前验证本地文件已成功读取，错误绑定必须拒绝启动。
	if e := os.WriteFile(identity, []byte(`{"user_id":0,"chat_id":0}`), 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("ASK_HUMAN_DATA", filepath.Join(dir, "state"))
	t.Setenv("ASK_HUMAN_TOKEN_FILE", token)
	t.Setenv("ASK_HUMAN_IDENTITY_FILE", identity)
	if e := serve(); e == nil || !strings.Contains(e.Error(), "必须绑定正整数用户 ID") {
		t.Fatalf("未读取本地配置或未拒绝无效绑定：%v", e)
	}
	t.Setenv("ASK_HUMAN_TOKEN_FILE", "")
	if got := secretPath("ASK_HUMAN_TOKEN_FILE", "/run/secrets/bot_token"); got != "/run/secrets/bot_token" {
		t.Fatal("Docker 默认路径改变")
	}
}
