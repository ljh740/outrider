package hv

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/buildinfo"
)

func (a *app) run(args []string) error {
	if len(args) > 0 {
		// 以 _ 开头的是内部子命令，由 hv 自己启动。
		switch rest := args[1:]; args[0] {
		case "_lease":
			if len(rest) == 1 {
				return a.serveLease(rest[0])
			}
		case "_hold":
			if len(rest) == 3 {
				idle, _ := strconv.Atoi(rest[1])
				begin, _ := strconv.ParseInt(rest[2], 10, 64)
				return a.serveHold(rest[0], idle, time.Unix(0, begin))
			}
		case "_stream":
			if len(rest) == 6 {
				return a.serveStream(rest)
			}
		case "add":
			return a.runAdd(rest)
		case "doctor":
			if _, err := (flags{usage: usageDoctor}).parse(rest, 0, 0); err != nil {
				return err
			}
			return a.doctor()
		case "version":
			if _, err := (flags{usage: usageVersion}).parse(rest, 0, 0); err != nil {
				return err
			}
			info, err := buildinfo.Fingerprint()
			if err != nil {
				return err
			}
			return printJSON(info)
		case "connect", "disconnect", "exec", "run", "batch", "file", "get", "read", "wait":
			return a.runRoute(args[0], rest)
		}
	}
	return a.runVisit(args)
}

func (a *app) runAdd(args []string) error {
	var o addOptions
	f := flags{usage: usageAdd, bools: map[string]*bool{"--dry-run": &o.dryRun, "--json": &o.printJSON}, texts: map[string]*string{"--name": &o.name, "--digest": &o.digest}}
	unset := "\x00"
	o.name, o.digest = unset, unset
	rest, err := f.parse(args, 1, 1)
	if err != nil {
		return err
	}
	o.named, o.hasDigest = o.name != unset && o.name != "", o.digest != unset
	return a.add(rest[0], o)
}

func (a *app) runRoute(action string, args []string) error {
	var once bool
	idle := defaultIdle
	o := execOptions{timeout: 60}
	f := flags{usage: usageRoute[action], bools: map[string]*bool{"--once": &once}, texts: map[string]*string{}, ints: map[string]*int{}}
	switch action {
	case "connect", "disconnect":
		f.bools = nil
		if action == "connect" {
			f.ints["--idle"] = &idle
		}
		rest, err := f.parse(args, 1, 1)
		if err != nil {
			return err
		}
		if action == "connect" {
			return a.connect(rest[0], idle)
		}
		return a.disconnect(rest[0])
	case "get", "read", "wait", "batch":
		rest, err := f.parse(args, 1, 1)
		if err != nil {
			return err
		}
		if action == "batch" {
			return a.batch(rest[0], once)
		}
		return a.follow(action, rest[0], once)
	case "file":
		if slices.Contains(args, "--") {
			return f.fail(textOnePath)
		}
		rest, err := f.parse(args, 3, 3)
		if err != nil {
			return err
		}
		if rest[0] != "read" {
			return f.fail(textOnlyRead)
		}
		return a.readFile(rest[1], once, rest[2])
	}
	// exec 和 run：-- 之后是远端程序及其参数，原样传递。
	var argv []string
	if n := slices.Index(args, "--"); n >= 0 {
		args, argv = args[:n], args[n+1:]
	}
	f.texts["--cwd"] = &o.cwd
	if action == "exec" {
		f.ints["--timeout"], f.bools["-i"], f.bools["--json"] = &o.timeout, &o.stdin, &o.json
	} else {
		f.bools["--outlive-parent"] = &o.outliveParent
	}
	rest, err := f.parse(args, 1, 1)
	switch {
	case err != nil:
		return err
	case len(argv) == 0 || argv[0] == "":
		return f.fail(textNeedProgram)
	case o.timeout < 1 || o.timeout > 600:
		return f.fail(textTimeoutRange)
	case action == "exec":
		return a.exec(rest[0], once, o, argv)
	}
	return a.start(rest[0], once, o, argv)
}

