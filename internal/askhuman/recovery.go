package askhuman

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// 只为显式登记的本机 Claude 进程恢复连接，终端地址复用、移动或更换进程后授权失效。
type enrolled struct {
	Terminal string
	PID      int
	Created  int64
	Space    string
	Tab      string
}

func (e *Env) enrolledSessions() []enrolled {
	path := filepath.Join(filepath.Dir(e.watchPath()), "recover.json")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		return nil
	}
	b, err := os.ReadFile(path)
	var targets []enrolled
	if err != nil || json.Unmarshal(b, &targets) != nil {
		return nil
	}
	return targets
}

const reconnectCommand = "/mcp reconnect ask-human"

var localAddress = regexp.MustCompile("^t[a-z0-9]+$")

func promptMatches(screen, expected string) bool {
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	for i := len(lines) - 2; i >= 1 && i >= len(lines)-7; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "❯") {
			continue
		}
		return strings.TrimSpace(strings.TrimPrefix(line, "❯")) == expected &&
			strings.HasPrefix(lines[i-1], "────") && strings.HasPrefix(lines[i+1], "────")
	}
	return false
}

func (e *Env) eligible(t enrolled, expected string) bool {
	if !localAddress.MatchString(t.Terminal) || t.PID <= 1 || t.Created <= 0 || t.Space == "" || t.Tab == "" || t.Terminal == e.Getenv("HC_TERMINAL_ID") {
		return false
	}
	check := func() bool {
		j, err := e.hcQuery("get", t.Terminal)
		if err != nil {
			return false
		}
		fg := obj(j["foreground"])
		status := obj(j["status"])
		pid, _ := intOf(fg["pid"])
		created, _ := intOf(j["created_ms"])
		state := str(status["state"])
		if str(j["address"]) != t.Terminal || str(j["state"]) != "live" || str(j["screen"]) != "exact" || str(status["app"]) != "claude-code" || (state != "done" && state != "idle") || pid != int64(t.PID) || created != t.Created {
			return false
		}
		app, err := e.queryJSON("herdr-app", []string{"ls"}, 2*time.Second)
		if err != nil {
			return false
		}
		space, tab := appLocation(app, t.Terminal, str(obj(j["labels"])["where"]))
		if space != t.Space || tab != t.Tab {
			return false
		}
		spaces, _ := app["spaces"].([]any)
		for _, s := range spaces {
			if str(obj(s)["id"]) != space {
				continue
			}
			tabs, _ := obj(s)["tabs"].([]any)
			for _, v := range tabs {
				if str(obj(v)["id"]) != tab {
					continue
				}
				terms, _ := obj(v)["terminals"].([]any)
				for _, term := range terms {
					a := obj(term)
					if a["terminal"] == t.Terminal {
						return a["app"] == "claude-code" && (a["status"] == "idle" || a["status"] == "done")
					}
				}
			}
		}
		return false
	}
	if !check() {
		return false
	}
	screen, err := e.hcQuery("read", t.Terminal, "--lines", "0")
	return err == nil && screen["complete"] == true && str(screen["how"]) == "screen" && promptMatches(str(screen["text"]), expected) && check()
}

// 后台服务只分配巡检时隙，不能控制终端。只有拥有真实继承身份的接入进程
// 才能复核自身与目标并输入唯一固定命令。无法确定时不敲回车、不清除用户输入。
func (e *Env) reconnectIdle(t enrolled, own Snapshot) bool {
	verify := func() bool {
		current, err := e.agentSnapshot()
		return err == nil && sameBinding(current.asMap(), own.asMap()) && e.RequireTelegram() == nil
	}
	if !verify() || !e.eligible(t, "") {
		return false
	}
	argv := []string{"hc", "keys", t.Terminal}
	for _, c := range reconnectCommand {
		key := string(c)
		if c == ' ' {
			key = "space"
		}
		argv = append(argv, key)
	}
	e.lifecycle("reconnect_start", t.PID)
	res, err := e.runArgv(argv, 5*time.Second)
	if err != nil || res.Code != 0 {
		return false
	}
	time.Sleep(400 * time.Millisecond)
	if !verify() || !e.eligible(t, reconnectCommand) {
		e.lifecycle("reconnect_not_submitted", t.PID)
		return false
	}
	res, err = e.runArgv([]string{"hc", "keys", t.Terminal, "enter"}, 3*time.Second)
	return err == nil && res.Code == 0
}

