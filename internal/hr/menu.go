package hr

import (
	"bufio"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ljh740/outrider/internal/txn"
)

// hr setup 的交互菜单，供自己动手配置的用户使用。
// 只负责显示和选择。检查、预览、写入和撤销都用 setup.go 中的函数，与命令行的结果相同。

func short(path string) string {
	if rest, ok := strings.CutPrefix(path, homeDir()+"/"); ok {
		return "~/" + rest
	}
	return path
}

func titleOf(id string) string {
	kind, slot, _ := strings.Cut(id, ":")
	switch {
	case kind == "role":
		return sprintf(textNamedRole, slot)
	case kind == "card":
		return sprintf(textNamedCard, slot)
	case slot != "":
		return sprintf(textNamedOf, slot, kindTitles[kind])
	}
	return kindTitles[kind]
}

// caution 是一条提醒的完整说明：原因、处理命令和注意事项。
func (w warning) caution() []string {
	out := []string{"", sprintf(textCaution, w.Message)}
	if w.Roles != "" {
		out = append(out, w.Roles+"。")
	}
	if w.Fix == "" {
		return append(out, sprintf(textCautionCheck, w.Check), "  "+w.After+"。")
	}
	show := func(title string, f warningFix) {
		out = append(out, sprintf(textCautionFix, title, f.Fix))
		if f.Before != "" {
			out = append(out, sprintf(textCautionImpact, f.Before))
		}
		out = append(out, "    "+f.After+"。")
	}
	show(textCautionThis, w.warningFix)
	if w.Instead != nil {
		show(textCautionAll, *w.Instead)
	}
	return out
}

// reminder 是一行提醒。检查页已有完整说明，之后的页面只留一行。
func (w warning) reminder() string {
	switch {
	case w.Instead != nil:
		return sprintf(textRemindSolo, w.Fix)
	case w.Fix != "":
		return sprintf(textRemindFix, w.Fix)
	}
	return sprintf(textRemindCheck, w.Check)
}

func bullets(lines []string) (out []string) {
	for _, l := range lines {
		out = append(out, "- "+l)
	}
	return out
}

func shortAll(paths []string) (out []string) {
	for _, p := range paths {
		out = append(out, short(p))
	}
	return out
}

// explain 说明中断的写入最后怎样了。中断发生在最后一步时，改动其实已经生效，不会还原。
func (r *recoverResult) explain() (out []string) {
	switch {
	case r.Committed != nil && *r.Committed:
		out = slices.Clone(textRecoverDone)
	case len(r.Restored) > 0:
		out = append([]string{textRecoverBack}, bullets(shortAll(r.Restored))...)
	default:
		out = []string{textRecoverNone}
	}
	if len(r.Kept) > 0 {
		out = append(append(out, textRecoverKept), bullets(shortAll(r.Kept))...)
	}
	if len(r.Left) > 0 {
		out = append(append(out, textRecoverLeft), bullets(shortAll(r.Left))...)
	}
	return out
}

// bundle 是按用途归在一起的文件。技能目录里的多个文件合成一项。
type bundle struct {
	path  string
	kinds []string
	files []*fileRow
}

func bundles(items []*planRow, files []*fileRow) (out []*bundle) {
	for _, f := range files {
		real := txn.Physical(f.Path)
		var kinds []string
		key := f.Path
		for _, i := range items {
			if i.Action == actNone || i.Action == actBlocked || i.Action == actKept {
				continue
			}
			if at := txn.Physical(i.Path); real != at && !strings.HasPrefix(real, at+"/") {
				continue
			}
			kind, _, _ := strings.Cut(i.ID, ":")
			if !slices.Contains(kinds, kind) {
				kinds = append(kinds, kind)
			}
			if kind == "skill" && key == f.Path {
				key = i.Path
			}
		}
		n := slices.IndexFunc(out, func(b *bundle) bool { return b.path == key })
		if n < 0 {
			n, out = len(out), append(out, &bundle{path: key, kinds: kinds})
		}
		out[n].files = append(out[n].files, f)
	}
	for _, b := range out {
		if len(b.files) == 1 {
			b.path = b.files[0].Path
		}
	}
	return out
}