// visitOptions 是菜单、快照、接入和映射共用的选项。
type visitOptions struct {
	host, space, tab, target           string
	idle                               int
	peek, json, newTab, observe, mount bool
}

func (a *app) runVisit(args []string) error {
	// 代理由 App 启动，参数固定。
	if len(args) == 3 && args[0] == "--bridge" {
		return a.bridge(args[1], args[2])
	}
	o := visitOptions{idle: defaultIdle}
	version, unset := false, "\x00"
	o.space = unset
	f := flags{usage: usageVisit,
		bools: map[string]*bool{"--version": &version, "-p": &o.peek, "--peek": &o.peek, "--json": &o.json, "-n": &o.newTab, "--new-tab": &o.newTab,
			"-o": &o.observe, "--observe": &o.observe, "-m": &o.mount, "--mount": &o.mount},
		texts: map[string]*string{"-s": &o.space, "--space": &o.space}, ints: map[string]*int{"--idle": &o.idle}}
	rest, err := f.parse(args, 0, 2)
	if err != nil {
		return err
	}
	if version {
		fmt.Println("hv", buildinfo.Current().Version)
		return nil
	}
	rest = append(rest, "", "")
	o.host, o.target = rest[0], rest[1]
	hasSpace := o.space != unset
	if !hasSpace {
		o.space = ""
	}
	if strings.Contains(o.host, "/") {
		parts := strings.Split(o.host, "/")
		if hasSpace || slices.Contains(parts, "") || len(parts) > 3 {
			return f.fail(textPathUsage)
		}
		o.host, o.space, hasSpace = parts[0], parts[1], true
		if len(parts) == 3 {
			o.tab = parts[2]
		}
	}
	switch {
	case o.idle < 0:
		return f.fail(textIdleNegative)
	case o.host != "" && !aliasRE.MatchString(o.host):
		return f.fail(textHostUsage)
	case o.json && !o.peek:
		return f.fail(textJSONUsage)
	case o.peek && (o.host == "" || o.mount || o.newTab || o.target != ""):
		return f.fail(textPeekUsage)
	case o.peek:
		return a.snapshot(o)
	case o.tab != "" && (o.mount || o.target != ""):
		return f.fail(textTabUsage)
	case o.tab != "" && !o.newTab && !interactive():
		return f.fail(textNeedTTY)
	case o.tab != "":
		return a.openPath(o)
	case o.newTab:
		return f.fail(textNewTabUsage)
	}
	switch o.host {
	case "list", "unmount", "sync", "recover":
		if hasSpace || o.mount || o.observe || (o.target != "") != (o.host != "list") {
			return f.fail(textMappingUsage)
		}
		switch o.host {
		case "list":
			return a.listMappings()
		case "sync":
			return a.syncTarget(o.target)
		case "recover":
			return a.recoverMapping(o.target)
		}
		return a.unmount(o.target)
	}
	if o.target != "" || (o.mount || hasSpace) && (o.space == "" || o.host == "") {
		return f.fail(textSpaceUsage)
	}
	if !o.mount && !interactive() {
		return f.fail(textNeedTTY)
	}
	return a.menus(o)
}

// menus 依次显示设备、Space 和 Tab。给出主机时只访问这一台。
func (a *app) menus(o visitOptions) error {
	note := ""
	for {
		host := o.host
		if host == "" {
			var err error
			if host, err = a.pickDevice(note); err != nil {
				return err
			}
		}
		origin, err := a.local()
		if err == nil {
			err = a.browse(host, origin, o)
		}
		if o.host != "" || err != nil && final(err) {
			return err
		}
		if note = ""; err != nil {
			note = err.Error()
		}
	}
}

