package hr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/cmdline"
	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/ledger"
	owner "github.com/ljh740/outrider/internal/project"
)

// doctorRow 是一项诊断。status 为 ok、warn 或 error。
type doctorRow struct {
	Item   string `json:"item"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

type doctorRows []doctorRow

func (d *doctorRows) add(item, detail, status string) {
	*d = append(*d, doctorRow{item, status, detail})
}

func (d *doctorRows) when(good bool, item, detail string) {
	status := "ok"
	if !good {
		status = "warn"
	}
	d.add(item, detail, status)
}

// doctorCommand 只读核对本机角色、终端及台账，不启动客户端或发送消息。
func doctorCommand(args []string) int {
	asJSON := false
	if err := (cmdline.Spec{Usage: textDoctorUsage, Bools: map[string]*bool{"--json": &asJSON}}).Parse(args); err != nil {
		return fail(err)
	}
	reg, err := loadRegistry()
	if err != nil {
		return fail(err)
	}
	rows := doctorRows{}
	rows.roles(reg)
	rows.claims(rows.herdr(reg))
	rows.rules()
	rows.askHuman()
	rows.handoff()
	if asJSON {
		printJSON(rows)
	} else {
		for _, r := range rows {
			fmt.Printf("[%s] %s  %s\n", r.Status, r.Item, r.Detail)
		}
	}
	if slices.ContainsFunc(rows, func(r doctorRow) bool { return r.Status == "error" }) {
		return 1
	}
	return 0
}

func (d *doctorRows) roles(reg *registry) {
	all := reg.roles(nil)
	for _, name := range all.names {
		program := ""
		if argv := all.by[name].Argv; len(argv) > 0 {
			program = which(argv[0])
		}
		if program == "" {
			d.add(name, textDoctorAbsent, "warn")
		} else {
			d.add(name, program, "ok")
		}
	}
}

// herdr 核对各项目的角色，返回本机的 Space。
func (d *doctorRows) herdr(reg *registry) []*space {
	here, err := locate("")
	var spaces []*space
	if err == nil {
		spaces, err = listSpaces()
	}
	if err != nil {
		d.add("Herdr", err.Error(), "error")
	} else {
		d.add("Herdr", here.space.Name+" / "+here.tab.name()+" / "+here.actor.Address, "ok")
	}
	spaces = slices.DeleteFunc(spaces, func(s *space) bool { return s.remote() })
	for _, p := range reg.Projects {
		title := p.Name
		if title == "" {
			title = p.Root
		}
		var open []*space
		for _, s := range spaces {
			if slices.Contains(p.Spaces, s.Name) {
				open = append(open, s)
			}
		}
		if len(open) != 1 {
			status := "warn"
			if len(open) > 1 {
				status = "error"
			}
			d.add(title, textDoctorSpace, status)
			continue
		}
		for _, name := range p.Roles.names {
			want, err := reg.spec(p, name)
			var out *outcome
			if err == nil {
				out, err = resolve(open[0], name, want, p.root())
			}
			d.role(title+"/"+name, name, out, err)
		}
	}
	return spaces
}

func (d *doctorRows) role(item, name string, out *outcome, err error) {
	switch {
	case is(err, stopped):
		d.add(item, err.Error(), "warn")
	case err != nil:
		d.add(item, err.Error(), "error")
	case out == nil:
		d.add(item, textDoctorClosed, "warn")
	case out.Status == "ambiguous":
		var all []string
		for _, c := range out.Candidates {
			all = append(all, c.Role+" "+c.Terminal)
		}
		d.add(item, out.Status+" "+strings.Join(all, "、"), "warn")
	case out.Role != name:
		d.add(item, out.Status+" "+out.Role+" "+out.Terminal, "ok")
	default:
		d.add(item, out.Status+" "+out.Terminal, "ok")
	}
}

func (d *doctorRows) claims(spaces []*space) {
	left, _ := filepath.Glob(filepath.Join(stateDir(), "*.pending.json"))
	for _, file := range left {
		d.add(textDoctorPending, filepath.Base(file), "warn")
	}
	for _, s := range spaces {
		for _, row := range listTabs(s, nil) {
			if c := row.Claim; c != nil {
				detail := c.Reason
				if c.Valid {
					detail = c.Client + " " + c.Terminal
				}
				d.when(c.Valid, sprintf(textDoctorClaim, s.Name, *row.Name), detail)
			}
		}
		for _, b := range s.Tabs {
			for _, p := range b.Terminals {
				if p.Status == "finished" || p.Status == "exited" {
					d.add(s.Name+"/"+b.name(), textDoctorEnded, "warn")
				}
			}
		}
	}
}

func (d *doctorRows) rules() {
	rows, err := ruleRows(setupStore())
	if err != nil {
		d.add(textDoctorRules, err.Error(), "warn")
		return
	}
	for _, r := range rows {
		advice := map[string]string{stateMissing: textDoctorMissing, stateOutdated: textDoctorOutdated}[r.State]
		detail := r.Path
		if r.Detail != "" {
			detail = r.Detail
		} else if advice != "" {
			detail = advice
		}
		if name := doctorKinds[r.Kind]; name != "" {
			d.when(r.State == stateCurrent, name+"/"+r.slot(), detail)
		} else if r.Kind == "card" && (r.State == stateOutdated || *r.Newer) {
			d.add(kindTitles["card"]+"/"+r.slot(), detail, "warn")
		}
	}
	for _, w := range warnings() {
		d.add(w.ID, w.Message+"。"+w.advice(), "warn")
	}
}

func (d *doctorRows) askHuman() {
	if which("ask-human") == "" {
		d.add("ask-human", textDoctorNoAsk, "warn")
		return
	}
	var status struct {
		Enabled bool `json:"telegram_enabled"`
	}
	var health struct {
		Status string `json:"status"`
	}
	var all struct {
		Agents []struct {
			State string `json:"state"`
		} `json:"agents"`
	}
	err := query(&status, "ask-human", "telegram", "status")
	if err == nil && !status.Enabled {
		d.add("Telegram", textDoctorOff, "warn")
		return
	}
	if err == nil {
		if err = query(&health, "ask-human", "telegram-health"); err == nil && health.Status != "ok" {
			err = problem(textDoctorReceiver)
		}
	}
	if err == nil {
		d.add("Telegram", textDoctorHealthy, "ok")
		err = query(&all, "ask-human", "agents")
	}
	if err != nil {
		d.add("ask-human", err.Error(), "error")
		return
	}
	online := 0
	for _, a := range all.Agents {
		if slices.Contains([]string{"working", "idle", "done", "blocked"}, a.State) {
			online++
		}
	}
	d.when(online > 0, "MCP", sprintf(textDoctorMCP, online))
}

// handoff 直接读取台账，不需要启动 handoff。
func (d *doctorRows) handoff() {
	if which("handoff") == "" {
		d.add("handoff", textDoctorNoHandoff, "warn")
		return
	}
	if err := d.ledger(); err != nil {
		d.add("handoff", err.Error(), "error")
	}
}

func (d *doctorRows) ledger() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	root, err := ledger.DefaultRoot(os.Getenv)
	if err != nil {
		return err
	}
	store := &ledger.Store{Root: root}
	known, err := store.Projects(ctx)
	if err != nil {
		return err
	}
	for _, p := range known {
		if n, err := openTasks(ctx, store, p.ID); err != nil {
			d.add("handoff/"+p.Name, err.Error(), "error")
		} else {
			d.when(n == 0, "handoff/"+p.Name, sprintf(textDoctorOpen, n))
		}
	}
	data, err := os.ReadFile(filepath.Join(homeDir(), ".config/outrider/non-git.json"))
	if os.IsNotExist(err) {
		return nil
	}
	var folders map[string]string
	if err == nil {
		err = json.Unmarshal(data, &folders)
	}
	if err != nil {
		return err
	}
	names, err := keys(data)
	for _, folder := range names {
		got, err := owner.Resolve(ctx, hcrun.Exec{Timeout: 10 * time.Second}, folder)
		if err != nil {
			return err
		}
		registered := slices.ContainsFunc(known, func(p ledger.ProjectRecord) bool { return p.Project == got })
		status := "ok"
		if !registered {
			status = "error"
		}
		d.add(sprintf(textDoctorMapping, folders[folder]), folder, status)
	}
	return err
}

func openTasks(ctx context.Context, store *ledger.Store, project string) (int, error) {
	l, err := store.OpenLedger(ctx, project, true)
	if errors.Is(err, ledger.ErrNoLedger) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer l.Close()
	tasks, err := l.List(ctx, ledger.Filter{OpenOnly: true})
	return len(tasks), err
}