// 菜单项的动作。
type (
	showFiles struct{ *bundle }
	overwrite struct{ id string }
	proceed   struct{}
)

func (b *bundle) option(undo bool) option {
	verb, many, why := verbs[b.files[0].Change], "", []string{}
	if len(b.files) > 1 {
		many = sprintf(textFileCount, len(b.files))
	}
	for _, f := range b.files {
		if f.Change != b.files[0].Change {
			verb = textVerbMixed
		}
	}
	for _, kind := range b.kinds {
		if use := fileUses[kind]; use != "" {
			why = append(why, use)
		}
	}
	detail := strings.Join(why, "；")
	if undo {
		detail = textFileUndo
	}
	if f := b.files[0]; f.Real != "" {
		detail += "。" + sprintf(textFileLink, short(f.Real))
	}
	return option{label: verb + " " + short(b.path) + many, value: showFiles{b}, detail: detail}
}

func (b *bundle) lines() (out []string) {
	for _, f := range b.files {
		out = append(out, "", verbs[f.Change]+" "+f.Path)
		switch {
		case f.Diff != nil && *f.Diff != "":
			out = append(out, strings.Split(*f.Diff, "\n")...)
		case f.Change == "delete":
			if data, err := os.ReadFile(f.target()); err == nil {
				out = append(append(out, textWholeDelete), splitLines(string(data))...)
			} else {
				out = append(out, textWholeDeleteOnly)
			}
		case f.Source != "":
			if data, err := os.ReadFile(f.Source); err == nil {
				out = append(append(out, textWholeCreate), splitLines(string(data))...)
			} else {
				out = append(out, sprintf(textWholeCopy, f.Source))
			}
		}
	}
	return out[1:]
}

func (r *checkReport) nextSteps() []string {
	have := map[string]bool{}
	for _, c := range r.Components {
		have[c.Name] = c.State == stateCurrent
	}
	roles := r.registry().Roles
	out := []string{textNextTitle, textNextNew}
	if n := slices.IndexFunc(trials, func(t [2]string) bool { return slices.Contains(roles, t[0]) }); n >= 0 {
		out = append(out, sprintf(textNextTry, trials[n][1]))
		if trials[n][0] == "reviewer" && slices.Contains(roles, "dev") && have["hc"] && have["herdr-app"] && have["handoff"] {
			out = append(out, textNextDev)
		}
	} else {
		out = append(out, textNextRoles)
	}
	if have["hv"] {
		out = append(out, textNextHV...)
	} else {
		out = append(out, textNextNoHV)
	}
	if have["ask-human"] {
		return append(out, textNextPhone)
	}
	return append(out, textNextNoPhone)
}

// picks 是用户在菜单中的选择。
type picks struct {
	clients, kinds, roles map[string]bool
	use                   map[string]string // 为角色指定的客户端
}

type menuApp struct {
	*interrupts
	ui       display
	report   *checkReport
	picked   *picks
	farewell []string // 离开后再打印一遍，方便复制其中的命令
}

// menu 打开菜单，返回退出码。
func (i *interrupts) menu() int {
	app := &menuApp{interrupts: i}
	if term := os.Getenv("TERM"); term == "" || term == "dumb" {
		i.polite.Store(true)
		app.ui = &plainMenu{i, bufio.NewReader(os.Stdin)}
	} else {
		i.writing.Lock() // 切换期间收到信号时，等到能复原之后再退出
		s, restore, err := openScreen()
		if err == nil {
			i.restore = restore
		}
		i.writing.Unlock()
		if err != nil {
			return fail(err)
		}
		defer restore()
		app.ui = s
	}
	err := app.run()
	i.restore()
	if err != nil && !errors.Is(err, errQuit) {
		return fail(err)
	}
	if len(app.farewell) == 0 {
		app.farewell = []string{textNothingWritten}
	}
	fmt.Println(strings.Join(app.farewell, "\n"))
	return 0
}