// pickDevice 列出登记的设备和 SSH 配置中的主机，不连接任何一台。
func (a *app) pickDevice(note string) (string, error) {
	for {
		known, err := a.targets()
		if err != nil {
			return "", err
		}
		var options []option
		for _, host := range known.names {
			options = append(options, option{host + " · HC " + known.by[host].Kind, host})
		}
		for _, host := range a.aliases() {
			if _, ok := known.by[host]; !ok {
				options = append(options, option{host, host})
			}
		}
		picked, err := a.choose(menu{title: textDevices, options: options, action: actionManual, note: note})
		switch v := picked.(type) {
		case string:
			return v, nil
		case nil:
			if err == nil {
				err = errQuit
			}
			return "", err
		}
		host, err := a.line(textAlias)
		if err != nil {
			return "", err
		}
		if aliasRE.MatchString(host) {
			return host, nil
		}
		note = textBadAlias
	}
}

// 菜单项代表的操作。
type (
	openSpace  string
	mountSpace string
	openMap    string
	closeMap   string
	syncMap    string
)

type labeled struct{ id, name string }

// spaceLabels 按清单顺序列出 Space，同名时加上 ID 的末尾以便区分。
func spaceLabels(rows []row) (all []labeled) {
	count := map[string]int{}
	for _, r := range rows {
		if !slices.ContainsFunc(all, func(l labeled) bool { return l.id == r.SpaceID }) {
			all = append(all, labeled{r.SpaceID, r.Space})
			count[r.Space]++
		}
	}
	for i, l := range all {
		if count[l.name] > 1 {
			all[i].name = fmt.Sprintf("[%s] %s", l.id[max(0, len(l.id)-6):], l.name)
		}
	}
	return
}

func labelOf(labels []labeled, id string) string {
	for _, l := range labels {
		if l.id == id {
			return l.name
		}
	}
	return ""
}

func modeName(observe bool) string {
	if observe {
		return textObserve
	}
	return textInteract
}

// deviceOptions 是设备一层的菜单：全部 Space，然后是其中的 agent。
func deviceOptions(rows []row, labels []labeled, mapped map[string]mapping) (all []option) {
	for _, l := range labels {
		marker := ""
		if m, ok := mapped[l.id]; ok {
			marker = mappingMark(m) + "  "
		}
		all = append(all, option{fmt.Sprintf("%sSpace  %s  (%d Tabs)", marker, l.name, len(groups(inSpace(rows, l.id)))), openSpace(l.id)})
	}
	for _, r := range rows {
		if r.Agent {
			state := r.Status
			if name := statusNames[state]; name != "" {
				state = name
			}
			all = append(all, option{fmt.Sprintf("%s  %s %s  %s / %s  %s", r.Address, r.Program, r.Name, labelOf(labels, r.SpaceID), r.Tab, state), []row{r}})
		}
	}
	return
}

func mappingMark(m mapping) string {
	if m.complete {
		return textConnected
	}
	return textDrifted
}

// spaceOptions 是一个 Space 内的菜单：映射操作，然后是各 Tab。
func spaceOptions(rows []row, id string, mapped map[string]mapping) (all []option) {
	m, ok := mapped[id]
	if ok {
		all = []option{{textOpenLocal, openMap(m.key)}, {textCloseLocal, closeMap(m.key)}, {textSyncTabs, syncMap(m.key)}}
	} else {
		all = []option{{textMountSpace, mountSpace(id)}}
	}
	for _, g := range groups(inSpace(rows, id)) {
		first := g.rows[0]
		detail := first.Program + "  " + first.Address
		if len(g.rows) > 1 {
			detail = fmt.Sprintf(textPanes, len(g.rows))
		}
		prefix := ""
		if s, ok := m.states[g.id]; ok {
			prefix = s.State + " · "
		}
		all = append(all, option{prefix + first.Tab + "  " + detail, g.rows})
	}
	return
}

