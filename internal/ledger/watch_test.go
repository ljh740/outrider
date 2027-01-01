package ledger

import (
	"fmt"
	"slices"
	"testing"

	"github.com/ljh740/outrider/internal/identity"
)

type orderEvent struct {
	name, kind, message, reply string
	after                      []string // 必须先入账的事件
}

// 穷举两轮投递中回执迟到、重复、补记与重开的全部合法入账顺序。
// 任何时刻、任何游标下，第一轮的回复都不能冒充第二轮，第二轮的真实回复都不能漏掉。
func TestEveryLedgerOrder(t *testing.T) {
	total := 0
	for mode := range 128 {
		bit := func(n int) bool { return mode>>n&1 == 1 }
		reopen, note1, note2, extra, early := bit(0), bit(1), bit(2), bit(3), bit(4)
		// 与两次投递都无关的编号，分别来自普通 note 和 created。
		unrelated, created := bit(5), map[bool]string{true: "q0"}[bit(6)]
		if unrelated && extra {
			continue // 两者互不影响，不再相乘
		}
		for _, kinds := range [][2]string{{"result", "result"}, {"blocked", "result"}, {"result", "blocked"}, {"awaiting_user", "awaiting_user"}} {
			var events []orderEvent
			add := func(name, kind, message, reply string, after ...string) {
				events = append(events, orderEvent{name, kind, message, reply, after})
			}
			if unrelated {
				add("unrelated", "note", "q", "")
			}
			first := []string{}
			if note1 {
				add("note1", "note", "m1", "")
				first = []string{"note1"}
			}
			add("sent1", "sent", "m1", "", first...)
			add("reply1", "result", "", "m1", first...)
			add("late1", kinds[0], "", "m1", "reply1")
			if extra {
				add("again1", "sent", "m1", "", "sent1")
			}
			second := []string{"reply1"}
			if reopen {
				add("close", map[bool]string{true: "close", false: "drop"}[early], "", "", "reply1")
				add("reopen", "reopen", "", "", "close")
				second = []string{"reopen"}
			} else {
				// 不重开时，首次投递须先入账，否则无从分辨哪一次才是首次。
				second = append(second, "sent1")
			}
			if note2 {
				add("note2", "note", "m2", "", second...)
				second = []string{"note2"}
			}
			add("sent2", "sent", "m2", "", second...)
			add("reply2", kinds[1], "", "m2", second...)
			if (unrelated || created != "") && kinds != [2]string{"blocked", "result"} {
				continue // 事件种类已在其他组合中覆盖
			}
			total += eachOrder(events, func(order []orderEvent) { checkOrder(t, order, created) })
			if t.Failed() {
				return
			}
		}
	}
	if total < 10000 {
		t.Fatal("覆盖的顺序过少", total)
	}
	t.Log("顺序数", total)
}

func eachOrder(events []orderEvent, visit func([]orderEvent)) int {
	n, used, order := 0, make([]bool, len(events)), []orderEvent{}
	var walk func()
	walk = func() {
		if len(order) == len(events) {
			n++
			visit(order)
			return
		}
		for i, e := range events {
			ready := !used[i]
			for _, a := range e.after {
				ready = ready && slices.ContainsFunc(order, func(x orderEvent) bool { return x.name == a })
			}
			if !ready {
				continue
			}
			used[i], order = true, append(order, e)
			walk()
			used[i], order = false, order[:len(order)-1]
		}
	}
	walk()
	return n
}

func progressOf(order []orderEvent) (Progress, map[string]int64) {
	p := Progress{Owner: identity.Actor{ID: "owner"}, Recipient: identity.Actor{ID: "dev"}}
	p.Marks, p.LastSeq = []Mark{{Seq: 1, EventID: "created", Kind: "created", ActorID: "owner", OwnerID: "owner"}}, 1
	seq := map[string]int64{}
	for _, e := range order {
		p.LastSeq++
		seq[e.name] = p.LastSeq
		actor := "owner"
		if e.reply != "" {
			actor = "dev"
		}
		p.Marks = append(p.Marks, Mark{Seq: p.LastSeq, EventID: e.name, Kind: e.kind, ActorID: actor, OwnerID: "owner", messageID: e.message, inReplyTo: e.reply})
	}
	return p, seq
}

func checkOrder(t *testing.T, order []orderEvent, created string) {
	for n := 1; n <= len(order); n++ {
		p, seq := progressOf(order[:n])
		p.Marks[0].messageID = created
		if seq["sent2"] == 0 && seq["reopen"] == 0 {
			continue // 台账还不知道有第二轮
		}
		for cursor := int64(-1); cursor <= p.LastSeq; cursor++ {
			after := &cursor
			if cursor < 0 {
				after = nil
			}
			d, err := p.Decide(after, "")
			got := ""
			if d.Event != nil {
				got = d.Event.EventID
			}
			fail := func(why string) {
				names := []string{}
				for _, e := range order[:n] {
					names = append(names, fmt.Sprintf("%s(%s)", e.name, e.kind))
				}
				t.Errorf("%s：%v 游标 %d 得到 %s %s，轮次 %d", why, names, cursor, d.Reason, got, d.Round)
			}
			switch {
			case err != nil:
				fail(err.Error())
			case got == "reply1" || got == "late1" || (d.ResultIsNew && d.LatestResult.EventID != "reply2"):
				fail("旧回复复活")
			case seq["reply2"] > cursor && seq["reply2"] > 0 && got != "reply2":
				fail("漏掉本轮回复")
			case seq["reply2"] > 0 && cursor >= seq["reply2"] && cursor > seq["reopen"] && got != "" && got != "sent2":
				fail("重复提醒")
			}
			if t.Failed() {
				return
			}
		}
	}
}

// 本轮已有别的投递时，补记只在回复中出现过的旧编号，不算新的派发。
func TestLateReceiptAfterAnotherDelivery(t *testing.T) {
	order := []orderEvent{{name: "sent0", kind: "sent", message: "m0"}, {name: "reply1", kind: "result", reply: "m1"}, {name: "close", kind: "close"},
		{name: "reopen", kind: "reopen"}, {name: "sent2", kind: "sent", message: "m2"}, {name: "sent1", kind: "sent", message: "m1"},
		{name: "late1", kind: "blocked", reply: "m1"}, {name: "reply2", kind: "result", reply: "m2"}}
	for n := 4; n <= len(order); n++ {
		checkOrder(t, order[:n], "")
	}
}

// 执行方误填的编号恰好被下一次派发使用时，旧结果不能算进新一轮。
func TestMistypedReplyMeetsNextMessage(t *testing.T) {
	for _, dispatch := range [][]orderEvent{
		{{name: "note2", kind: "note", message: "m2"}, {name: "sent2", kind: "sent", message: "m2"}},
		{{name: "close", kind: "close"}, {name: "reopen", kind: "reopen"}, {name: "sent2", kind: "sent", message: "m2"}},
	} {
		order := append([]orderEvent{{name: "sent1", kind: "sent", message: "m1"}, {name: "typo", kind: "result", reply: "m2"}}, dispatch...)
		p, _ := progressOf(order)
		if d, _ := p.Decide(nil, ""); d.Reason != "" || d.ResultIsNew {
			t.Fatal(d.Reason, order)
		}
		p, _ = progressOf(append(order, orderEvent{name: "reply2", kind: "result", reply: "m2"}))
		if d, _ := p.Decide(nil, ""); d.Reason != WaitResult || d.Event.EventID != "reply2" {
			t.Fatal(d.Reason, order)
		}
	}
}
