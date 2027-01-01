package identity

import (
	"context"
	"testing"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/testutil"
)

const (
	laptopID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	homeID   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func cores() (laptop, home *testutil.Core) {
	home = &testutil.Core{ID: homeID, Name: "home-box", Terms: map[string]testutil.Term{"t3": {Name: "worker", CreatedMS: 1000}}}
	laptop = &testutil.Core{ID: laptopID, Name: "laptop", Terms: map[string]testutil.Term{
		"t3":   {Name: "local", CreatedMS: 1000}, // 与远端同 terminal、同 created_ms
		"dead": {CreatedMS: 5, State: "finished"},
	}, Machines: map[string]*testutil.Core{"home": home}}
	return
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func code(err error) string {
	if err == nil {
		return ""
	}
	return apperr.From(err).Code
}

func TestSelfRequiresInheritedTerminal(t *testing.T) {
	laptop, _ := cores()
	if _, err := Self(context.Background(), laptop, env(nil), "h"); code(err) != "identity_missing" {
		t.Fatal(err)
	}
	if _, err := Self(context.Background(), laptop, env(map[string]string{"HC_TERMINAL_ID": "nope"}), "h"); code(err) != "identity_unverified" {
		t.Fatal(err)
	}
	if _, err := Self(context.Background(), laptop, env(map[string]string{"HC_TERMINAL_ID": "dead"}), "h"); code(err) != "identity_unverified" {
		t.Fatal(err)
	}
	if _, err := Self(context.Background(), laptop, env(map[string]string{"HC_TERMINAL_ID": "../x"}), "h"); code(err) != "identity_invalid" {
		t.Fatal(err)
	}
}

func TestSameTerminalOnTwoMachinesDiffers(t *testing.T) {
	laptop, home := cores()
	ctx := context.Background()
	a, err := Self(ctx, laptop, env(map[string]string{"HC_TERMINAL_ID": "t3"}), "h")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Self(ctx, home, env(map[string]string{"HC_TERMINAL_ID": "t3"}), "h")
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID {
		t.Fatalf("same terminal/created_ms on two machines must differ: %s", a.ID)
	}
	if a.ID != "hc:"+laptopID+"/t3@1000" || !a.Verified || a.Validate() != nil {
		t.Fatalf("unexpected %+v", a)
	}
}

func TestRemoteRecipientMatchesRemoteSelf(t *testing.T) {
	laptop, home := cores()
	ctx := context.Background()
	r, err := ResolveTerminal(ctx, laptop, "home/t3", "h")
	if err != nil {
		t.Fatal(err)
	}
	self, err := Self(ctx, home, env(map[string]string{"HC_TERMINAL_ID": "t3"}), "h")
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != self.ID || r.Machine != "home" || r.Validate() != nil {
		t.Fatalf("recipient %+v vs self %+v", r, self)
	}
	local, err := ResolveTerminal(ctx, laptop, "t3", "h")
	if err != nil || local.ID == r.ID {
		t.Fatalf("local %+v err %v", local, err)
	}
	if _, err := ResolveTerminal(ctx, laptop, "office/t3", "h"); code(err) != "identity_unverified" {
		t.Fatal(err)
	}
	if _, err := ResolveTerminal(ctx, laptop, "home/t3;rm", "h"); code(err) != "invalid_input" {
		t.Fatal(err)
	}
}

func TestManualAndQueryIDs(t *testing.T) {
	a, err := Manual("bob")
	if err != nil || a.ID != "manual:bob" || a.Verified || a.Validate() != nil {
		t.Fatal(a, err)
	}
	if _, err := Manual("hc:" + laptopID + "/t3@1"); err == nil {
		t.Fatal("manual actor may not use a reserved id")
	}
	if id, err := QueryID("hc:" + laptopID + "/t3@1"); err != nil || id != "hc:"+laptopID+"/t3@1" {
		t.Fatal(id, err)
	}
	if _, err := QueryID("evil:x"); err == nil {
		t.Fatal("bad id accepted")
	}
	forged := Actor{ID: "hc:" + laptopID + "/t3@1", Kind: KindTerminal, MachineID: homeID, Terminal: "t3", HostSession: "1"}
	if forged.Validate() == nil {
		t.Fatal("inconsistent actor accepted")
	}
}

func TestProcessIdentityChangesWithinSameTerminal(t *testing.T) {
	a := Actor{ID: TerminalID(laptopID, "t3", 1000, 77), Kind: KindTerminal, MachineID: laptopID, Terminal: "t3", HostSession: "1000", ProcessID: 77, Verified: true}
	if a.Validate() != nil {
		t.Fatal(a.Validate())
	}
	if a.ID == TerminalID(laptopID, "t3", 1000, 78) {
		t.Fatal("replacement agent inherited old identity")
	}
	id, err := QueryID(a.ID)
	if err != nil || id != a.ID {
		t.Fatal(id, err)
	}
}