func (e *Env) recoverOne(client *http.Client) {
	if !e.hcMode() || e.RequireTelegram() != nil {
		return
	}
	targets := e.enrolledSessions()
	if len(targets) == 0 {
		return
	}
	resp, err := client.Post("http://local/slot", "application/json", nil)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return
	}
	var candidate LinkHealth
	if json.NewDecoder(io.LimitReader(resp.Body, 2048)).Decode(&candidate) != nil {
		return
	}
	for _, t := range targets {
		if t.Terminal != candidate.Pane || t.PID != candidate.Parent {
			continue
		}
		// 不信任 socket 发来的建议，重新独立读取接收器和进程表。
		h := e.collectHealth()
		link, eligible := recoveryLink(h, t)
		if !eligible || !sameFault(link, candidate) {
			return
		}
		own, err := e.agentSnapshot()
		if err != nil || !e.eligible(t, "") {
			return
		}
		limit, err := client.Post("http://local/attempt?pid="+strconv.Itoa(t.PID), "application/json", nil)
		if err != nil {
			return
		}
		limit.Body.Close()
		if limit.StatusCode != http.StatusNoContent {
			return
		}
		if e.reconnectIdle(t, own) {
			e.lifecycle("reconnect_submitted", t.PID)
		}
		return
	}
}

// 申请和执行时都要求该客户端仅有一条可恢复入口。新出现的未注册或候补
// 入口同样会阻止恢复，即使它还不能提供明确的终端地址。
func recoveryLink(h health, target enrolled) (LinkHealth, bool) {
	var result LinkHealth
	count := 0
	for _, l := range h.Links {
		if l.Parent == target.PID {
			result = l
			count++
		}
	}
	return result, h.Registry && h.Processes && count == 1 && result.Pane == target.Terminal && recoverable(result)
}

func recoverable(l LinkHealth) bool {
	if l.Role != "" && l.Role != "owner" {
		return false
	}
	return l.State == "no_worker" || l.State == "missing" || l.State == "stale" && l.Age >= 60
}

// 年龄随时间增加。除此之外，入口、worker 或故障类型变动都要重新观察。
func sameFault(a, b LinkHealth) bool {
	a.Age, b.Age = 0, 0
	return a == b
}

type faultCount struct {
	target enrolled
	link   LinkHealth
	count  int
}

// 连续三轮异常才尝试，单一时隙避免多个会话争抢；同一进程最多尝试三次。
type recoveryQueue struct {
	strikes  map[int]faultCount
	attempts map[int]int
	next     map[int]time.Time
	slot     chan LinkHealth
	grant    int
	mu       sync.Mutex
}

func newQueue() *recoveryQueue {
	return &recoveryQueue{strikes: map[int]faultCount{}, attempts: map[int]int{}, next: map[int]time.Time{}, slot: make(chan LinkHealth, 1)}
}
func (q *recoveryQueue) update(h health, targets []enrolled, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.grant = 0
	select {
	case <-q.slot:
	default:
	}
	previous := q.strikes
	q.strikes = make(map[int]faultCount)
	if !h.Registry || !h.Processes {
		return
	}
	for _, t := range targets {
		pid := t.PID
		link, ok := recoveryLink(h, t)
		if !ok {
			continue
		}
		fault := previous[pid]
		if fault.target != t || !sameFault(fault.link, link) {
			fault = faultCount{target: t, link: link}
		}
		fault.count++
		q.strikes[pid] = fault
		if fault.count < 3 || q.attempts[pid] >= 3 || now.Before(q.next[pid]) {
			continue
		}
		select {
		case q.slot <- link:
			q.next[pid] = now.Add(45 * time.Second)
			q.grant = pid
		default:
		}
	}
}

func (q *recoveryQueue) allow(pid int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if pid <= 1 || q.grant != pid {
		return false
	}
	q.grant = 0
	q.attempts[pid]++
	q.next[pid] = time.Now().Add(3 * time.Minute)
	return true
}
