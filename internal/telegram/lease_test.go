package telegram

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/bridgewire"
)

func TestRenewNeverClaimsAndNeverRevives(t *testing.T) {
	s := testServer(t)
	a := hubAgent(t, s)
	first := hubSend(t, s, a, "first", "")
	second := hubSend(t, s, a, "second", "")
	in := HubInput{AgentID: a.ID, Owner: a.Owner, Agent: *a}
	renew := func() error {
		v, err := s.hubOperation("/v1/bridge/renew", in, true)
		if err == nil && v.(map[string]any)["message"] != nil {
			t.Fatal("续租领取了消息")
		}
		return err
	}
	if _, err := s.hubOperation("/v1/bridge/renew", in, false); err == nil {
		t.Fatal("普通 API 凭据不得续租")
	}
	a.LastSeen -= 10
	before := a.LastSeen
	in.Agent.Session = "changed"
	if renew() == nil || a.LastSeen != before {
		t.Fatal("替换后的会话续租成功")
	}
	in.Agent = *a
	if err := renew(); err != nil || a.LastSeen <= before || first.Status != "queued" || second.Status != "queued" {
		t.Fatal("续租改变队列", err)
	}
	if tickAgent(t, s, a)["message"].(Delivery).ID != first.ID {
		first, second = second, first
	}
	in.ID = second.ID
	if !errors.Is(renew(), bridgewire.ErrClaim) {
		t.Fatal("错误的消息 ID 获得续租")
	}
	in.ID = first.ID
	first.Claimed -= 49
	if err := renew(); err != nil {
		t.Fatal(err)
	}
	first.Claimed -= 36 // 投递总时长超过原来的 60 秒，最近一次续租仍有效。
	s.expireDeliveries()
	if first.Status != "dispatching" || tickAgent(t, s, a)["message"] != nil || second.Status != "queued" {
		t.Fatal("在途消息未被保护")
	}
	first.renewed -= 61
	if !errors.Is(renew(), bridgewire.ErrClaim) {
		t.Fatal("过期的领取被复活")
	}
	s.expireDeliveries()
	if first.Status != "uncertain" || !errors.Is(renew(), bridgewire.ErrClaim) {
		t.Fatal("不确定投递被续租")
	}
	if tickAgent(t, s, a)["message"].(Delivery).ID != second.ID {
		t.Fatal("旧消息重复领取")
	}
	second.Claimed = time.Now().Unix() - 151
	second.renewed = time.Now().Unix()
	s.expireDeliveries()
	if second.Status != "uncertain" {
		t.Fatal("失控的续租无限延长在途状态")
	}
}

