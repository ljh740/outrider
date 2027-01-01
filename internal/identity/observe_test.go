package identity

import (
	"context"
	"testing"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/testutil"
)

// afterRoute 在查到路由之后、查询终端之前执行一次动作。
type afterRoute struct {
	hcrun.Runner
	f func()
}

func (r *afterRoute) Run(c context.Context, name string, args []string, in []byte) (hcrun.Result, error) {
	if args[0] == "get" && r.f != nil {
		r.f()
		r.f = nil
	}
	return r.Runner.Run(c, name, args, in)
}

func TestObserveKeepsUnknownApartFromEnded(t *testing.T) {
	laptop, home := cores()
	a := Actor{Kind: KindTerminal, MachineID: homeID, Machine: "旧别名", Terminal: "t3", HostSession: "1000"}
	if o := Observe(t.Context(), laptop, a); !o.Known || o.Ended || o.Replaced || o.Terminal != "home/t3" {
		t.Fatal(o)
	}
	// 查询期间路由改指别的机器，那边没有 t3，不能说原终端已经结束。
	other := &testutil.Core{ID: "cccccccccccccccc", Name: "other", Terms: map[string]testutil.Term{}}
	if o := Observe(t.Context(), &afterRoute{laptop, func() { laptop.Machines["home"] = other }}, a); o.Known || o.Why != "machine_route_changed" {
		t.Fatal(o)
	}
	laptop.Machines["home"] = home
	delete(home.Terms, "t3")
	if o := Observe(t.Context(), laptop, a); !o.Known || !o.Ended {
		t.Fatal(o)
	}
	delete(laptop.Machines, "home")
	if o := Observe(t.Context(), laptop, a); o.Known || o.Why != "machine_not_connected" {
		t.Fatal(o)
	}
}
