package telegram

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/ljh740/outrider/internal/bridgewire"
)

const agentLease = bridgewire.LeaseSeconds

var agentNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

type AgentRecord struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Host        string `json:"host"`
	Server      string `json:"server"`
	Session     string `json:"session"`
	Kind        string `json:"kind"`
	WorkspaceID string `json:"workspace_id"`
	Workspace   string `json:"workspace"`
	TabID       string `json:"tab_id"`
	Tab         string `json:"tab"`
	Pane        string `json:"pane"`
	Cwd         string `json:"cwd"`
	State       string `json:"state"`
	LastSeen    int64  `json:"last_seen"`
	Owner       string `json:"owner,omitempty"`
	Paused      bool   `json:"paused"`
}
type Delivery struct {
	ID             string `json:"id"`
	Target         string `json:"target"`
	Text           string `json:"text"`
	Mode           string `json:"mode"`
	AllowInterrupt bool   `json:"allow_interrupt"`
	Source         string `json:"source"`
	ClientKey      string `json:"client_message_id"`
	Status         string `json:"status"`
	Note           string `json:"note,omitempty"`
	Reply          string `json:"reply,omitempty"`
	Created        int64  `json:"created_at"`
	Expires        int64  `json:"expires_at"`
	Claimed        int64  `json:"claimed_at,omitempty"`
	renewed        int64  // 在途投递的最近一次续租，不持久化；重启仍转为 uncertain
	ClaimOwner     string `json:"claim_owner,omitempty"`
	Notify         bool   `json:"notify_telegram"`
}
type HubState struct {
	Agents   map[string]*AgentRecord `json:"agents"`
	Messages map[string]*Delivery    `json:"messages"`
	Menu     *MenuState              `json:"menu,omitempty"`
	Outbox   []*HubNotice            `json:"outbox,omitempty"`
}
type HubInput struct {
	Agent          AgentRecord `json:"agent"`
	AgentID        string      `json:"agent_id"`
	Owner          string      `json:"owner"`
	Target         string      `json:"target"`
	Text           string      `json:"text"`
	Name           string      `json:"name"`
	Description    *string     `json:"description"`
	Paused         *bool       `json:"paused"`
	Mode           string      `json:"mode"`
	AllowInterrupt bool        `json:"allow_interrupt"`
	ClientKey      string      `json:"client_message_id"`
	TTL            int64       `json:"ttl"`
	ID             string      `json:"message_id"`
	Outcome        string      `json:"outcome"`
	Note           string      `json:"note"`
	Complete       bool        `json:"complete"`
}

func (s *Server) initHub() {
	if s.state.Hub == nil {
		s.state.Hub = &HubState{}
	}
	h := s.state.Hub
	if h.Agents == nil {
		h.Agents = map[string]*AgentRecord{}
	}
	if h.Messages == nil {
		h.Messages = map[string]*Delivery{}
	}
}
func agentPublic(a *AgentRecord) AgentRecord { v := *a; v.Owner = ""; return v }

func (s *Server) resetLeases() {
	s.initHub()
	s.links = nil
	for _, a := range s.state.Hub.Agents {
		a.LastSeen = 0
		a.State = "offline"
	}
	for _, m := range s.state.Hub.Messages {
		if m.Status == "dispatching" {
			m.Status = "uncertain"
			m.renewed = 0
			m.Note = "服务重启时投递结果未知，不自动重发"
		}
	}
}