// pick 显示菜单，返回选中项的值，返回上一层时为 nil。
func (a *menuApp) pick(title string, text []string, options []option) (any, error) {
	n, err := a.ui.menu(title, text, options, 0)
	if err != nil || n < 0 {
		return nil, err
	}
	return options[n].value, nil
}

func (a *menuApp) tell(title string, text ...string) error {
	_, err := a.ui.menu(title, text, nil, 0)
	return err
}

func (a *menuApp) check(text string) (*checkReport, error) {
	a.ui.busy(text)
	return setupCheck()
}

// 主菜单的动作。
type homeAction int

const (
	doSelect homeAction = iota + 1
	doUndo
	doHelp
	doExit
)

func (a *menuApp) run() error {
	for {
		report, err := a.check(textChecking)
		if err != nil {
			if len(a.farewell) == 0 {
				a.farewell = []string{sprintf(textCheckFailed, err)}
			}
			return a.tell(textCheckFailedTitle, err.Error(), "", textNoFileChanged)
		}
		a.report = report
		if report.Unfinished {
			if done, err := a.recover(); err != nil || !done {
				return err
			}
			continue
		}
		action, err := a.home()
		if err != nil {
			return err
		}
		leave := false
		switch action {
		case doSelect:
			leave, err = a.choose()
		case doUndo:
			err = a.undo()
		case doHelp:
			err = a.tell(textMenuHelp, report.nextSteps()[1:]...)
		default:
			return nil
		}
		if err != nil || leave {
			return err
		}
	}
}

func (a *menuApp) home() (any, error) {
	r := a.report
	text := []string{textHomeIntro, "", textHomePrograms}
	for _, c := range r.Components {
		mark, state := "✓", ""
		if word := componentStates[c.State]; word != "" {
			mark, state = "×", "。"+word
		}
		line := "  " + mark + " " + c.Name + "：" + c.Use + state
		if c.Detail != "" {
			line += "，" + c.Detail
		}
		text = append(text, line)
	}
	text = append(text, "", textHomeClients)
	none := true
	for _, c := range r.Clients {
		if !c.Installed {
			continue
		}
		none = false
		word := stateTitles[stateCurrent]
		for _, state := range []string{stateMissing, stateOutdated, stateModified, stateConflict} { // 后面的优先
			if slices.ContainsFunc(r.Items, func(i *checkRow) bool { return i.Recommended && i.slot() == c.Name && i.State == state }) {
				word = stateTitles[state]
			}
		}
		text = append(text, "  "+c.Name+"："+word)
	}
	if none {
		text = append(text, textHomeNoClient)
	}
	for _, w := range r.Warnings {
		text = append(text, w.caution()...)
	}
	recommended, settled := 0, true
	for _, i := range r.Items {
		if i.Recommended {
			recommended++
			settled = settled && i.State == stateCurrent
		}
	}
	ready := ""
	if recommended > 0 && settled {
		ready = textHomeReady
	} else if recommended > 0 && len(r.Todo) == 0 {
		ready = textHomeStuck
	}
	return a.pick(textHomeTitle, text, []option{
		{label: textMenuSelect, value: doSelect, detail: textMenuSelectHelp + ready},
		{label: textMenuUndo, value: doUndo}, {label: textMenuHelp, value: doHelp}, {label: textMenuExit, value: doExit}})
}