// pickPane 在一个 Tab 的多个窗格中选择，返回上一级时为空。
func (a *app) pickPane(rows []row) (*row, error) {
	if len(rows) == 1 {
		return &rows[0], nil
	}
	var options []option
	for i, r := range rows {
		options = append(options, option{clean(r.Address + "  " + r.Program + "  " + r.Name), &rows[i]})
	}
	picked, err := a.choose(menu{title: textPickPane, options: options})
	r, _ := picked.(*row)
	return r, err
}

// browser 是停留在一台设备上的菜单。
type browser struct {
	*app
	host, origin string
	o            visitOptions
	rows         []row
	labels       []labeled
	space        string // 当前所在的 Space，为空时在设备一层
	note         string
}

func (a *app) browse(host, origin string, o visitOptions) error {
	b := &browser{app: a, host: host, origin: origin, o: o}
	if err := b.refresh(); err != nil {
		return err
	}
	if o.space != "" {
		var err error
		if b.space, err = resolveSpace(b.rows, o.space); err != nil {
			return err
		}
		if o.mount {
			local, err := a.mount(host, origin, inSpace(b.rows, b.space), o.observe, o.idle, false)
			if err == nil {
				fmt.Println(local)
			}
			return err
		}
	}
	for {
		again, err := b.step()
		if err != nil && final(err) || !again {
			return err
		}
		if err != nil {
			b.note = clean(err.Error())
		}
	}
}

func (b *browser) refresh() error {
	fmt.Printf(textReading+"\n", b.host)
	rows, err := b.catalog(b.host, b.origin, nil)
	if err != nil {
		return err
	}
	b.rows, b.labels = rows, spaceLabels(rows)
	if b.space != "" && labelOf(b.labels, b.space) == "" {
		b.space, b.note = "", textSpaceGone
	}
	return nil
}

// step 显示一次菜单并执行所选操作。返回假时离开这台设备。
func (b *browser) step() (again bool, err error) {
	mapped, warning := b.mappings(b.host, b.origin)
	if warning != nil && final(warning) {
		return false, warning
	}
	title, options := textSpacesAndAgents, deviceOptions(b.rows, b.labels, mapped)
	if b.space != "" {
		title, options = labelOf(b.labels, b.space), spaceOptions(b.rows, b.space, mapped)
	}
	note := b.note
	if m, ok := mapped[b.space]; ok && note == "" {
		note = fmt.Sprintf(textMappingNote, mappingMark(m), modeName(m.observe), m.count)
	}
	if warning != nil {
		note = clean(warning.Error())
	}
	picked, err := b.choose(menu{title: fmt.Sprintf("%s · %s  /  %s", modeName(b.o.observe), b.host, title), options: options, action: actionRefresh, note: note,
		watch: func() bool {
			now, err := b.mappings(b.host, b.origin)
			return (err == nil) != (warning == nil) || !reflect.DeepEqual(now, mapped)
		}})
	if err != nil {
		return false, err
	}
	b.note = ""
	switch v := picked.(type) {
	case nil:
		if b.space == "" {
			return false, nil
		}
		b.space = ""
	case action:
		if err := b.refresh(); err != nil {
			return false, err
		}
	case openSpace:
		b.space = string(v)
	case mountSpace:
		_, err = b.mount(b.host, b.origin, inSpace(b.rows, string(v)), b.o.observe, b.o.idle, false)
	case openMap:
		err = b.openMapping(string(v))
	case closeMap:
		err = b.disconnectSpace(string(v))
	case syncMap:
		err = b.syncSpace(string(v))
	case []row:
		r, pickErr := b.pickPane(v)
		if pickErr != nil || r == nil {
			return true, pickErr
		}
		if err = b.open(b.host, b.origin, *r, b.o.observe, b.o.idle); err == nil {
			b.note = fmt.Sprintf(textLeft, r.Address)
		}
		fmt.Println()
	}
	return true, err
}

func (b *browser) confirm(title, note, no, yes string) (bool, error) {
	picked, err := b.choose(menu{title: title, note: note, options: []option{{no, false}, {yes, true}}})
	return picked == true, err
}

