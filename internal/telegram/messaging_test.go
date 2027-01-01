package telegram

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/bridgewire"
)

func hubAgent(t *testing.T, s *Server) *AgentRecord {
	t.Helper()
	s.initHub()
	a, e := s.register(AgentRecord{Name: "test-agent", Host: "host", Server: "server", Session: "session", Kind: "codex", Owner: strings.Repeat("o", 32), WorkspaceID: "w1", Workspace: "Test", TabID: "w1:t1", Tab: "test", Pane: "w1:p1", State: "idle"})
	if e != nil {
		t.Fatal(e)
	}
	return a
}
func hubSend(t *testing.T, s *Server, a *AgentRecord, key, mode string) *Delivery {
	t.Helper()
	m, e := s.enqueue(HubInput{Target: a.Name, Text: "test", ClientKey: key, Mode: mode}, "local-api", false)
	if e != nil {
		t.Fatal(e)
	}
	return m
}
func tickAgent(t *testing.T, s *Server, a *AgentRecord) map[string]any {
	t.Helper()
	v, e := s.tick(HubInput{AgentID: a.ID, Owner: a.Owner, Agent: *a})
	if e != nil {
		t.Fatal(e)
	}
	return v.(map[string]any)
}
func TestHubSessionBindingAndReconnect(t *testing.T) {
	s := testServer(t)
	a := hubAgent(t, s)
	m := hubSend(t, s, a, "one", "")
	other := *a
	other.Session = "other"
	if _, e := s.register(other); e == nil {
		t.Fatal("same name replaced session")
	}
	other = *a
	other.Owner = strings.Repeat("x", 32)
	if _, e := s.register(other); e == nil {
		t.Fatal("active owner replaced")
	}
	a.Name = "renamed"
	a.LastSeen = 0
	b := other
	b.Name = "test-agent"
	b.Session = "different"
	if _, e := s.register(b); e != nil {
		t.Fatal(e)
	}
	replacement, e := s.register(other)
	if e != nil {
		t.Fatal(e)
	}
	if replacement.ID != a.ID || replacement.Name != "renamed" || m.Target != a.ID {
		t.Fatal("lost stable binding")
	}
	if _, e = s.own(HubInput{AgentID: a.ID, Owner: a.Owner}); e == nil {
		t.Fatal("old owner retained access")
	}
}
func TestHubSchedulingIdempotencyAndReceipts(t *testing.T) {
	s := testServer(t)
	a := hubAgent(t, s)
	idle := hubSend(t, s, a, "idle", "")
	now := hubSend(t, s, a, "now", "immediate")
	duplicate := hubSend(t, s, a, "idle", "")
	if duplicate.ID != idle.ID {
		t.Fatal("duplicate enqueued")
	}
	if _, e := s.enqueue(HubInput{Target: a.ID, Text: "changed", ClientKey: "idle"}, "local-api", false); e == nil {
		t.Fatal("conflict accepted")
	}
	a.State = "blocked"
	if tickAgent(t, s, a)["message"] != nil {
		t.Fatal("sent to blocked UI")
	}
	a.State = "working"
	r := tickAgent(t, s, a)
	if r["message"].(Delivery).ID != now.ID || idle.Status != "queued" {
		t.Fatal("idle message dispatched while working")
	}
	if tickAgent(t, s, a)["message"] != nil {
		t.Fatal("parallel claim")
	}
	own := HubInput{AgentID: a.ID, Owner: a.Owner, ID: now.ID}
	if _, e := s.hubOperation("/v1/bridge/ack", own, true); e != nil {
		t.Fatal(e)
	}
	own.Outcome = "delivered"
	if _, e := s.hubOperation("/v1/bridge/report", own, true); e != nil {
		t.Fatal(e)
	}
	if now.Status != "acknowledged" {
		t.Fatal("late report downgraded ack")
	}
	own.Text = "done"
	own.Complete = true
	if _, e := s.hubOperation("/v1/bridge/reply", own, true); e != nil {
		t.Fatal(e)
	}
	if now.Status != "completed" {
		t.Fatal("missing completed")
	}
	a.State = "idle"
	a.Paused = true
	if tickAgent(t, s, a)["message"] != nil {
		t.Fatal("paused dispatched")
	}
	a.Paused = false
	if tickAgent(t, s, a)["message"].(Delivery).ID != idle.ID {
		t.Fatal("idle not awakened")
	}
}
func TestHubExpiryDurableAndUncertainNotRetried(t *testing.T) {
	s := testServer(t)
	a := hubAgent(t, s)
	m := hubSend(t, s, a, "expired", "")
	m.Expires = time.Now().Unix() - 1
	a.State = "blocked"
	tickAgent(t, s, a)
	b, e := os.ReadFile(filepath.Join(s.dir, "state.json"))
	if e != nil {
		t.Fatal(e)
	}
	var st State
	if e = json.Unmarshal(b, &st); e != nil {
		t.Fatal(e)
	}
	if st.Hub.Messages[m.ID].Status != "expired" {
		t.Fatal("expiry not persisted")
	}
	m = hubSend(t, s, a, "uncertain", "")
	a.State = "idle"
	tickAgent(t, s, a)
	m.Claimed = time.Now().Unix() - 61
	if tickAgent(t, s, a)["message"] != nil || m.Status != "uncertain" {
		t.Fatal("ambiguous send retried")
	}
}
func TestHubHTTPAuthAndBoundaries(t *testing.T) {
	s := testServer(t)
	hubAgent(t, s)
	s.apiToken = "api"
	s.bridgeToken = "bridge"
	for _, tc := range []struct {
		token, path, body, origin string
		code                      int
	}{
		{"", "/v1/agents", "{}", "", 401}, {"api", "/v1/agents", "{}", "https://evil.test", 403},
		{"api", "/v1/bridge/register", "{}", "", 403}, {"api", "/v1/agents", "{\"oops\":true}", "", 400},
		{"api", "/v1/agents", "{}", "", 200}, {"bridge", "/v1/agents", "{}", "", 200},
	} {
		r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		r.Header.Set("Authorization", "Bearer "+tc.token)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		s.hubHandler(w, r)
		if w.Code != tc.code {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body.String())
		}
		if !bridgewire.CurrentProtocol(w.Header().Get(bridgewire.ProtocolHeader)) {
			t.Fatal("拒绝请求时没有报告协议号", tc.code)
		}
		if strings.Contains(w.Body.String(), `"owner"`) {
			t.Fatal("owner leaked")
		}
	}
}
func menuClick(t *testing.T, s *Server, action string, uid int64) Update {
	t.Helper()
	m := s.state.Hub.Menu
	u := callback(t, Request{}, "", uid, 42, m.MessageID, "")
	u.Callback.Data = "ui:" + m.Nonce + ":" + action
	return u
}
func TestTelegramMenuAuthorizationAndReplay(t *testing.T) {
	s := testServer(t)
	a := hubAgent(t, s)
	a.Kind = "claude"
	s.modesMenu(a.ID)
	s.state.Hub.Menu.MessageID = 100
	bad := menuClick(t, s, "mode:immediate", 43)
	s.menuCallback(bad)
	if s.state.Hub.Menu.Phase != "" {
		t.Fatal("unauthorized menu changed")
	}
	s.menuCallback(menuClick(t, s, "mode:immediate", 42))
	s.state.Hub.Menu.MessageID = 101
	var u Update
	json.Unmarshal([]byte(`{"update_id":200,"message":{"message_id":5,"from":{"id":42},"chat":{"id":42,"type":"private"},"text":"hello"}}`), &u)
	s.hubMessage(u)
	if s.state.Hub.Menu.Phase != "confirm" {
		t.Fatal("no confirmation")
	}
	s.state.Hub.Menu.MessageID = 102
	click := menuClick(t, s, "send", 42)
	click.ID = 201
	s.menuCallback(click)
	if len(s.state.Hub.Messages) != 1 {
		t.Fatal("not enqueued")
	}
	for _, m := range s.state.Hub.Messages {
		if !m.AllowInterrupt || !m.Notify || m.Source != "telegram-user" {
			t.Fatal("incorrect provenance")
		}
	}
	s.menuCallback(click)
	if len(s.state.Hub.Messages) != 1 {
		t.Fatal("stale button replayed")
	}
}