func (a *menuApp) recover() (bool, error) {
	text, keep, button := textRecoverAsk, false, textRecoverButton
	for {
		v, err := a.pick(textRecoverTitle, text, []option{{label: button, value: true}, {label: textRecoverLater, value: false}})
		if err != nil || v != true {
			return false, err
		}
		a.ui.busy(textRecovering)
		done, err := a.setupRecover(keep)
		if err == nil {
			a.farewell = done.explain()
			return true, a.tell(textRecovered, a.farewell...)
		}
		text = []string{err.Error()}
		if c, ok := errors.AsType[txn.Conflict](err); ok {
			// 命令行的用法在菜单中不适用。
			text, keep, button = []string{c.Reason}, true, textRecoverKeep
		}
	}
}

// 选择

func (a *menuApp) installed() (out []string) {
	for _, c := range a.report.Clients {
		if c.Installed {
			out = append(out, c.Name)
		}
	}
	return out
}

func (a *menuApp) defaults() {
	a.picked = &picks{map[string]bool{}, map[string]bool{"skill": true, "prompt": true}, map[string]bool{}, map[string]string{}}
	for _, c := range a.installed() {
		a.picked.clients[c] = true
	}
	if a.report.registry().State == stateMissing { // 已经有自己的角色时不推荐
		a.picked.roles["dev"], a.picked.roles["reviewer"] = true, true
	}
}

// usable 是可以分给角色的客户端：勾选的。一个都没有勾选时只配置角色，可用全部已安装的。
func (a *menuApp) usable() []string {
	ready := slices.DeleteFunc(a.installed(), func(c string) bool { return launchName(c) == "" })
	chosen := slices.DeleteFunc(slices.Clone(ready), func(c string) bool { return !a.picked.clients[c] })
	if len(chosen) == 0 {
		return ready
	}
	return chosen
}

// clientFor 返回角色使用的客户端：用户指定的，其次是默认的，默认的没有勾选时换成勾选的。
func (a *menuApp) clientFor(role string) (chosen, usual string) {
	command, _ := a.report.registry().Missing.get(role)
	if words, err := splitWords(command); err == nil && len(words) > 0 {
		usual = filepath.Base(words[0])
	}
	ready := a.usable()
	if chosen = a.picked.use[role]; slices.Contains(ready, chosen) {
		return chosen, usual
	}
	if slices.Contains(ready, usual) || len(ready) == 0 {
		return usual, usual
	}
	return ready[0], usual
}

// 选择页的动作。
type (
	toggleClient string
	toggleKind   string
	toggleRole   string
	changeUse    struct{}
)

// choose 让用户勾选，直到写入完成或返回。leave 表示写入后直接退出。
func (a *menuApp) choose() (leave bool, err error) {
	if a.picked == nil {
		a.defaults()
	}
	for at := 0; ; {
		options := a.options()
		n, err := a.ui.menu(textMenuSelect, []string{textSelectIntro}, options, min(at, len(options)-1))
		if err != nil || n < 0 {
			return false, err
		}
		at = n
		flip := func(m map[string]bool, key string) { m[key] = !m[key] }
		switch v := options[n].value.(type) {
		case toggleClient:
			flip(a.picked.clients, string(v)) // 取消勾选的客户端不再分给角色
			maps.DeleteFunc(a.picked.use, func(_, c string) bool { return c == string(v) })
		case toggleKind:
			flip(a.picked.kinds, string(v))
		case toggleRole:
			flip(a.picked.roles, string(v))
		case changeUse:
			err = a.changeClients()
		case proceed:
			if q := a.wanted(); len(q.Names)+len(q.Roles) == 0 {
				err = a.tell(textNoneTitle, textNoneText)
			} else if done, out, e := a.preview(q); e != nil || done {
				return out, e
			}
		}
		if err != nil {
			return false, err
		}
	}
}

// rows 列出选择页中一类设置涉及的项目。
func (a *menuApp) rows(kind string) (out []*checkRow) {
	for _, i := range a.report.Items {
		if i.Kind == kind && (kind == "zsh" || kind == "card" || a.picked.clients[i.slot()]) {
			out = append(out, i)
		}
	}
	return out
}