func deliveryPublic(m *Delivery) Delivery { v := *m; v.ClaimOwner = ""; return v }
func deliveryResult(m *Delivery) map[string]any {
	return map[string]any{"status": "ok", "message": deliveryPublic(m)}
}
func validMessageText(text string) bool {
	return strings.TrimSpace(text) != "" && len(utf16.Encode([]rune(text))) <= 3000
}
func (s *Server) recentMessages(limit int) []Delivery {
	out := []Delivery{}
	for _, m := range s.state.Hub.Messages {
		out = append(out, deliveryPublic(m))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Created == out[j].Created {
			return out[i].ID > out[j].ID
		}
		return out[i].Created > out[j].Created
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
func (s *Server) agents() []AgentRecord {
	out := []AgentRecord{}
	for _, a := range s.state.Hub.Agents {
		v := agentPublic(a)
		if time.Now().Unix()-v.LastSeen > agentLease {
			v.State = "offline"
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
func (s *Server) boundAgent(a AgentRecord) *AgentRecord {
	for _, old := range s.state.Hub.Agents {
		if old.Host == a.Host && old.Server == a.Server && old.Session == a.Session && old.Kind == a.Kind {
			return old
		}
	}
	return nil
}

func (s *Server) register(a AgentRecord) (*AgentRecord, error) {
	if !agentNamePattern.MatchString(a.Name) || len(a.Owner) < 24 || a.Host == "" || a.Server == "" || a.Session == "" || a.Pane == "" || a.WorkspaceID == "" || a.TabID == "" || (a.Kind != "claude" && a.Kind != "codex" && a.Kind != "devin") {
		return nil, errors.New("无效的已验证 agent 身份或名称")
	}
	if len(a.Description) > 1000 || len(a.Host) > 255 || len(a.Server) > 128 || len(a.Session) > 256 {
		return nil, errors.New("agent 元数据过长")
	}
	h := s.state.Hub
	existing := s.boundAgent(a)
	if existing != nil && existing.Owner != a.Owner && time.Now().Unix()-existing.LastSeen <= agentLease {
		return nil, bridgewire.ErrBusy
	}
	if existing != nil {
		a.Name = existing.Name
	}
	for _, old := range h.Agents {
		if old.Name == a.Name && (existing == nil || old.ID != existing.ID) {
			return nil, errors.New("名称已被另一会话占用；请使用其他名称")
		}
	}
	if existing != nil {
		// 重连只接回相同 server/session，绝不把旧消息绑定到同名新会话。
		a.ID = existing.ID
		a.Name = existing.Name
		a.Description = existing.Description
		a.Paused = existing.Paused
	} else {
		a.ID = "a_" + random(6)
	}
	a.LastSeen = time.Now().Unix()
	h.Agents[a.ID] = &a
	if e := s.commit(); e != nil {
		return nil, e
	}
	if existing != nil && existing.Owner != a.Owner {
		s.retireOwner(a.ID)
	}
	return &a, nil
}
func (s *Server) own(in HubInput) (*AgentRecord, error) {
	a := s.state.Hub.Agents[in.AgentID]
	if a == nil || in.Owner == "" || subtle.ConstantTimeCompare([]byte(a.Owner), []byte(in.Owner)) != 1 {
		return nil, bridgewire.ErrLost
	}
	return a, nil
}
func (s *Server) target(name string) *AgentRecord {
	if a := s.state.Hub.Agents[name]; a != nil {
		return a
	}
	for _, a := range s.state.Hub.Agents {
		if a.Name == name {
			return a
		}
	}
	return nil
}
func (s *Server) enqueue(in HubInput, source string, notify bool) (*Delivery, error) {
	a := s.target(in.Target)
	if a == nil {
		return nil, errors.New("找不到目标 agent")
	}
	if in.Mode == "" {
		in.Mode = "when_idle"
	}
	if in.Mode != "when_idle" && in.Mode != "immediate" {
		return nil, errors.New("mode 必须为 when_idle 或 immediate")
	}
	if in.Mode == "immediate" && a.Kind == "claude" && !in.AllowInterrupt {
		return nil, errors.New("Claude 立即模式可能中断工具，必须明确 allow_interrupt=true")
	}
	if !validMessageText(in.Text) {
		return nil, errors.New("正文不能为空且不能超过 3000 个 UTF-16 单位")
	}
	if len(in.ClientKey) < 1 || len(in.ClientKey) > 128 {
		return nil, errors.New("必须提供 1–128 字节 client_message_id")
	}
	if in.TTL == 0 {
		in.TTL = 86400
	}
	if in.TTL < 1 || in.TTL > 604800 {
		return nil, errors.New("ttl 必须为 1–604800 秒")
	}
	for _, m := range s.state.Hub.Messages {
		if m.ClientKey == in.ClientKey && m.Source == source {
			if m.Target != a.ID || m.Text != in.Text || m.Mode != in.Mode || m.AllowInterrupt != in.AllowInterrupt {
				return nil, errors.New("client_message_id 已用于不同内容")
			}
			return m, nil
		}
	}
	if len(s.state.Hub.Messages) >= 10000 {
		return nil, errors.New("消息存储已达上限，请先归档历史")
	}
	m := &Delivery{ID: "m_" + random(8), Target: a.ID, Text: in.Text, Mode: in.Mode, AllowInterrupt: in.AllowInterrupt, Source: source, ClientKey: in.ClientKey, Status: "queued", Created: time.Now().Unix(), Expires: time.Now().Unix() + in.TTL, Notify: notify}
	s.state.Hub.Messages[m.ID] = m
	return m, nil
}
func (s *Server) deliveryNotice(m *Delivery) {
	if !m.Notify {
		return
	}
	a := s.state.Hub.Agents[m.Target]
	name := m.Target
	if a != nil {
		name = a.Name
	}
	text := fmt.Sprintf("消息 %s → %s\n状态：%s", m.ID, name, m.Status)
	if m.Note != "" {
		text += "\n" + m.Note
	}
	if m.Reply != "" {
		text += "\n回复：\n" + m.Reply
	}
	s.notice(text, nil, "")
}

// 失去回报 60 秒仍按原有规则处理。允许持有者在等待 hc 草稿（最长 90 秒）
// 时续期，整次投递最多保留 90 + 60 秒，避免挂死的调用无限占用。
func (m *Delivery) claimExpired(now int64) bool {
	return now-max(m.Claimed, m.renewed) > bridgewire.ReceiptSeconds || now-m.Claimed > bridgewire.MaxDispatchSeconds
}

func (s *Server) expireDeliveries() bool {
	changed := false
	now := time.Now().Unix()
	for _, m := range s.state.Hub.Messages {
		if m.Status == "queued" && now >= m.Expires {
			m.Status = "expired"
			changed = true
			s.deliveryNotice(m)
		}
		if m.Status == "dispatching" && m.claimExpired(now) {
			m.Status = "uncertain"
			changed = true
			m.Note = "投递回执超时，避免重复执行，不自动重发"
			s.deliveryNotice(m)
		}
	}
	return changed
}

// refresh 只验证连接并刷新租约，绝不从队列中领取消息。
func (s *Server) refresh(in HubInput, message string) (*AgentRecord, error) {
	a, e := s.own(in)
	if e != nil {
		return nil, e
	}
	live := in.Agent
	if live.Host != a.Host || live.Server != a.Server || live.Session != a.Session || live.Kind != a.Kind || live.Pane == "" || live.WorkspaceID == "" || live.TabID == "" {
		return nil, errors.New("实际会话身份变化，必须重新注册")
	}
	now := time.Now().Unix()
	if message != "" {
		m := s.state.Hub.Messages[message]
		if m == nil || m.Status != "dispatching" || m.Target != a.ID || m.ClaimOwner != a.Owner || m.claimExpired(now) {
			return nil, bridgewire.ErrClaim
		}
		m.renewed = now
	}
	a.WorkspaceID = live.WorkspaceID
	a.Workspace = live.Workspace
	a.TabID = live.TabID
	a.Tab = live.Tab
	a.Pane = live.Pane
	a.Cwd = live.Cwd
	a.State = live.State
	a.LastSeen = now
	return a, nil
}

func (s *Server) tick(in HubInput) (any, error) {
	a, e := s.refresh(in, "")
	if e != nil {
		return nil, e
	}
	if s.expireDeliveries() {
		if e := s.commit(); e != nil {
			return nil, e
		}
	}
	messages := []*Delivery{}
	for _, m := range s.state.Hub.Messages {
		if m.Target == a.ID {
			if m.Status == "dispatching" {
				return map[string]any{"status": "ok", "agent": agentPublic(a)}, nil
			}
			if m.Status == "queued" {
				messages = append(messages, m)
			}
		}
	}
	sort.Slice(messages, func(i, j int) bool {
		if messages[i].Created == messages[j].Created {
			return messages[i].ID < messages[j].ID
		}
		return messages[i].Created < messages[j].Created
	})
	if !a.Paused && (a.State == "idle" || a.State == "done" || a.State == "working") {
		for _, m := range messages {
			if m.Mode == "when_idle" && a.State == "working" {
				continue
			}
			m.Status = "dispatching"
			m.Claimed = time.Now().Unix()
			m.renewed = 0
			m.ClaimOwner = a.Owner
			if e = s.commit(); e != nil {
				return nil, e
			}
			return map[string]any{"status": "ok", "agent": agentPublic(a), "message": deliveryPublic(m)}, nil
		}
	}
	// 心跳不单独刷盘；重启后所有租约均清空，必须重新验证。
	return map[string]any{"status": "ok", "agent": agentPublic(a)}, nil
}

// errExpired 不带失权分类码，客户端保留连接，等下一次 tick。
var errExpired = errors.New("连接已过期，等待下一次轮询重新验证")

func (s *Server) hubOperation(path string, in HubInput, bridge bool) (any, error) {
	s.initHub()
	if s.fault {
		return nil, errors.New("状态存储故障")
	}
	if strings.HasPrefix(path, "/v1/bridge/") && !bridge {
		return nil, errors.New("该接口只允许本机 MCP 接入进程")
	}
	switch path {
	case "/v1/agents":
		return map[string]any{"status": "ok", "agents": s.agents()}, nil
	case "/v1/messages/send":
		m, e := s.enqueue(in, "local-api", false)
		if e != nil {
			return nil, e
		}
		if e = s.commit(); e != nil {
			return nil, e
		}
		return deliveryResult(m), nil
	case "/v1/messages/get":
		m := s.state.Hub.Messages[in.ID]
		if m == nil {
			return nil, errors.New("消息不存在")
		}
		return deliveryResult(m), nil
	case "/v1/messages/list":
		return map[string]any{"status": "ok", "messages": s.recentMessages(100)}, nil
	case "/v1/bridge/register":
		a, e := s.register(in.Agent)
		if e != nil {
			return nil, e
		}
		return map[string]any{"status": "ok", "agent": agentPublic(a)}, nil
	case "/v1/bridge/renew":
		// 纯续租不能复活已经过期或重启前的连接，须由 tick 重新验证完整身份。
		// 过期不等于失权：归属没有变，同时在途的 tick 仍会恢复这条连接。若在这里答复失权，
		// 客户端会作废它并改用新身份登记，被自己刚恢复的连接挡住，领走的消息也没有人回报。
		a, err := s.own(in)
		if err != nil {
			return nil, err
		}
		if time.Now().Unix()-a.LastSeen > agentLease {
			return nil, errExpired
		}
		if _, err := s.refresh(in, in.ID); err != nil {
			return nil, err
		}
		return map[string]any{"status": "ok"}, nil
	case "/v1/bridge/tick":
		return s.tick(in)
	case "/v1/bridge/update":
		a, e := s.own(in)
		if e != nil {
			return nil, e
		}
		updated := *a
		if in.Name != "" {
			if !agentNamePattern.MatchString(in.Name) {
				return nil, errors.New("名称格式无效")
			}
			for _, other := range s.state.Hub.Agents {
				if other.ID != a.ID && other.Name == in.Name {
					return nil, errors.New("名称已占用")
				}
			}
			updated.Name = in.Name
		}
		if in.Description != nil {
			if len(*in.Description) > 1000 {
				return nil, errors.New("描述过长")
			}
			updated.Description = *in.Description
		}
		if in.Paused != nil {
			updated.Paused = *in.Paused
		}
		*a = updated
		if e = s.commit(); e != nil {
			return nil, e
		}
		return map[string]any{"status": "ok", "agent": agentPublic(a)}, nil
	case "/v1/bridge/disconnect":
		a, e := s.own(in)
		if e != nil {
			return nil, e
		}
		a.LastSeen = 0
		a.State = "offline"
		a.Owner = ""
		s.retireOwner(a.ID)
		return map[string]string{"status": "ok"}, s.commit()
	case "/v1/bridge/report", "/v1/bridge/ack", "/v1/bridge/reply":
		a, e := s.own(in)
		if e != nil {
			return nil, e
		}
		m := s.state.Hub.Messages[in.ID]
		if m == nil || m.Target != a.ID {
			return nil, errors.New("消息不属于当前会话")
		}
		switch path {
		case "/v1/bridge/report":
			if m.ClaimOwner != in.Owner {
				return nil, bridgewire.ErrClaim
			}
			if m.Status != "dispatching" {
				return deliveryResult(m), nil
			}
			if in.Outcome == "defer" {
				m.Status = "queued"
				m.Claimed = 0
				m.renewed = 0
				m.ClaimOwner = ""
			} else if in.Outcome == "delivered" || in.Outcome == "uncertain" || in.Outcome == "failed" {
				m.Status = in.Outcome
			} else {
				return nil, errors.New("无效投递结果")
			}
			m.Note = truncate(in.Note, 300)
			if in.Outcome != "defer" {
				s.deliveryNotice(m)
			}
		case "/v1/bridge/ack":
			if m.Status == "dispatching" || m.Status == "delivered" || m.Status == "uncertain" {
				m.Status = "acknowledged"
				m.Note = "目标会话已确认收到"
				s.deliveryNotice(m)
			} else if m.Status != "acknowledged" && m.Status != "completed" {
				return nil, errors.New("消息尚未投递或已结束")
			}
		case "/v1/bridge/reply":
			if m.Status != "dispatching" && m.Status != "delivered" && m.Status != "uncertain" && m.Status != "acknowledged" && m.Status != "completed" {
				return nil, errors.New("消息尚未投递")
			}
			if !validMessageText(in.Text) {
				return nil, errors.New("回复不能为空或超过长度限制")
			}
			if m.Status == "completed" {
				if m.Reply == in.Text {
					return deliveryResult(m), nil
				}
				return nil, errors.New("消息已经完成")
			}
			m.Reply = in.Text
			m.Status = "acknowledged"
			m.Note = "目标会话已回复"
			if in.Complete {
				m.Status = "completed"
				m.Note = "目标会话已回报完成"
			}
			s.deliveryNotice(m)
		}
		if e = s.commit(); e != nil {
			return nil, e
		}
		return deliveryResult(m), nil
	default:
		return nil, errors.New("未知消息接口")
	}
}
func (s *Server) hubHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	// 拒绝请求时也要带上，否则对方会把凭据错误当成版本不一致。
	w.Header().Set(bridgewire.ProtocolHeader, strconv.Itoa(bridgewire.Protocol))
	fail := func(code int, msg string) {
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"status": "error", "error": msg})
	}
	if r.Header.Get("Origin") != "" {
		fail(403, "不接受浏览器跨源请求")
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	isBridge := s.bridgeToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.bridgeToken)) == 1
	isAPI := s.apiToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.apiToken)) == 1
	if !isBridge && !isAPI {
		fail(401, "需要本机 API 凭据")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/v1/bridge/") && !isBridge {
		fail(403, "无接入进程权限")
		return
	}
	// 接入进程必须报告协议号。其他本机程序不必带，带了就要一致。
	if v := r.Header.Get(bridgewire.ProtocolHeader); !bridgewire.CurrentProtocol(v) && (v != "" || strings.HasPrefix(r.URL.Path, "/v1/bridge/")) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{"status": "error", "error": bridgewire.ErrVersion.Error(), "code": bridgewire.ConflictCode(bridgewire.ErrVersion)})
		return
	}
	var in HubInput
	if r.Method == "GET" {
		if r.URL.Path != "/v1/agents" && r.URL.Path != "/v1/messages/get" && r.URL.Path != "/v1/messages/list" {
			fail(405, "方法不允许")
			return
		}
		in.ID = r.URL.Query().Get("message_id")
	} else if r.Method == "POST" {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
		dec.DisallowUnknownFields()
		if e := dec.Decode(&in); e != nil {
			fail(400, "请求 JSON 无效")
			return
		}
	} else {
		fail(405, "方法不允许")
		return
	}
	s.mu.Lock()
	out, e := s.hubOperation(r.URL.Path, in, isBridge)
	if isBridge && (e == nil || e == bridgewire.ErrBusy) {
		s.observeLink(r, in, e)
	}
	if e == nil && r.URL.Path == "/v1/agents" && r.URL.Query().Get("links") == "1" {
		out.(map[string]any)["links"] = s.linkSamples(time.Now())
	}
	s.mu.Unlock()
	if e != nil {
		result := map[string]string{"status": "error", "error": e.Error()}
		if code := bridgewire.ConflictCode(e); code != "" {
			result["code"] = code
		}
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(result)
		return
	}
	json.NewEncoder(w).Encode(out)
}
func (s *Server) listenHub() (net.Listener, error) {
	addr := os.Getenv("ASK_HUMAN_HTTP_ADDR")
	if addr == "" {
		return nil, nil
	}
	host, _, e := net.SplitHostPort(addr)
	if e != nil {
		return nil, e
	}
	ip := net.ParseIP(host)
	if ip == nil || (!ip.IsLoopback() && !(os.Getenv("ASK_HUMAN_CONTAINER") == "1" && ip.IsUnspecified())) {
		return nil, errors.New("本机 API 必须绑定 loopback；容器仅允许显式的内部监听")
	}
	a, e := os.ReadFile(secretPath("ASK_HUMAN_API_TOKEN_FILE", "/run/secrets/api_token"))
	if e != nil {
		return nil, errors.New("缺少 API 凭据，请运行 messaging-setup")
	}
	b, e := os.ReadFile(secretPath("ASK_HUMAN_BRIDGE_TOKEN_FILE", "/run/secrets/bridge_token"))
	if e != nil {
		return nil, errors.New("缺少 MCP 接入凭据，请运行 messaging-setup")
	}
	s.apiToken = strings.TrimSpace(string(a))
	s.bridgeToken = strings.TrimSpace(string(b))
	if len(s.apiToken) < 32 || len(s.bridgeToken) < 32 || s.apiToken == s.bridgeToken {
		return nil, errors.New("消息服务凭据无效")
	}
	return net.Listen("tcp", addr)
}
