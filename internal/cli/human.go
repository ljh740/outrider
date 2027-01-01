package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ljh740/outrider/internal/ledger"
)

func actorLabel(raw json.RawMessage) string {
	var a struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Machine  string `json:"machine"`
		Terminal string `json:"terminal"`
		Verified bool   `json:"verified"`
	}
	if json.Unmarshal(raw, &a) != nil {
		return "?"
	}
	s := a.ID
	if a.Terminal != "" {
		s = a.Machine + "/" + a.Terminal
		if a.Name != "" {
			s += "(" + a.Name + ")"
		}
	}
	if !a.Verified {
		s += " [unverified]"
	}
	return s
}

func humanList(tasks []ledger.Task) humanText {
	var b strings.Builder
	if len(tasks) == 0 {
		b.WriteString("(no tasks)\n")
	}
	for _, t := range tasks {
		review := ""
		if t.NeedsReview {
			review = " needs_review"
		}
		fmt.Fprintf(&b, "%s  %-13s %-8s %s%s\n    %s -> %s  delivery=%s seq=%d\n",
			t.TaskID, t.Status, t.Kind, t.Title, review, actorLabel(t.Owner), actorLabel(t.Recipient), t.Delivery, t.LastSequence)
		if e := t.LatestEvent; e != nil {
			fmt.Fprintf(&b, "    latest #%d %s by %s at %s\n", e.Seq, e.Kind, actorLabel(e.Actor), e.CreatedAt)
		}
	}
	return humanText(b.String())
}

func humanShow(t ledger.Task) humanText {
	var b strings.Builder
	fmt.Fprintf(&b, "%s [%s] %s\nstatus=%s needs_review=%v delivery=%s\nowner=%s\nrecipient=%s\nsource=%s\n\n%s\n\n",
		t.TaskID, t.Kind, t.Title, t.Status, t.NeedsReview, t.Delivery, actorLabel(t.Owner), actorLabel(t.Recipient), t.SourceKind, t.Request)
	for _, e := range t.Events {
		fmt.Fprintf(&b, "#%d %s %s by %s\n", e.Seq, e.CreatedAt, e.Kind, actorLabel(e.Actor))
		if e.Body != "" {
			fmt.Fprintf(&b, "    %s\n", strings.ReplaceAll(e.Body, "\n", "\n    "))
		}
	}
	return humanText(b.String())
}

func humanProjects(ps []ledger.ProjectRecord) humanText {
	var b strings.Builder
	if len(ps) == 0 {
		b.WriteString("(no projects)\n")
	}
	for _, p := range ps {
		fmt.Fprintf(&b, "%s  %s  %s\n", p.ID, p.Name, p.GitCommonDir)
	}
	return humanText(b.String())
}