func (a *menuApp) options() (out []option) {
	head := textPickClients
	for _, c := range a.installed() {
		out = append(out, option{label: c, value: toggleClient(c), box: true, marked: a.picked.clients[c], head: head})
		head = ""
	}
	head = textPickKinds
	for _, kind := range kindOrder {
		rows := a.rows(kind)
		if len(rows) == 0 {
			continue
		}
		same, words, detail := true, []string{}, kindWhy[kind]
		for _, r := range rows {
			same = same && r.State == rows[0].State
			words = append(words, r.slot()+" "+stateTitles[r.State])
			if why := strings.TrimRight(r.Detail, "。") + "。"; r.Detail != "" && (r.State == stateConflict || r.State == stateUnavailable) && !strings.Contains(detail, why) {
				detail += why
			}
		}
		word, tag := strings.Join(words, "，"), textOptional
		if same {
			word = stateTitles[rows[0].State]
		}
		if kind == "skill" || kind == "prompt" {
			tag = textRecommended
		}
		out = append(out, option{label: kindTitles[kind] + tag + "：" + word, value: toggleKind(kind), detail: detail, box: true, marked: a.picked.kinds[kind], head: head})
		head = ""
	}
	r := a.report.registry()
	head = textPickRoles
	if len(r.Roles) > 0 {
		head += sprintf(textPickHave, strings.Join(r.Roles, "、"))
	}
	wanted := false
	for _, kv := range r.Missing {
		name := kv[0]
		client, _ := a.clientFor(name)
		wanted = wanted || a.picked.roles[name]
		out = append(out, option{label: sprintf(textPickRole, name, roleUses[name], client), value: toggleRole(name), box: true, marked: a.picked.roles[name], head: head})
		head = ""
	}
	if r.State == stateConflict {
		out = append(out, option{label: textRolesStuck, detail: r.Detail, head: head})
	} else if wanted && len(a.usable()) > 1 {
		out = append(out, option{label: textChangeClient, value: changeUse{}, detail: textChangeClientHelp})
	}
	return append(out, option{label: textPickGo, value: proceed{}, head: textPickReady})
}

func (a *menuApp) changeClients() error {
	for at := 0; ; {
		var roles []string
		var options []option
		for _, kv := range a.report.registry().Missing {
			if a.picked.roles[kv[0]] {
				client, _ := a.clientFor(kv[0])
				roles = append(roles, kv[0])
				options = append(options, option{label: kv[0] + "：" + client, value: true})
			}
		}
		n, err := a.ui.menu(textChangeClient, []string{textChangeIntro}, options, at)
		if err != nil || n < 0 {
			return err
		}
		at = n
		usable := a.usable()
		now, _ := a.clientFor(roles[n])
		a.picked.use[roles[n]] = usable[(slices.Index(usable, now)+1)%len(usable)]
	}
}

// wanted 是勾选结果对应的命令行参数。
func (a *menuApp) wanted() request {
	q := request{Names: []string{}, Roles: []string{}, Overwrite: []string{}}
	for _, kind := range kindOrder {
		if a.picked.kinds[kind] {
			for _, r := range a.rows(kind) {
				q.Names = append(q.Names, r.ID)
			}
		}
	}
	for _, kv := range a.report.registry().Missing {
		if name := kv[0]; a.picked.roles[name] {
			if client, usual := a.clientFor(name); client == usual {
				q.Names = append(q.Names, "role:"+name)
			} else {
				q.Roles = append(q.Roles, name+"="+quote(launchName(client)))
			}
		}
	}
	return q
}

// 预览、写入与撤销

// warned 报告这条说明是否已在检查页中作为提醒完整显示过。
func (a *menuApp) warned(note string) bool {
	return slices.ContainsFunc(a.report.Warnings, func(w warning) bool { return strings.HasPrefix(note, w.Message) })
}

func sentence(s string) string { return strings.TrimRight(s, "。") + "。" }