func (b *browser) disconnectSpace(key string) error {
	sure, err := b.confirm(fmt.Sprintf(textConfirmClose, b.host, labelOf(b.labels, b.space)), textCloseNote, textKeep, textCloseAll)
	if err != nil || !sure {
		return err
	}
	if err := b.closeMapping(key); err != nil {
		return err
	}
	b.note = textUnmounted
	return nil
}

func (b *browser) syncSpace(key string) error {
	space := b.space
	rows, err := b.catalog(b.host, b.origin, nil)
	if err != nil {
		return err
	}
	b.rows, b.labels = rows, spaceLabels(rows)
	members := inSpace(rows, space)
	preview, err := b.preview(key, members)
	if err != nil {
		return err
	}
	sure, err := b.confirm(textConfirmSync, preview, textCancel, textConfirm)
	if err != nil || !sure {
		return err
	}
	b.note, err = b.sync(key, members)
	return err
}

// open 接入一个终端。已经映射到本机时切换到对应的 Tab。
func (a *app) open(host, origin string, r row, observe bool, idle int) error {
	done, err := a.redirect(origin, r, observe)
	if err != nil {
		return err
	}
	if done {
		fmt.Println(textRedirected)
		return nil
	}
	hint := textInteractHint
	if observe {
		hint = textObserveHint
	}
	fmt.Printf("%s\n%s\n", clean(strings.Join([]string{host, r.Space, r.Tab, r.Program, r.Address}, " / ")), hint)
	act := &activity{idle: time.Duration(idle) * time.Second}
	if owner() != "" && idle > 0 && !isDumb() {
		// 所在的 Tab 转到后台时才计算空闲。
		all, err := a.spaces()
		if err != nil && final(err) {
			return err
		}
		if _, tab := locate(all, owner()); tab != "" {
			if err := os.MkdirAll(a.state(), 0o700); err != nil {
				return err
			}
			act.hidden = func() (bool, error) { now, err := a.focusedTab(); return now != tab, err }
		} else if err != nil {
			fmt.Println(textNoFocus)
		}
	}
	if err := a.visit(host, origin, r, observe, act); !errors.Is(err, errIdle) {
		return err
	}
	fmt.Println(textIdleDetached)
	return nil
}

// openPath 直接打开 主机/Space/Tab。
func (a *app) openPath(o visitOptions) error {
	origin, err := a.local()
	if err != nil {
		return err
	}
	rows, err := a.catalog(o.host, origin, nil)
	if err != nil {
		return err
	}
	space, err := resolveSpace(rows, o.space)
	if err != nil {
		return err
	}
	found := slices.DeleteFunc(inSpace(rows, space), func(r row) bool { return !isTab(r, o.tab) })
	if len(groups(found)) != 1 {
		return errors.New(textTabAmbiguous)
	}
	if len(found) > 1 && !interactive() {
		return errors.New(textManyPanes)
	}
	r, err := a.pickPane(found)
	if err != nil || r == nil {
		return err
	}
	if o.newTab {
		return a.openTab(o.host, origin, *r, o.observe, o.idle)
	}
	return a.open(o.host, origin, *r, o.observe, o.idle)
}

func isTab(r row, name string) bool {
	return name == r.Address || name == r.Tab || name == r.TabID || name == r.PaneID
}

