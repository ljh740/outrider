package askhuman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ljh740/outrider/internal/bridgewire"
)

// 只维护进程、租约和轮询节奏，不接收工具参数、消息正文或审批决定。
type LinkHealth struct {
	Parent int    `json:"client_pid"`
	Front  int    `json:"stdio_pid,omitempty"`
	Worker int    `json:"worker_pid,omitempty"`
	Pane   string `json:"terminal,omitempty"`
	Role   string `json:"role,omitempty"`
	State  string `json:"state"`
	Age    int64  `json:"age_s"`
}
type sessionHealth struct {
	Parent int    `json:"client_pid"`
	Pane   string `json:"terminal"`
	Age    int64  `json:"age_s"`
	State  string `json:"state"`
}

type health struct {
	Sessions  []sessionHealth `json:"sessions,omitempty"`
	Time      int64           `json:"time"`
	Registry  bool            `json:"registry"`
	Processes bool            `json:"processes"`
	Links     []LinkHealth    `json:"links"`
	Error     string          `json:"error,omitempty"`
}

// linksPath 返回会话清单和各入口的诊断数据。
const linksPath = "/v1/agents?links=1"

func (e *Env) watchPath() string {
	return filepath.Join(e.home(), ".local", "state", "outrider", "monitor.sock")
}

var hcSession = regexp.MustCompile("^hc-([a-zA-Z0-9_]+)-[0-9]+-([0-9]+)$")

func (e *Env) collectHealth() health {
	h := health{Time: time.Now().Unix()}
	// 只读取进程名称和父子关系，不读参数、环境或终端内容。
	res, err := e.Run(context.Background(), Cmd{Name: "/bin/ps", Args: []string{"-Ao", "pid=,ppid=,comm="}, Timeout: 3 * time.Second})
	if err != nil || res.Code != 0 {
		return h
	}
	h.Processes = true
	agents, err := e.messagingAPI(linksPath, nil, false)
	rows, ok := agents["agents"].([]any)
	var samples []bridgewire.Link
	if errors.Is(err, bridgewire.ErrVersion) {
		h.Error = err.Error()
	}
	// 入口数据缺失或无法解析时，整次巡检都不可信。
	h.Registry = err == nil && ok && json.Unmarshal(marshal(agents["links"]), &samples) == nil && samples != nil
	// 读取后取时间，避免查询恰好跨秒时把正常心跳误判为未来时间。
	h.Time = time.Now().Unix()
	h.matchLinks(string(res.Stdout), e.Exe, e.Hostname, rows, samples)
	return h
}

func (h *health) age(seen int64) int64 {
	if seen <= 0 || seen > h.Time {
		return -1
	}
	return h.Time - seen
}

func fresh(age int64) bool {
	return age >= 0 && age <= bridgewire.LeaseSeconds
}

// matchLinks 分开回答两个问题：这个会话是否续租、这条 stdio 是否真的参与。
// 只按本机进程树和接收器核实的会话 ID 关联，不能把一个客户端的最新心跳
// 分发给同一父进程下的其他入口。进程表、巡检数据都不能用作投递授权。
func (h *health) matchLinks(ps, exe, host string, rows []any, samples []bridgewire.Link) {
	parents := map[int]int{}
	clients := map[int]string{}
	mcp := map[int]bool{}
	for _, line := range strings.Split(ps, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		ppid, _ := strconv.Atoi(f[1])
		if pid <= 1 || ppid <= 1 {
			continue
		}
		parents[pid] = ppid
		name := strings.Join(f[2:], " ")
		if kind := filepath.Base(name); agentKinds[kind] {
			clients[pid] = kind
		}
		if name == exe {
			mcp[pid] = true
		}
	}
	workers := map[int][]int{}
	fronts := map[int][]int{}
	for pid := range mcp {
		parent := parents[pid]
		if mcp[parent] {
			workers[parent] = append(workers[parent], pid)
		} else if pid != os.Getpid() {
			// 在客户端内启动的 mcp-watch 也是同一可执行文件，不能把
			// 巡检进程本身计为 stdio 入口。worker 自行复核时保留父子关系。
			fronts[parent] = append(fronts[parent], pid)
		}
	}
	sessions := map[string]sessionHealth{}
	byPID := map[int][]string{}
	for _, raw := range rows {
		a := obj(raw)
		parts := hcSession.FindStringSubmatch(str(a["session"]))
		if str(a["host"]) != host || len(parts) != 3 || parts[1] != str(a["pane"]) {
			continue
		}
		pid, _ := strconv.Atoi(parts[2])
		seen, valid := intOf(a["last_seen"])
		id := str(a["id"])
		if id == "" || !valid || clients[pid] == "" || clients[pid] != str(a["kind"]) {
			continue
		}
		entry := sessionHealth{Parent: pid, Pane: parts[1], Age: h.age(seen), State: "online"}
		if !fresh(entry.Age) {
			entry.State = "stale"
		}
		sessions[id] = entry
		byPID[pid] = append(byPID[pid], id)
		h.Sessions = append(h.Sessions, entry)
	}
	matches := map[int][]bridgewire.Link{}
	for _, sample := range samples {
		entry, ok := sessions[sample.AgentID]
		if !ok || !mcp[sample.Front] || parents[sample.Front] != entry.Parent ||
			!mcp[sample.Worker] || parents[sample.Worker] != sample.Front {
			continue
		}
		matches[sample.Front] = append(matches[sample.Front], sample)
	}
	owners := map[string]int{}
	for front, set := range matches {
		if len(set) == 1 && len(workers[front]) == 1 && set[0].Role == "owner" && fresh(h.age(set[0].LastSeen)) {
			owners[set[0].AgentID]++
		}
	}
	for parent, ids := range fronts {
		for _, front := range ids {
			if clients[parent] == "" && len(workers[front]) == 0 {
				continue
			}
			l := LinkHealth{Parent: parent, Front: front, Age: -1}
			if len(workers[front]) == 1 {
				l.Worker = workers[front][0]
			}
			regs := byPID[parent]
			if len(regs) == 1 {
				l.Pane = sessions[regs[0]].Pane
			}
			set := matches[front]
			switch {
			case !h.Registry:
				l.State = "registry_unavailable"
			case len(regs) == 0:
				l.State = "unregistered"
			case len(workers[front]) > 1 || len(set) > 1:
				l.State = "ambiguous"
			case len(set) == 1:
				sample := set[0]
				session := sessions[sample.AgentID]
				l.Pane, l.Age, l.Role = session.Pane, h.age(sample.LastSeen), sample.Role
				switch {
				case sample.Role == "lost":
					l.State = "lost"
				case !fresh(l.Age):
					l.State = "stale"
				case sample.Role == "standby":
					l.State = "standby"
					if session.State != "online" || owners[sample.AgentID] != 1 {
						l.State = "waiting_owner"
					}
				case sample.Role != "owner" || owners[sample.AgentID] != 1:
					l.State = "ambiguous"
				default:
					l.State = session.State
				}
			case len(regs) == 1 && len(ids) == 1 && sessions[regs[0]].State == "stale":
				l.State = "stale"
				l.Age = sessions[regs[0]].Age
			case len(regs) == 1 && len(ids) == 1 && len(workers[front]) == 0:
				// 会话心跳尚未过期，但入口的工作进程已经不在。
				l.State = "no_worker"
			default:
				l.State = "unverified"
			}
			h.Links = append(h.Links, l)
		}
	}
	for _, session := range h.Sessions {
		if len(fronts[session.Parent]) == 0 {
			h.Links = append(h.Links, LinkHealth{Parent: session.Parent, Pane: session.Pane, State: "missing", Age: session.Age})
		}
	}
	sort.Slice(h.Links, func(i, j int) bool {
		if h.Links[i].Parent != h.Links[j].Parent {
			return h.Links[i].Parent < h.Links[j].Parent
		}
		return h.Links[i].Front < h.Links[j].Front
	})
}

