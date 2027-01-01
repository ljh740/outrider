package telegram

import (
	"net/http"
	"strconv"
	"time"

	"github.com/ljh740/outrider/internal/bridgewire"
)

// 同一客户端进程可同时拥有多条 stdio 连接，不能用客户端 PID 代替入口身份。
// 所有读写都在 hubHandler 的 s.mu 下进行，记录只供巡检，不参与授权和投递。
type linkKey struct {
	agent         string
	front, worker int
}
type linkSample = bridgewire.Link

func (s *Server) retireOwner(id string) {
	for key, link := range s.links {
		if key.agent == id && link.Role == "owner" {
			link.Role = "lost"
			s.links[key] = link
		}
	}
}

func (s *Server) observeLink(r *http.Request, in HubInput, err error) {
	var id string
	switch r.URL.Path {
	case "/v1/bridge/register":
		a := s.boundAgent(in.Agent)
		if a == nil {
			return
		}
		id = a.ID
	case "/v1/bridge/tick", "/v1/bridge/renew":
		id = in.AgentID
	default:
		return
	}
	front, _ := strconv.Atoi(r.Header.Get(bridgewire.FrontHeader))
	worker, _ := strconv.Atoi(r.Header.Get(bridgewire.WorkerHeader))
	if front <= 1 || worker <= 1 || worker == front {
		return
	}
	key := linkKey{id, front, worker}
	if s.links == nil {
		s.links = make(map[linkKey]linkSample)
	}
	now := time.Now()
	if _, exists := s.links[key]; !exists {
		s.pruneLinks(now)
		if len(s.links) >= 4096 {
			return
		}
	}
	role := "owner"
	if err == bridgewire.ErrBusy {
		role = "standby"
	}
	s.links[key] = linkSample{AgentID: id, Front: front, Worker: worker, Role: role, LastSeen: now.Unix()}
}

func (s *Server) pruneLinks(now time.Time) {
	for key, link := range s.links {
		if now.Unix()-link.LastSeen > 5*60 {
			delete(s.links, key)
		}
	}
}

func (s *Server) linkSamples(now time.Time) []linkSample {
	s.pruneLinks(now)
	out := make([]linkSample, 0, len(s.links))
	for _, link := range s.links {
		out = append(out, link)
	}
	return out
}