type listedTerminal struct {
	Address string `json:"address"`
	Space   string `json:"space"`
	Tab     string `json:"tab"`
	Name    string `json:"name"`
	Program string `json:"program"`
	Status  string `json:"status"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
}

// snapshot 只读地列出终端或读取一屏。用户停在选择器时没有订阅，也不占用连接。
func (a *app) snapshot(o visitOptions) error {
	origin, err := a.local()
	if err != nil {
		return err
	}
	t, known, err := a.target(o.host)
	if err != nil {
		return err
	}
	for {
		var rows []row
		var info *screenInfo
		load := func(l *link) (err error) {
			if rows, err = a.catalog(o.host, origin, l); err != nil {
				return err
			}
			if o.space != "" {
				space, err := resolveSpace(rows, o.space)
				if err != nil {
					return err
				}
				rows = inSpace(rows, space)
			}
			if o.tab != "" {
				rows = slices.DeleteFunc(rows, func(r row) bool { return !isTab(r, o.tab) })
				if len(rows) != 1 {
					return errors.New(textOneTerminal)
				}
				info, err = a.screen(o.host, origin, rows[0], l)
			}
			return err
		}
		if known {
			err = a.with(o.host, t, origin, nil, func(l link) error { return load(&l) })
		} else {
			err = load(nil)
		}
		if err != nil {
			return err
		}
		if info != nil {
			if o.json {
				return printJSON(info)
			}
			info.print()
			return nil
		}
		slices.SortStableFunc(rows, func(a, b row) int { return urgency(a.Status) - urgency(b.Status) })
		if !o.json && interactive() {
			again, err := a.pickScreen(o, origin, rows)
			if err != nil || !again {
				return err
			}
			continue
		}
		return listRows(o, rows)
	}
}

func (a *app) screen(host, origin string, r row, l *link) (*screenInfo, error) {
	f, err := a.peek(host, origin, r, l)
	if err != nil {
		return nil, err
	}
	return &screenInfo{Address: r.Address, Space: r.Space, Tab: r.Tab, Program: r.Program, Status: r.Status, Cols: r.Cols, Rows: r.Rows, Host: host, At: now(), frame: &f}, nil
}

// urgency 让需要处理的终端排在前面。
func urgency(status string) int {
	if i := slices.Index([]string{"blocked", "error", "working", "done", "idle"}, status); i >= 0 {
		return i
	}
	return 5
}

func listRows(o visitOptions, rows []row) error {
	terminals := []listedTerminal{}
	for _, r := range rows {
		terminals = append(terminals, listedTerminal{r.Address, r.Space, r.Tab, r.Name, r.Program, r.Status, r.Cols, r.Rows})
	}
	at := now()
	if o.json {
		return printJSON(struct {
			Host      string           `json:"host"`
			At        string           `json:"at"`
			Terminals []listedTerminal `json:"terminals"`
		}{o.host, at, terminals})
	}
	fmt.Printf("%s · %s · %s\n", o.host, textSnapshot, at)
	for _, t := range terminals {
		fmt.Println(clean(fmt.Sprintf("%s  %s  %s / %s  %s", t.Address, orUnknown(t.Status), t.Space, t.Tab, t.Program)))
	}
	return nil
}

// pickScreen 选择终端查看快照，再决定是否接入。返回真表示重新读取清单。
func (a *app) pickScreen(o visitOptions, origin string, rows []row) (again bool, err error) {
	var options []option
	for i, r := range rows {
		options = append(options, option{clean(fmt.Sprintf("%s  %s / %s  %s  %s", orUnknown(r.Status), r.Space, r.Tab, r.Address, r.Program)), &rows[i]})
	}
	for {
		picked, err := a.choose(menu{title: o.host + " · " + textSnapshot, options: options, action: actionRefresh, note: textPeekNote})
		if err != nil || picked == nil {
			return false, err
		}
		r, ok := picked.(*row)
		if !ok {
			return true, nil
		}
		for reload := true; reload; {
			info, err := a.screen(o.host, origin, *r, nil)
			if err != nil {
				return false, err
			}
			info.print()
			prompt := textPeekPrompt
			if !o.observe {
				prompt += textPeekInteract
			}
			choice, err := a.line(prompt + textPeekQuit)
			if err != nil {
				return false, err
			}
			switch choice = strings.ToLower(choice); {
			case choice == "q":
				return false, nil
			case choice == "o", choice == "i" && !o.observe:
				if err := a.open(o.host, origin, *r, choice == "o", o.idle); err != nil {
					return false, err
				}
			}
			reload = choice == "r"
		}
	}
}