func (e *Env) Watch(ctx context.Context) error {
	path := e.watchPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		return errors.New("巡检目录必须为本人私有目录")
	}
	lock, err := os.OpenFile(filepath.Join(dir, "monitor.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	if old, err := os.Lstat(path); err == nil {
		if old.Mode()&os.ModeSocket == 0 {
			return errors.New("巡检端点被占用")
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer ln.Close()
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	var current atomic.Pointer[health]
	current.Store(&health{})
	mux := http.NewServeMux()
	q := newQueue()
	mux.HandleFunc("POST /attempt", func(w http.ResponseWriter, r *http.Request) {
		pid, _ := strconv.Atoi(r.URL.Query().Get("pid"))
		if !q.allow(pid) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /slot", func(w http.ResponseWriter, r *http.Request) {
		select {
		case l := <-q.slot:
			json.NewEncoder(w).Encode(l)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(current.Load())
	})
	mux.HandleFunc("GET /interval", func(w http.ResponseWriter, r *http.Request) {
		h := current.Load()
		// 只下发有界间隔。服务不可用时各进程保持本地轮询。
		n := 5
		if !h.Registry {
			n = 8
		} else if len(h.Links) < 5 {
			n = 3
		}
		fmt.Fprint(w, n)
	})
	srv := http.Server{Handler: mux, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 4096}
	defer srv.Close()
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	last := map[int]string{}
	for {
		h := health{Time: time.Now().Unix()}
		if e.RequireTelegram() == nil {
			h = e.collectHealth()
		}
		current.Store(&h)
		q.update(h, e.enrolledSessions(), time.Now())
		states := map[int]string{0: fmt.Sprintf("registry=%t processes=%t %s", h.Registry, h.Processes, h.Error)}
		for _, v := range h.Links {
			key := v.Front
			if key == 0 {
				key = -v.Parent
			}
			states[key] = fmt.Sprintf("%s client=%d worker=%d", v.State, v.Parent, v.Worker)
		}
		for id, v := range states {
			if last[id] != v {
				fmt.Fprintf(e.Stderr, "%s pid=%d %s\n", time.Now().Format(time.RFC3339), id, v)
			}
		}
		for id := range last {
			if _, ok := states[id]; !ok {
				fmt.Fprintf(e.Stderr, "%s pid=%d 已离开巡检列表\n", time.Now().Format(time.RFC3339), id)
			}
		}
		last = states
		select {
		case <-ctx.Done():
			return nil
		case err := <-done:
			return err
		case <-time.After(12 * time.Second):
		}
	}
}

func (e *Env) monitorClient() *http.Client {
	path := e.watchPath()
	return &http.Client{Timeout: 350 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{IdleConnTimeout: 12 * time.Second, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
}
func (e *Env) PrintHealth() error {
	c := e.monitorClient()
	defer c.CloseIdleConnections()
	resp, err := c.Get("http://local/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var h health
	if err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&h); err != nil {
		return err
	}
	e.printJSON(h)
	if h.Error != "" {
		return errors.New(h.Error)
	}
	if !h.Registry || !h.Processes || time.Now().Unix()-h.Time > 40 {
		return errors.New("巡检数据不可用")
	}
	for _, l := range h.Links {
		if l.State != "online" && l.State != "standby" {
			return errors.New("存在异常连接")
		}
	}
	return nil
}
