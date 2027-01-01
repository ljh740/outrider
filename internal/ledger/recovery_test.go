package ledger

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/ljh740/outrider/internal/identity"
)

func recoveryActor(term string) identity.Actor {
	const core = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	return identity.Actor{ID: identity.TerminalID(core, term, 1000), Kind: identity.KindTerminal, MachineID: core, Terminal: term, HostSession: "1000", Verified: true}
}
func TestConcurrentRecoveryHasOneWinner(t *testing.T) {
	_, l := newLedger(t)
	ctx := context.Background()
	old := recoveryActor("old")
	if _, err := l.Create(ctx, old, recipient, createInput("recover")); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, name := range []string{"a", "b"} {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			in := RecoverInput{Schema: 1, EventID: "recover-" + name, ExpectedOwner: old.ID, ExpectedSequence: 1, UserConfirmed: true, Reason: "confirmed", SourceKind: "user_direct", SourceRef: "user-1"}
			_, err := l.RecoverOwner(ctx, "recover", recoveryActor(name), in, func(identity.Actor) (string, error) { return "finished", nil })
			errs <- err
		}(name)
	}
	wg.Wait()
	close(errs)
	success, conflicts := 0, 0
	for err := range errs {
		if err == nil {
			success++
		} else if code(err) == "sequence_conflict" {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatalf("success=%d conflicts=%d", success, conflicts)
	}
	task, err := l.Show(ctx, "recover")
	if err != nil {
		t.Fatal(err)
	}
	if task.LastSequence != 2 || len(task.Events) != 2 || task.Status != "queued" {
		t.Fatalf("%+v", task)
	}
}
func TestRecoveryVerifierFailureIsAtomic(t *testing.T) {
	_, l := newLedger(t)
	ctx := context.Background()
	old := recoveryActor("old")
	if _, err := l.Create(ctx, old, recipient, createInput("recover")); err != nil {
		t.Fatal(err)
	}
	in := RecoverInput{Schema: 1, EventID: "recover-1", ExpectedOwner: old.ID, ExpectedSequence: 1, UserConfirmed: true, Reason: "confirmed", SourceKind: "user_direct", SourceRef: "user-1"}
	_, err := l.RecoverOwner(ctx, "recover", recoveryActor("new"), in, func(identity.Actor) (string, error) { return "", fmt.Errorf("core unavailable") })
	if err == nil {
		t.Fatal("missing error")
	}
	task, err := l.Show(ctx, "recover")
	if err != nil || task.LastSequence != 1 || len(task.Events) != 1 {
		t.Fatalf("%+v %v", task, err)
	}
	if _, err = l.RecoverOwner(ctx, "recover", stranger, in, func(identity.Actor) (string, error) { return "finished", nil }); code(err) != "permission_denied" {
		t.Fatal(err)
	}
}
