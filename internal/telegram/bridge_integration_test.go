package telegram

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/askhuman"
	"github.com/ljh740/outrider/internal/bridgeledger"
	"github.com/ljh740/outrider/internal/bridgewire"
)

type isolatedLedger struct{}

func (isolatedLedger) Record(context.Context, bridgeledger.Agent, bridgeledger.Message, string) error {
	return nil
}

// 走真实 Bridge、HTTP 鉴权和消息队列。仅替换 Herdr、台账和 Telegram，进程号
// 在本地测试代理内分开，模拟多条 stdio 对应同一个 Codex 前台会话。
func TestConcurrentCodexEntrypoints(t *testing.T) {
	for _, count := range []int{2, 4} {
		t.Run(strconv.Itoa(count), func(t *testing.T) { exerciseEntrypoints(t, count) })
	}
}

// codexEnv 是终端 t12 中一个空闲的 Codex 会话，send 代替向终端写入消息。
func codexEnv(dir, url string, send func()) *askhuman.Env {
	vars := map[string]string{"HOME": dir, "HC_TERMINAL_ID": "t12", "HC_TERMINAL_SOCKET": filepath.Join(dir, "core.sock"),
		"ASK_HUMAN_TELEGRAM_CONFIG_DIR": dir, "ASK_HUMAN_API_URL": url}
	return &askhuman.Env{
		Hostname: "test-machine", Cwd: dir, Stderr: io.Discard,
		Getenv:    func(key string) string { return vars[key] },
		Environ:   func() []string { return []string{"CODEX_TEST=yes"} },
		Ancestors: func() map[int]bool { return map[int]bool{42: true} },
		Ledger:    isolatedLedger{}, Tick: 20 * time.Millisecond,
		Run: func(ctx context.Context, c askhuman.Cmd) (askhuman.Result, error) {
			if c.Name != "hc" || len(c.Args) < 2 || c.Args[1] != "t12" {
				return askhuman.Result{}, errors.New("未预期的调用")
			}
			switch c.Args[0] {
			case "get":
				return askhuman.Result{Stdout: []byte(`{"address":"t12","state":"live","created_ms":100,"status":{"app":"codex","state":"idle"},"labels":{"where":"test / 1","herdr.space":"sp1","herdr.tab":"tb1"},"foreground":{"name":"codex","pid":42,"cwd":"/work"}}`)}, nil
			case "send":
				send()
				return askhuman.Result{}, nil
			}
			return askhuman.Result{}, errors.New("禁止真实终端调用")
		},
	}
}

func exerciseEntrypoints(t *testing.T, count int) {
	s := testServer(t)
	s.initHub()
	s.bridgeToken = "fixture-bridge"
	dir := t.TempDir()
	for name, data := range map[string]string{"bridge-token": s.bridgeToken, "core.sock": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var sends, renewals, badHeaders atomic.Int32
	started := make(chan int, 4)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	clients := make([]*askhuman.Bridge, count)
	stop := make([]func(), count)
	for i := range count {
		hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.Path
			if path == "/v1/bridge/register" || path == "/v1/bridge/renew" || path == "/v1/bridge/tick" {
				if r.Header.Get(bridgewire.WorkerHeader) != strconv.Itoa(os.Getpid()) || r.Header.Get(bridgewire.FrontHeader) != strconv.Itoa(os.Getppid()) {
					badHeaders.Add(1)
				}
				r.Header.Set(bridgewire.FrontHeader, strconv.Itoa(101+i))
				r.Header.Set(bridgewire.WorkerHeader, strconv.Itoa(201+i))
			}
			s.hubHandler(w, r)
			if path == "/v1/bridge/renew" {
				renewals.Add(1)
			}
		}))
		t.Cleanup(hub.Close)
		env := codexEnv(dir, hub.URL, func() {
			sends.Add(1)
			select {
			case started <- i:
			default:
			}
			<-release
		})
		clients[i] = askhuman.NewBridge(env)
		stop[i] = sync.OnceFunc(clients[i].Close)
		t.Cleanup(stop[i])
	}
	t.Cleanup(unblock)
	waitFor := func(label string, ready func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			ok := func() bool {
				s.mu.Lock()
				defer s.mu.Unlock()
				return ready()
			}()
			if ok {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("等待超时", label)
	}
	for _, b := range clients {
		b.Start()
	}
	var firstOwner string
	var id string
	waitFor("一个 owner 与多个候补", func() bool {
		if len(s.state.Hub.Agents) != 1 || len(s.links) != count {
			return false
		}
		n := 0
		for _, sample := range s.links {
			if sample.Role == "owner" {
				n++
			}
		}
		if n != 1 {
			return false
		}
		for _, a := range s.state.Hub.Agents {
			firstOwner = a.Owner
			id = a.ID
		}
		return firstOwner != ""
	})
	enqueue := func(key string) *Delivery {
		t.Helper()
		s.mu.Lock()
		defer s.mu.Unlock()
		return hubSend(t, s, s.state.Hub.Agents[id], key, "")
	}
	first := enqueue("first")
	var winner int
	select {
	case winner = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("未开始投递")
	}
	base := renewals.Load()
	s.mu.Lock()
	s.state.Hub.Agents[id].LastSeen -= 21
	first.Claimed -= 45
	first.renewed = 0
	s.mu.Unlock()
	waitFor("投递阻塞期间后台续租", func() bool {
		return renewals.Load() >= base+2 && time.Now().Unix()-s.state.Hub.Agents[id].LastSeen < 5 && first.renewed > 0
	})
	if sends.Load() != 1 {
		t.Fatal("同一消息被重复发送")
	}
	unblock()
	waitFor("收到首次回报", func() bool { return first.Status == "delivered" })
	stop[winner]()
	waitFor("原 owner 退出且候补接续", func() bool {
		a := s.state.Hub.Agents[id]
		return len(s.state.Hub.Agents) == 1 && a != nil && a.Owner != "" && a.Owner != firstOwner
	})
	second := enqueue("second")
	waitFor("原会话接续后投递", func() bool { return second.Status == "delivered" })
	select {
	case next := <-started:
		if next == winner {
			t.Fatal("旧入口退出后仍在领取")
		}
	default:
		t.Fatal("没有第二次投递")
	}
	// 接收器重启：内存中的租约和入口记录清空。入口自己重新登记并继续投递，
	// 不需要重连，已投递的消息也不重发。
	s.mu.Lock()
	s.resetLeases()
	s.links = nil
	s.mu.Unlock()
	third := enqueue("third")
	waitFor("重启后重新登记并投递", func() bool { return third.Status == "delivered" })
	if badHeaders.Load() != 0 || sends.Load() != 3 {
		t.Fatalf("错误的入口头 %d，发送次数 %d", badHeaders.Load(), sends.Load())
	}
}

