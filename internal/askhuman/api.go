package askhuman

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/bridgewire"
)

// 各轮心跳共用本机连接，限制闲置连接数，禁止代理和重定向。
var localTransport = &http.Transport{MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}

// messagingAPI 调用本机 loopback 消息服务；bridge=true 使用 MCP 接入凭据。
func (e *Env) messagingAPI(path string, payload any, bridge bool) (map[string]any, error) {
	base := e.Getenv("ASK_HUMAN_API_URL")
	if base == "" {
		base = "http://127.0.0.1:18765"
	}
	u, err := url.Parse(base)
	local := false
	if err == nil {
		if ip := net.ParseIP(u.Hostname()); ip != nil {
			local = ip.IsLoopback()
		}
	}
	if err != nil || u.Scheme != "http" || !local || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, fail("消息 API 必须使用本机 loopback HTTP 地址")
	}
	name := "api-token"
	if bridge {
		name = "bridge-token"
	}
	tok, err := os.ReadFile(filepath.Join(e.telegramDir(), name))
	if err != nil {
		return nil, fail("缺少消息服务凭据，请运行 ask-human messaging-setup")
	}
	if payload == nil {
		payload = map[string]any{}
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest("POST", strings.TrimRight(base, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, fail("本机消息 API 不可用")
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(bridgewire.ProtocolHeader, strconv.Itoa(bridgewire.Protocol))
	// 进程号仅作诊断，身份与权限仍由会话和 owner 决定。
	if bridge && (path == "/v1/bridge/register" || path == "/v1/bridge/tick" || path == "/v1/bridge/renew") {
		req.Header.Set(bridgewire.FrontHeader, strconv.Itoa(os.Getppid()))
		req.Header.Set(bridgewire.WorkerHeader, strconv.Itoa(os.Getpid()))
	}
	timeout := e.HTTPTimeout
	if timeout == 0 {
		timeout = 8 * time.Second
	}
	client := &http.Client{Timeout: timeout, Transport: localTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fail("本机消息 API 不可用")
	}
	defer resp.Body.Close()
	// 接入和巡检依赖协议细节，先核对版本。发送消息可能已经入队，不在这里改报失败。
	if (bridge && strings.HasPrefix(path, "/v1/bridge/") || path == linksPath) && !bridgewire.CurrentProtocol(resp.Header.Get(bridgewire.ProtocolHeader)) {
		return nil, bridgewire.ErrVersion
	}
	if resp.StatusCode >= 300 {
		var v struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if json.Unmarshal(b, &v) == nil && v.Error != "" {
			if resp.StatusCode == http.StatusConflict {
				if conflict := bridgewire.Conflict(v.Code); conflict != nil {
					return nil, conflict
				}
			}
			return nil, fail(v.Error)
		}
		return nil, fail("消息 API 请求失败")
	}
	var out map[string]any
	dec := json.NewDecoder(io.LimitReader(resp.Body, 8<<20))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, fail("本机消息 API 不可用")
	}
	return out, nil
}

func (e *Env) cmdMessagingSetup() (int, error) {
	dir := e.telegramDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ExitError, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return ExitError, err
	}
	for _, name := range []string{"api-token", "bridge-token"} {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return ExitError, err
		}
		_, werr := f.WriteString(randomHex(32))
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return ExitError, werr
		}
	}
	e.printJSON(struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}{"ok", "消息服务凭据就绪；已有凭据未覆盖"})
	return 0, nil
}

func (e *Env) apiPrint(path string, payload any) (int, error) {
	out, err := e.messagingAPI(path, payload, false)
	if err != nil {
		return ExitError, err
	}
	e.printJSON(out)
	return 0, nil
}