// preview 显示改动并在确认后写入。done 表示不再回到选择页，leave 表示退出菜单。
func (a *menuApp) preview(q request) (done, leave bool, err error) {
	for at := 0; ; {
		a.ui.busy(textPlanning)
		plan, err := setupPlan(q)
		if err != nil {
			return false, false, a.tell(textNoPreview, err.Error())
		}
		files := bundles(plan.Items, plan.Files)
		text := []string{textPreviewNone}
		if len(files) > 0 {
			text[0] = textPreviewIntro
		}
		stuck := false
		for _, i := range plan.Items {
			if i.Action == actBlocked {
				if !stuck {
					text, stuck = append(text, "", textPreviewStuck), true
				}
				why, _, _ := strings.Cut(i.Detail, textAddOverwriteMark)
				text = append(text, "- "+titleOf(i.ID)+"："+stateTitles[i.State]+"。"+why)
			}
		}
		if len(files) > 0 && len(plan.Notes) > 0 {
			text = append(text, "", textPreviewAfter)
			seen := false
			for _, n := range plan.Notes {
				if a.warned(n) {
					seen = true
				} else {
					text = append(text, "- "+sentence(n))
				}
			}
			if seen {
				for _, w := range a.report.Warnings {
					text = append(text, "- "+w.reminder()+"。")
				}
			}
		}
		var options []option
		for _, b := range files {
			options = append(options, b.option(false))
		}
		for _, i := range plan.Items {
			if i.State == stateModified {
				options = append(options, option{label: sprintf(textReplace, titleOf(i.ID)), value: overwrite{i.ID}, detail: textReplaceHelp, box: true, marked: slices.Contains(q.Overwrite, i.ID)})
			}
		}
		if len(files) > 0 {
			options = append(options, option{label: sprintf(textConfirm, len(plan.Files)), value: proceed{}, detail: textConfirmHelp})
		}
		if at, err = a.ui.menu(textPreviewTitle, text, options, max(0, min(at, len(options)-1))); err != nil || at < 0 {
			return false, false, err
		}
		switch v := options[at].value.(type) {
		case showFiles:
			err = a.tell(textDetails, v.lines()...)
		case overwrite:
			if n := slices.Index(q.Overwrite, v.id); n >= 0 {
				q.Overwrite = slices.Delete(q.Overwrite, n, n+1)
			} else {
				q.Overwrite = append(q.Overwrite, v.id)
			}
		case proceed:
			a.ui.busy(textWriting)
			wrote, failed := a.setupApply(q, plan.Digest)
			if failed == nil {
				leave, err = a.finish(q, wrote)
				return true, leave, err
			}
			home := false
			if home, err = a.failed(textWriteFailed, failed); home {
				return true, false, err
			}
			at = 0
		}
		if err != nil {
			return false, false, err
		}
	}
}

func (a *menuApp) finish(q request, wrote *setupResult) (leave bool, err error) {
	head := sprintf(textWrote, len(wrote.Files))
	if wrote.Backup != "" {
		head += sprintf(textWroteBackup, short(wrote.Backup))
	}
	summary := []string{head}
	report, err := a.check(textRechecking)
	if err != nil {
		summary, report = append(summary, sprintf(textRecheckFailed, err)), a.report
	} else {
		var wrong []string
		for _, name := range q.Names {
			role, isRole := strings.CutPrefix(name, "role:")
			if isRole && !slices.Contains(report.registry().Roles, role) {
				wrong = append(wrong, sprintf(textRoleNotSaved, role))
			}
			for _, i := range report.Items {
				if i.ID == name && i.State != stateCurrent {
					wrong = append(wrong, titleOf(name)+"："+stateTitles[i.State])
				}
			}
		}
		for _, r := range q.Roles {
			if name, _, _ := strings.Cut(r, "="); !slices.Contains(report.registry().Roles, name) {
				wrong = append(wrong, sprintf(textRoleNotSaved, name))
			}
		}
		if len(wrong) == 0 {
			summary = append(summary, textRecheckGood)
		} else {
			summary = append(append(summary, textRecheckBad), bullets(wrong)...)
		}
	}
	for _, n := range wrote.Notes {
		if !a.warned(n) && n != textNoteNew {
			summary = append(summary, "- "+sentence(n))
		}
	}
	summary = append(append(summary, ""), report.nextSteps()...)
	for _, w := range report.Warnings {
		summary = append(summary, "- "+w.reminder()+"。")
	}
	a.picked = nil
	a.farewell = append(slices.Clone(summary), "", textFarewellUndo)
	v, err := a.pick(textFinished, summary, []option{{label: textFinishExit, value: true}, {label: textFinishHome, value: false}})
	return v == true, err
}