// 接收器重启时，一次轮询正在途中，后台续租先到。续租不能让客户端作废这条连接，
// 否则轮询领走的消息没有人投递，客户端也被自己的旧连接挡住，直到 30 秒后过期。
func TestRestartWhilePolling(t *testing.T) {
	s := testServer(t)
	s.initHub()
	s.bridgeToken = "fixture-bridge"
	dir := t.TempDir()
	for name, data := range map[string]string{"bridge-token": s.bridgeToken, "core.sock": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var restarting, restarted atomic.Bool
	polling, renewed := make(chan struct{}), make(chan struct{})
	arrived, answered := sync.OnceFunc(func() { close(polling) }), sync.OnceFunc(func() { close(renewed) })
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		held, after := restarting.Load(), restarted.Load()
		if held && r.URL.Path == "/v1/bridge/tick" {
			arrived()
			<-renewed // 轮询已经发出，等续租先得到答复
		}
		s.hubHandler(w, r)
		if after && r.URL.Path == "/v1/bridge/renew" { // 重启之前到达的续租不算
			select {
			case <-renewed:
				return // 轮询已经放行
			default:
			}
			s.mu.Lock()
			for _, a := range s.state.Hub.Agents {
				if a.LastSeen != 0 {
					t.Error("续租恢复了重启前的连接")
				}
			}
			s.mu.Unlock()
			answered()
		}
	}))
	defer hub.Close()
	defer answered()
	sent := make(chan struct{}, 4)
	b := askhuman.NewBridge(codexEnv(dir, hub.URL, func() { sent <- struct{}{} }))
	b.Start()
	defer b.Close()
	wait := func(what string, c <-chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			t.Fatal("等待超时", what)
		}
	}
	var id, owner string
	for end := time.Now().Add(5 * time.Second); owner == ""; time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		for _, a := range s.state.Hub.Agents {
			id, owner = a.ID, a.Owner
		}
		s.mu.Unlock()
		if time.Now().After(end) {
			t.Fatal("没有登记")
		}
	}
	restarting.Store(true)
	wait("轮询在途", polling)
	s.mu.Lock()
	s.resetLeases()
	m := hubSend(t, s, s.state.Hub.Agents[id], "after-restart", "")
	s.mu.Unlock()
	restarted.Store(true)
	wait("续租", renewed)
	wait("投递", sent)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		status, now := m.Status, s.state.Hub.Agents[id].Owner
		s.mu.Unlock()
		if status == "delivered" {
			if now != owner {
				t.Fatal("归属没有变，不应换用新身份")
			}
			return
		}
		if time.Now().After(end) {
			t.Fatal("没有回报投递结果", status)
		}
	}
}