func TestHubListenerLoopbackAndCredentials(t *testing.T) {
	s := testServer(t)
	t.Setenv("ASK_HUMAN_CONTAINER", "")
	t.Setenv("ASK_HUMAN_HTTP_ADDR", "0.0.0.0:0")
	if l, e := s.listenHub(); e == nil {
		l.Close()
		t.Fatal("host accepted public listener")
	}
	for _, name := range []string{"api", "bridge"} {
		p := filepath.Join(t.TempDir(), name)
		if e := os.WriteFile(p, []byte(strings.Repeat(name, 16)), 0600); e != nil {
			t.Fatal(e)
		}
		env := "ASK_HUMAN_API_TOKEN_FILE"
		if name == "bridge" {
			env = "ASK_HUMAN_BRIDGE_TOKEN_FILE"
		}
		t.Setenv(env, p)
	}
	t.Setenv("ASK_HUMAN_HTTP_ADDR", "127.0.0.1:0")
	l, e := s.listenHub()
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	if !strings.HasPrefix(l.Addr().String(), "127.0.0.1:") {
		t.Fatal("non-loopback listener")
	}
}

func TestInvalidAgentUpdateIsAtomic(t *testing.T) {
	s := testServer(t)
	a := hubAgent(t, s)
	before := *a
	description := strings.Repeat("x", 1001)
	paused := true
	_, err := s.hubOperation("/v1/bridge/update", HubInput{
		AgentID: a.ID, Owner: a.Owner, Name: "new-name", Description: &description, Paused: &paused,
	}, true)
	if err == nil {
		t.Fatal("invalid description accepted")
	}
	if *a != before {
		t.Fatal("rejected update changed agent")
	}
}