func TestLeaseTakeoverRejectsStaleOwner(t *testing.T) {
	s := testServer(t)
	a := hubAgent(t, s)
	m := hubSend(t, s, a, "during", "")
	tickAgent(t, s, a)
	old := HubInput{AgentID: a.ID, Owner: a.Owner, Agent: *a, ID: m.ID, Outcome: "delivered"}
	next := *a
	next.Owner = strings.Repeat("n", 32)
	if _, err := s.register(next); !errors.Is(err, bridgewire.ErrBusy) {
		t.Fatal("新入口抢占了活跃租约")
	}
	a.LastSeen = time.Now().Unix() - agentLease - 1
	active, err := s.register(next)
	if err != nil || active.ID != old.AgentID {
		t.Fatal("未能恢复原会话", err)
	}
	for _, op := range []string{"tick", "renew", "report", "disconnect", "ack", "reply", "update"} {
		if _, err := s.hubOperation("/v1/bridge/"+op, old, true); !errors.Is(err, bridgewire.ErrLost) {
			t.Fatalf("旧入口 %s 仍有权限: %v", op, err)
		}
	}
	if tickAgent(t, s, active)["message"] != nil || m.Status != "dispatching" {
		t.Fatal("换手造成重复领取")
	}
	m.Claimed -= 61
	if tickAgent(t, s, active)["message"] != nil || m.Status != "uncertain" {
		t.Fatal("换手后重发了没有回执的投递")
	}
	current := HubInput{AgentID: active.ID, Owner: active.Owner, Agent: *active}
	if _, err := s.hubOperation("/v1/bridge/disconnect", current, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.tick(current); !errors.Is(err, bridgewire.ErrLost) {
		t.Fatal("断开的入口又被迟到的 tick 激活")
	}
}

func TestRestartDropsLeaseProgressAndDoesNotReplay(t *testing.T) {
	s := testServer(t)
	a := hubAgent(t, s)
	m := hubSend(t, s, a, "restart", "")
	tickAgent(t, s, a)
	in := HubInput{AgentID: a.ID, Owner: a.Owner, Agent: *a, ID: m.ID}
	if _, err := s.hubOperation("/v1/bridge/renew", in, true); err != nil {
		t.Fatal(err)
	}
	s.resetLeases()
	if m.Status != "uncertain" || a.LastSeen != 0 || m.renewed != 0 {
		t.Fatal("重启保留了投递权")
	}
	if _, err := s.hubOperation("/v1/bridge/renew", in, true); !errors.Is(err, errExpired) || a.LastSeen != 0 || m.renewed != 0 {
		t.Fatal("旧心跳恢复了在途消息", err)
	}
	other := in
	other.Owner = "fixture-other-owner-00000000"
	if _, err := s.hubOperation("/v1/bridge/renew", other, true); !errors.Is(err, bridgewire.ErrLost) {
		t.Fatal("没有识别已换手的连接", err)
	}
	if got := tickAgent(t, s, a); got["message"] != nil || m.Status != "uncertain" {
		t.Fatal("重新登记后重投")
	}
}

func TestLinkSamplesSeparateClientsAndExcludeSecrets(t *testing.T) {
	s := testServer(t)
	s.bridgeToken = "bridge"
	s.apiToken = "api"
	a := hubAgent(t, s)
	protocol := strconv.Itoa(bridgewire.Protocol)
	do := func(path, token string, front int, input HubInput, expected int) map[string]any {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set(bridgewire.ProtocolHeader, protocol)
		r.Header.Set(bridgewire.FrontHeader, strconv.Itoa(front))
		r.Header.Set(bridgewire.WorkerHeader, strconv.Itoa(front+100))
		w := httptest.NewRecorder()
		s.hubHandler(w, r)
		if w.Code != expected {
			t.Fatalf("%s 返回 %d 预期 %d", path, w.Code, expected)
		}
		if strings.Contains(w.Body.String(), a.Owner) || strings.Contains(w.Body.String(), "fixture-private-") {
			t.Fatal("泄漏连接凭据")
		}
		var reply map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	in := HubInput{Agent: *a}
	for _, protocol = range []string{"", "0"} {
		if r := do("/v1/bridge/register", "bridge", 101, in, 409); r["code"] != "version_mismatch" || len(s.links) != 0 {
			t.Fatal("接受了不同版本的接入进程", r)
		}
	}
	do("/v1/agents", "api", 0, HubInput{}, 409)
	protocol = "" // 其他本机程序不必带协议号
	do("/v1/agents", "api", 0, HubInput{}, 200)
	protocol = strconv.Itoa(bridgewire.Protocol)
	do("/v1/bridge/register", "bridge", 101, in, 200)
	in.Agent.Owner = "fixture-private-other-connection"
	for i := 102; i <= 104; i++ {
		if do("/v1/bridge/register", "bridge", i, in, 409)["code"] != "owner_busy" {
			t.Fatal("应提示已有有效租约")
		}
	}
	do("/v1/bridge/renew", "api", 999, in, 403)
	if _, exists := do("/v1/agents", "api", 0, HubInput{}, 200)["links"]; exists {
		t.Fatal("普通清单不应附带诊断")
	}
	links := do("/v1/agents?links=1", "api", 0, HubInput{}, 200)["links"].([]any)
	if len(links) != 4 {
		t.Fatal("入口计数错误", links)
	}
	for _, raw := range links {
		row := raw.(map[string]any)
		front := int(row["stdio_pid"].(float64))
		if len(row) != 5 || row["agent_id"] != a.ID || int(row["worker_pid"].(float64)) != front+100 ||
			(front == 101 && row["role"] != "owner") || (front != 101 && row["role"] != "standby") {
			t.Fatal(row)
		}
	}
	s.state.Hub.Agents[a.ID].LastSeen = 0
	do("/v1/bridge/register", "bridge", 102, in, 200)
	for _, link := range s.linkSamples(time.Now()) {
		if link.Front == 101 && link.Role != "lost" {
			t.Fatal("旧入口未被标记失权")
		}
	}
	if len(s.linkSamples(time.Now().Add(6*time.Minute))) != 0 {
		t.Fatal("退出入口没有过期")
	}
	data, err := json.Marshal(s.state)
	if err != nil || bytes.Contains(data, []byte("stdio_pid")) || bytes.Contains(data, []byte("worker_pid")) {
		t.Fatal("诊断数据被写进持久化状态")
	}
}
