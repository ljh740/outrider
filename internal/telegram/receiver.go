package telegram

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/ljh740/outrider/internal/bridgewire"
)

type Identity struct {
	UserID int64 `json:"user_id"`
	ChatID int64 `json:"chat_id"`
}
type Request struct {
	ID        string `json:"request_id"`
	Status    string `json:"status"`
	Title     string `json:"title"`
	Detail    string `json:"detail,omitempty"`
	Source    string `json:"source,omitempty"`
	Token     string `json:"token,omitempty"`
	Created   int64  `json:"created_at"`
	Expires   int64  `json:"expires_at"`
	MessageID int64  `json:"message_id,omitempty"`
	Decided   int64  `json:"decided_at,omitempty"`
	Notified  bool   `json:"notified,omitempty"`
}
type State struct {
	Hub      *HubState           `json:"hub,omitempty"`
	Offset   int64               `json:"offset"`
	Requests map[string]*Request `json:"requests"`
}
type Input struct {
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Source string `json:"source"`
	TTL    int64  `json:"ttl"`
	ID     string `json:"request_id"`
}
type Update struct {
	ID       int64 `json:"update_id"`
	Callback *struct {
		ID   string `json:"id"`
		From struct {
			ID int64 `json:"id"`
		} `json:"from"`
		Data    string `json:"data"`
		Message *struct {
			ID   int64 `json:"message_id"`
			Chat struct {
				ID   int64  `json:"id"`
				Type string `json:"type"`
			} `json:"chat"`
		} `json:"message"`
	} `json:"callback_query"`
	Message *struct {
		Text string `json:"text"`
		From struct {
			ID int64 `json:"id"`
		} `json:"from"`
		Chat struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"chat"`
	} `json:"message"`
}
type Server struct {
	mu          sync.Mutex
	links       map[linkKey]linkSample // 仅用于本机巡检，随接收器退出丢弃
	state       State
	dir         string
	identity    Identity
	base        string
	client      *http.Client
	lastPoll    time.Time
	fault       bool
	apiToken    string
	bridgeToken string
}

func random(n int) string {
	b := make([]byte, n)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func (s *Server) save() error {
	b, e := json.Marshal(s.state)
	if e != nil {
		return e
	}
	f, e := os.OpenFile(filepath.Join(s.dir, "state.tmp"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	if e = os.Rename(filepath.Join(s.dir, "state.tmp"), filepath.Join(s.dir, "state.json")); e != nil {
		return e
	}
	d, e := os.Open(s.dir)
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
func (s *Server) commit() error {
	e := s.save()
	if e != nil {
		s.fault = true
	}
	return e
}
func (s *Server) api(method string, payload any, result any) error {
	b, e := json.Marshal(payload)
	if e != nil {
		return e
	}
	r, e := s.client.Post(s.base+"/"+method, "application/json", bytes.NewReader(b))
	if e != nil {
		return errors.New("Telegram 网络请求失败")
	}
	defer r.Body.Close()
	var out struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Code        int             `json:"error_code"`
		Description string          `json:"description"`
	}
	if e = json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&out); e != nil {
		return errors.New("Telegram 响应无效")
	}
	if !out.OK {
		// 上次编辑成功但本地确认未落盘时，重试仍视为反馈成功。
		if method == "editMessageText" && out.Code == 400 && strings.Contains(out.Description, "message is not modified") {
			return nil
		}
		return fmt.Errorf("Telegram %s 失败（HTTP %d / API %d）", method, r.StatusCode, out.Code)
	}
	if result != nil {
		return json.Unmarshal(out.Result, result)
	}
	return nil
}
func message(r *Request) string {
	return fmt.Sprintf("[需批准] %s\n\n%s\n\n来源：%s\n请求：%s\n有效至：%s", r.Title, r.Detail, r.Source, r.ID, time.Unix(r.Expires, 0).UTC().Format(time.RFC3339))
}
func public(r *Request) Request { v := *r; v.Token = ""; return v }

// RequestSummary 是只读列表项：不含一次性 token 与 Telegram 消息 ID。
type RequestSummary struct {
	ID      string `json:"request_id"`
	Status  string `json:"status"`
	Title   string `json:"title"`
	Detail  string `json:"detail,omitempty"`
	Source  string `json:"source,omitempty"`
	Created int64  `json:"created_at"`
	Expires int64  `json:"expires_at"`
	Decided int64  `json:"decided_at,omitempty"`
}

// requestSummaries 调用方持有 mu；按创建时间倒序。
func (s *Server) requestSummaries(limit int) []RequestSummary {
	out := []RequestSummary{}
	for _, r := range s.state.Requests {
		out = append(out, RequestSummary{r.ID, r.Status, r.Title, r.Detail, r.Source, r.Created, r.Expires, r.Decided})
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
func (s *Server) create(in Input) (Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault {
		return Request{}, errors.New("状态存储故障，需要重启检查")
	}
	if strings.TrimSpace(in.Title) == "" || in.TTL < 1 || in.TTL > 86400 {
		return Request{}, errors.New("标题不能为空，ttl 必须为 1–86400 秒")
	}
	r := &Request{ID: "tg_" + random(6), Token: random(16), Title: in.Title, Detail: in.Detail, Source: in.Source, Status: "sending", Created: time.Now().Unix(), Expires: time.Now().Unix() + in.TTL}
	if len(utf16.Encode([]rune(message(r)))) > 4000 {
		return Request{}, errors.New("完整审批消息超过 4000 个 UTF-16 单位，请精简后重试")
	}
	s.state.Requests[r.ID] = r
	if e := s.commit(); e != nil {
		return Request{}, e
	}
	keyboard := map[string]any{"inline_keyboard": [][]any{{map[string]string{"text": "批准", "callback_data": r.ID + ":a:" + r.Token}, map[string]string{"text": "拒绝", "callback_data": r.ID + ":d:" + r.Token}}}}
	var sent struct {
		ID int64 `json:"message_id"`
	}
	e := s.api("sendMessage", map[string]any{"chat_id": s.identity.ChatID, "text": message(r), "reply_markup": keyboard}, &sent)
	if e != nil || sent.ID == 0 {
		r.Status = "error"
		if se := s.commit(); se != nil {
			return Request{}, se
		}
		if e == nil {
			e = errors.New("发送未返回消息 ID")
		}
		return Request{}, e
	}
	r.MessageID = sent.ID
	r.Status = "pending"
	if e = s.commit(); e != nil {
		return Request{}, e
	}
	return public(r), nil
}
func (s *Server) expire(now int64) bool {
	changed := false
	for _, r := range s.state.Requests {
		if r.Status == "pending" && now >= r.Expires {
			r.Status = "expired"
			changed = true
		}
	}
	return changed
}
func (s *Server) decision(u Update, now int64) string {
	c := u.Callback
	if c == nil {
		return "无效操作"
	}
	if c.From.ID != s.identity.UserID || c.Message == nil || c.Message.Chat.ID != s.identity.ChatID || c.Message.Chat.Type != "private" {
		return "未获授权的用户或会话"
	}
	parts := strings.Split(c.Data, ":")
	if len(parts) != 3 {
		return "无效请求"
	}
	r := s.state.Requests[parts[0]]
	if r == nil || r.MessageID != c.Message.ID || subtle.ConstantTimeCompare([]byte(parts[2]), []byte(r.Token)) != 1 {
		return "无效请求"
	}
	if r.Status != "pending" {
		return "请求已结束：" + r.Status
	}
	if now >= r.Expires {
		r.Status = "expired"
		return "请求已过期，请重新申请"
	}
	switch parts[1] {
	case "a":
		r.Status = "approved"
	case "d":
		r.Status = "denied"
	default:
		return "无效决定"
	}
	r.Decided = now
	return map[string]string{"approved": "已批准（不代表操作已执行）", "denied": "已拒绝"}[r.Status]
}
func (s *Server) process(u Update) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault {
		return errors.New("状态存储故障")
	}
	if u.ID < s.state.Offset {
		return nil
	}
	s.initHub()
	answer := ""
	if u.Callback != nil {
		if strings.HasPrefix(u.Callback.Data, "ui:") {
			answer = s.menuCallback(u)
		} else {
			answer = s.decision(u, time.Now().Unix())
		}
	}
	s.hubMessage(u)
	s.state.Offset = u.ID + 1
	if e := s.commit(); e != nil {
		return e
	}
	if u.Callback != nil {
		if e := s.api("answerCallbackQuery", map[string]any{"callback_query_id": u.Callback.ID, "text": answer}, nil); e != nil {
			log.Print(e)
		}
	}
	s.flushHubOutbox()
	return nil
}
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
func (s *Server) maintain() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fault {
		return errors.New("状态存储故障")
	}
	if s.expire(time.Now().Unix()) {
		if e := s.commit(); e != nil {
			return e
		}
	}
	s.initHub()
	if s.expireDeliveries() {
		if e := s.commit(); e != nil {
			return e
		}
	}
	s.flushHubOutbox()
	for _, r := range s.state.Requests {
		if r.Notified || r.MessageID == 0 || (r.Status != "approved" && r.Status != "denied" && r.Status != "expired") {
			continue
		}
		label := map[string]string{"approved": "已批准（不代表操作已执行）", "denied": "已拒绝", "expired": "已过期"}[r.Status]
		e := s.api("editMessageText", map[string]any{"chat_id": s.identity.ChatID, "message_id": r.MessageID, "text": "[" + label + "]\n" + message(r), "reply_markup": map[string]any{"inline_keyboard": [][]any{}}}, nil)
		if e != nil {
			log.Print(e)
			continue
		}
		r.Notified = true
		if e = s.commit(); e != nil {
			return e
		}
	}
	return nil
}
func (s *Server) poll() {
	for {
		if e := s.maintain(); e != nil {
			log.Print("状态持久化失败，停止接收授权")
			return
		}
		s.mu.Lock()
		offset := s.state.Offset
		s.mu.Unlock()
		var updates []Update
		e := s.api("getUpdates", map[string]any{"offset": offset, "timeout": 25, "allowed_updates": []string{"callback_query", "message"}}, &updates)
		if e != nil {
			log.Print(e)
			time.Sleep(3 * time.Second)
			continue
		}
		s.mu.Lock()
		s.lastPoll = time.Now()
		s.mu.Unlock()
		for _, u := range updates {
			if e = s.process(u); e != nil {
				log.Print("状态持久化失败，停止接收授权")
				return
			}
		}
	}
}

// 调用方持有 mu；健康只影响仍需等待的新回执，不覆盖已持久化的最终决定。
func (s *Server) receiverHealth() error {
	if s.fault {
		return errors.New("状态存储故障")
	}
	if s.lastPoll.IsZero() {
		return errors.New("Telegram 接收器尚未就绪；请求已保留，恢复后可再次 wait")
	}
	if time.Since(s.lastPoll) > 90*time.Second {
		return errors.New("Telegram 接收器超过 90 秒未成功轮询；请求已保留，恢复后可再次 wait")
	}
	return nil
}

func (s *Server) handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var in Input
	var out any
	var e error
	if r.Method != "POST" {
		http.Error(w, `{"status":"error"}`, 405)
		return
	}
	if e = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&in); e != nil {
		http.Error(w, `{"status":"error","error":"请求无效"}`, 400)
		return
	}
	switch r.URL.Path {
	case "/request":
		out, e = s.create(in)
	case "/status":
		s.mu.Lock()
		if s.fault {
			e = errors.New("状态存储故障")
		} else if rec := s.state.Requests[in.ID]; rec == nil {
			e = errors.New("找不到请求")
		} else {
			if s.expire(time.Now().Unix()) {
				e = s.commit()
			}
			if e == nil && rec.Status == "pending" {
				e = s.receiverHealth()
			}
			out = public(rec)
		}
		s.mu.Unlock()
	case "/list":
		s.mu.Lock()
		if s.fault {
			e = errors.New("状态存储故障")
		} else {
			if s.expire(time.Now().Unix()) {
				e = s.commit()
			}
			out = map[string]any{"status": "ok", "requests": s.requestSummaries(100),
				"note": "approved 只表示用户批准了申请，不代表操作已执行或完成"}
		}
		s.mu.Unlock()
	case "/health":
		s.mu.Lock()
		e = s.receiverHealth()
		s.mu.Unlock()
		out = map[string]any{"status": "ok", "protocol": bridgewire.Protocol}
	default:
		e = errors.New("未知操作")
	}
	if e != nil {
		w.WriteHeader(503)
		failure := map[string]string{"status": "error", "error": e.Error()}
		if r.URL.Path == "/status" {
			failure["request_id"] = in.ID
		}
		out = failure
	}
	json.NewEncoder(w).Encode(out)
}
func dataDir() string {
	if d := os.Getenv("ASK_HUMAN_DATA"); d != "" {
		return d
	}
	return "/data"
}
func secretPath(name, fallback string) string {
	if path := os.Getenv(name); path != "" {
		return path
	}
	return fallback
}

func serve() error {
	dir := dataDir()
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	if e := os.Chmod(dir, 0700); e != nil {
		return e
	}
	lock, e := os.OpenFile(filepath.Join(dir, "receiver.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer lock.Close()
	if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		return errors.New("同一状态目录已有接收器")
	}
	token, e := os.ReadFile(secretPath("ASK_HUMAN_TOKEN_FILE", "/run/secrets/bot_token"))
	if e != nil {
		return errors.New("无法读取 Bot Token 文件")
	}
	b, e := os.ReadFile(secretPath("ASK_HUMAN_IDENTITY_FILE", "/run/secrets/identity"))
	if e != nil {
		return errors.New("无法读取账号绑定文件")
	}
	s := &Server{dir: dir, client: &http.Client{Timeout: 40 * time.Second}, state: State{Requests: map[string]*Request{}}}
	if e = json.Unmarshal(b, &s.identity); e != nil || s.identity.UserID <= 0 || s.identity.ChatID != s.identity.UserID {
		return errors.New("必须绑定正整数用户 ID 及同 ID 的私聊")
	}
	s.base = "https://api.telegram.org/bot" + strings.TrimSpace(string(token))
	if b, e = os.ReadFile(filepath.Join(dir, "state.json")); e == nil {
		if e = json.Unmarshal(b, &s.state); e != nil || s.state.Requests == nil {
			return errors.New("状态文件损坏，拒绝启动")
		}
	} else if !os.IsNotExist(e) {
		return e
	}
	s.resetLeases()
	// 发送响应丢失时不得猜测消息身份，也不自动重发。
	for _, r := range s.state.Requests {
		if r.Status == "sending" {
			r.Status = "error"
		}
	}
	if e = s.save(); e != nil {
		return e
	}
	if e = s.api("getMe", map[string]any{}, nil); e != nil {
		return e
	}
	var hook struct {
		URL string `json:"url"`
	}
	if e = s.api("getWebhookInfo", map[string]any{}, &hook); e != nil {
		return e
	}
	if hook.URL != "" {
		return errors.New("Bot 已设置 webhook，请使用专用 Bot")
	}
	sock := filepath.Join(dir, "control.sock")
	if e = os.Remove(sock); e != nil && !os.IsNotExist(e) {
		return e
	}
	l, e := net.Listen("unix", sock)
	if e != nil {
		return e
	}
	defer l.Close()
	if e = os.Chmod(sock, 0600); e != nil {
		return e
	}
	httpListener, e := s.listenHub()
	if e != nil {
		return e
	}
	if httpListener != nil {
		defer httpListener.Close()
		go func() {
			if e := (&http.Server{Handler: http.HandlerFunc(s.hubHandler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second}).Serve(httpListener); e != nil && e != http.ErrServerClosed {
				log.Print("消息 API 已停止")
			}
		}()
	}
	go func() {
		for !s.installMenu() {
			time.Sleep(30 * time.Second)
		}
	}()
	go s.poll()
	log.Print("Telegram 审批接收器已启动")
	return (&http.Server{Handler: http.HandlerFunc(s.handler), ReadHeaderTimeout: 5 * time.Second}).Serve(l)
}
func rpc(method string, b []byte) ([]byte, error) {
	c := &http.Client{Timeout: 55 * time.Second, Transport: &http.Transport{DialContext: nil, Dial: func(_, _ string) (net.Conn, error) {
		return net.DialTimeout("unix", filepath.Join(dataDir(), "control.sock"), 3*time.Second)
	}}}
	r, e := c.Post("http://local/"+method, "application/json", bytes.NewReader(b))
	if e != nil {
		return nil, errors.New("审批接收器不可用")
	}
	defer r.Body.Close()
	return readRPCBody(method, r.Body)
}

func readRPCBody(method string, body io.Reader) ([]byte, error) {
	limit := int64(32768)
	if method == "list" {
		// 摘要一次最多返回 100 条，单次请求的上限不适用于列表。
		limit = 4 << 20
	}
	out, err := io.ReadAll(io.LimitReader(body, limit+1))
	if int64(len(out)) > limit {
		return nil, errors.New("审批接收器响应超出大小限制")
	}
	return out, err
}

const usage = `用法：ask-human receiver <命令>

  serve           前台运行接收器
  health          检查接收器
  list            只读列出最近审批申请摘要
  request         从标准输入读取 JSON，发起申请
  status          从标准输入读取 JSON，查询一次
  wait [秒数]     从标准输入读取 JSON，等待结果

一般使用 ask-human telegram-serve、telegram-health、request 和 wait，无需直接调用。
退出码：0 已批准或成功，1 已拒绝，2 仍在等待，3 过期或出错。
`

// IsHelp 判断是否只查看帮助。任意位置的 -h/--help 都不能启动服务或等待标准输入。
func IsHelp(args []string) bool {
	return slices.Contains(args, "-h") || slices.Contains(args, "--help")
}

// 更大的秒数换算成 time.Duration 会溢出。
const maxWaitSeconds = math.MaxInt64 / int64(time.Second)

// parseArgs 在读取标准输入或连接接收器之前确认命令和参数。
func parseArgs(args []string) (method string, timeout int, err error) {
	if len(args) == 0 {
		return "", 0, errors.New("缺少命令")
	}
	method = args[0]
	extra := args[1:]
	switch method {
	case "serve", "health", "list", "request", "status":
	case "wait":
		if len(extra) > 0 {
			timeout, err = strconv.Atoi(extra[0])
			if err != nil || timeout < 0 || int64(timeout) > maxWaitSeconds {
				return "", 0, errors.New("等待秒数无效")
			}
			extra = extra[1:]
		}
	default:
		return "", 0, fmt.Errorf("未知接收器命令：%s", method)
	}
	if len(extra) > 0 {
		return "", 0, fmt.Errorf("%s 不支持参数：%s", method, extra[0])
	}
	return method, timeout, nil
}

// Run 是接收器入口（serve 与本机 unix socket 客户端 request/wait/status/health）。
// 返回退出码，不在包内 os.Exit：0 approved/ok/request pending，1 denied，2 pending，3 其他。
func Run(args []string, stdin io.Reader, stdout io.Writer) int {
	if IsHelp(args) {
		io.WriteString(stdout, usage)
		return 0
	}
	method, timeout, e := parseArgs(args)
	if e != nil {
		json.NewEncoder(stdout).Encode(map[string]string{"status": "error", "error": e.Error()})
		return 3
	}
	if method == "serve" {
		if e := serve(); e != nil {
			log.Print(e)
			return 3
		}
		return 0
	}
	b := []byte(`{}`)
	if method != "health" && method != "list" {
		b, e = io.ReadAll(io.LimitReader(stdin, 16385))
		if e != nil || len(b) > 16384 {
			return 3
		}
	}
	if method == "wait" {
		method = "status"
	}
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	for {
		out, e := rpc(method, b)
		if e != nil {
			json.NewEncoder(stdout).Encode(map[string]string{"status": "error", "error": e.Error()})
			return 3
		}
		var v struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(out, &v) != nil {
			return 3
		}
		if method == "status" && v.Status == "pending" && time.Now().Before(deadline) {
			time.Sleep(time.Second)
			continue
		}
		stdout.Write(out)
		code := 3
		switch v.Status {
		case "approved", "ok":
			code = 0
		case "denied":
			code = 1
		case "pending":
			if method == "request" {
				code = 0
			} else {
				code = 2
			}
		}
		return code
	}
}
