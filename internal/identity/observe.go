package identity

import (
	"context"
	"encoding/json"

	"github.com/ljh740/outrider/internal/hcrun"
)

// Observation 是对一个终端的只读观察。Known 为 false 时 Why 说明原因，不能据此推断终端已结束。
type Observation struct {
	Known    bool   `json:"observed"`
	Why      string `json:"why,omitempty"`
	Terminal string `json:"terminal,omitempty"` // 从本机访问的地址
	Ended    bool   `json:"ended,omitempty"`    // 终端已结束或不存在
	Replaced bool   `json:"replaced,omitempty"` // 地址或客户端进程已换成另一个
	State    string `json:"state,omitempty"`    // 客户端上报的状态
	App      string `json:"app,omitempty"`
	Turn     int64  `json:"turn,omitempty"`
	StatusMS int64  `json:"status_ms,omitempty"`
}

type hcStatus struct {
	hcTerminal
	StatusMS int64 `json:"status_ms"`
	Turn     int64 `json:"turn"`
	Status   *struct {
		App   string `json:"app"`
		State string `json:"state"`
	} `json:"status"`
	Error *struct {
		Kind string `json:"kind"`
	} `json:"error"`
}

// Observe 查看台账身份 a 对应的终端现在怎样。通过稳定的 core ID 寻址，不使用记录中的机器别名。
func Observe(ctx context.Context, runner hcrun.Runner, a Actor) Observation {
	unknown := func(why string) Observation { return Observation{Why: why} }
	if a.Kind != KindTerminal || a.Terminal == "" || a.MachineID == "" || a.HostSession == "" {
		return unknown("not_a_verified_terminal")
	}
	core, _, err := localCore(ctx, runner)
	if err != nil {
		return unknown("local_core_unavailable")
	}
	if core == a.MachineID {
		return observe(ctx, runner, a.Terminal, a)
	}
	find := func() (string, string) {
		var ls struct {
			Machines []struct {
				ID, Name, State string
			} `json:"machines"`
		}
		if err := hcJSON(ctx, runner, []string{"machine", "ls", "--json"}, &ls); err != nil {
			return "", "machine_list_unavailable"
		}
		for _, m := range ls.Machines {
			if m.ID == a.MachineID && m.State == "connected" && machineRe.MatchString(m.Name) {
				return m.Name, ""
			}
		}
		return "", "machine_not_connected"
	}
	route, why := find()
	if route == "" {
		return unknown(why)
	}
	o := observe(ctx, runner, route+"/"+a.Terminal, a)
	// 路由名可能在查询期间改指别的机器，那边没有此终端不代表它已经结束。
	if again, _ := find(); again != route {
		return unknown("machine_route_changed")
	}
	return o
}

func observe(ctx context.Context, runner hcrun.Runner, address string, a Actor) Observation {
	o := Observation{Terminal: address}
	res, err := runner.Run(ctx, "hc", []string{"get", address, "--json"}, nil)
	var t hcStatus
	if err != nil {
		o.Why = "query_failed"
		return o
	}
	if json.Unmarshal(res.Stdout, &t) != nil && json.Unmarshal(res.Stderr, &t) != nil {
		o.Why = "query_failed"
		return o
	}
	switch {
	case t.Error != nil && t.Error.Kind == "not_found":
		o.Known, o.Ended = true, true
		return o
	case t.Error != nil || res.Code != 0 || t.Address == "" || t.CreatedMS <= 0:
		o.Why = "query_failed"
		return o
	}
	o.Known, o.StatusMS, o.Turn = true, t.StatusMS, t.Turn
	if t.Status != nil {
		o.State, o.App = t.Status.State, t.Status.App
	}
	o.Ended = t.State != "live"
	if !o.Ended {
		o.Replaced = t.CreatedMS != parseInt(a.HostSession) || (a.ProcessID > 0 && t.Foreground.PID != a.ProcessID)
	}
	return o
}