// failed 显示写入或撤销的错误。错误说明里写了文件是否已经改动，这里不另下结论。返回是否要先回主菜单处理。
func (a *menuApp) failed(title string, cause error) (home bool, err error) {
	a.farewell = []string{title + "：" + cause.Error()}
	if err := a.tell(title, cause.Error()); err != nil {
		return false, err
	}
	report, again := a.check(textRechecking)
	return again != nil || report.Unfinished, nil
}

func (a *menuApp) undo() error {
	a.ui.busy(textFinding)
	found, err := a.setupUndo([]string{}, "", true)
	if err != nil {
		return a.tell(textUndoTitle, err.Error())
	}
	if len(found.Items) == 0 {
		return a.tell(textUndoTitle, textUndoNothing)
	}
	options := []option{{label: textUndoAll, value: []string{}, detail: textUndoAllHelp}}
	for _, i := range found.Items {
		detail := short(i.Path)
		if len(i.Clients) > 0 {
			detail += sprintf(textUndoShared, strings.Join(i.Clients, "、"))
		}
		options = append(options, option{label: titleOf(i.ID), value: []string{i.ID}, detail: detail})
	}
	v, err := a.pick(textUndoTitle, []string{textUndoIntro}, options)
	if names, ok := v.([]string); ok && err == nil {
		return a.remove(names)
	}
	return err
}

func (a *menuApp) remove(names []string) error {
	for at := 0; ; {
		a.ui.busy(textPlanning)
		plan, err := a.setupUndo(names, "", true)
		if err != nil {
			return a.tell(textNoUndo, err.Error())
		}
		text, more := []string{textRemoveIntro}, []string{}
		kept := 0
		for _, i := range plan.Items {
			line := "- " + titleOf(i.ID) + "：" + i.Detail
			if i.Action == actKept {
				if kept++; kept == 1 {
					text = append(text, "", textRemoveKept)
				}
				text = append(text, line)
			} else if i.Detail != "" {
				more = append(more, line)
			}
		}
		text = append(text, more...)
		var options []option
		for _, b := range bundles(plan.Items, plan.Files) {
			options = append(options, b.option(true))
		}
		if kept < len(plan.Items) {
			options = append(options, option{label: textRemoveConfirm, value: proceed{}})
		}
		if at, err = a.ui.menu(textRemoveTitle, text, options, max(0, min(at, len(options)-1))); err != nil || at < 0 {
			return err
		}
		if v, ok := options[at].value.(showFiles); ok {
			if err := a.tell(textDetails, v.lines()...); err != nil {
				return err
			}
			continue
		}
		a.ui.busy(textRemoving)
		if _, failed := a.setupUndo(names, plan.Digest, false); failed != nil {
			if home, err := a.failed(textRemoveFailed, failed); err != nil || home {
				return err
			}
			at = 0
			continue
		}
		a.picked = nil
		a.farewell = []string{textRemoved, textRemovedNew}
		if kept > 0 {
			a.farewell[0] += textRemovedKept
		}
		return a.tell(textRemovedTitle, a.farewell...)
	}
}