func TestRecentMessagesOrderAndPrivacy(t *testing.T) {
	s := testServer(t)
	a := hubAgent(t, s)
	for _, key := range []string{"one", "two", "three"} {
		m := hubSend(t, s, a, key, "")
		m.ID = key
		m.Created = 100
		m.ClaimOwner = "private-owner"
	}
	first := s.recentMessages(2)
	if len(first) != 2 || first[0].ID != "two" || first[1].ID != "three" {
		t.Fatalf("unstable order: %+v", first)
	}
	for _, m := range first {
		if m.ClaimOwner != "" {
			t.Fatal("claim owner leaked")
		}
	}
}

func TestMessageTextUTF16Boundary(t *testing.T) {
	for _, tc := range []struct {
		text  string
		valid bool
	}{
		{" \n\t", false}, {strings.Repeat("a", 3000), true}, {strings.Repeat("a", 3001), false},
		{strings.Repeat("😀", 1500), true}, {strings.Repeat("😀", 1501), false},
	} {
		if validMessageText(tc.text) != tc.valid {
			t.Fatalf("incorrect UTF-16 boundary for %d bytes", len(tc.text))
		}
	}
}
func TestHubRegisterAgentKinds(t *testing.T) {
	s := testServer(t)
	s.initHub()
	for i, kind := range []string{"claude", "codex", "devin", "vim"} {
		_, e := s.register(AgentRecord{Name: "kind-" + kind, Host: "host", Server: "server", Session: "s" + kind, Kind: kind, Owner: strings.Repeat("o", 32), WorkspaceID: "w1", TabID: "t1", Pane: "p1"})
		if (e == nil) != (i < 3) {
			t.Fatalf("kind %s: unexpected result %v", kind, e)
		}
	}
}
