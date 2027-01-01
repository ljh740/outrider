package hv

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// 映射用本机 App 的 Tab 承载远端终端，每个 Tab 运行一个 hv --bridge 代理。只管理自己创建并核验过的代理。

// record 是一次映射，保存在状态目录的 <key>.json。
type record struct {
	Key     string       `json:"key"`
	Idle    int          `json:"idle"`
	Visits  bool         `json:"visits"` // 临时访问，各 Tab 来自不同的设备
	Host    string       `json:"host"`
	Origin  string       `json:"origin"`
	SpaceID string       `json:"sid"`
	Name    string       `json:"name"`
	Tabs    [][]row      `json:"tabs"` // 按创建顺序，下标即代理的编号，已移除的为空
	Observe bool         `json:"observe"`
	Created []bridgeItem `json:"created"`
	Ready   bool         `json:"ready"`
	Local   string       `json:"local"` // 本机 Space
	Pending *journal     `json:"pending,omitempty"`
}

type bridgeItem struct {
	Tab       string `json:"tab"`
	Terminal  string `json:"terminal"`
	Index     int    `json:"index"`
	CreatedMS int64  `json:"created_ms,omitempty"`
}

// journal 记录进行中的同步。prepare 阶段中断时退回原布局，commit 阶段只能继续完成。
type journal struct {
	Phase    string       `json:"phase"`
	Before   *record      `json:"before"`
	Original []tabName    `json:"original"`
	Obsolete []bridgeItem `json:"obsolete,omitempty"`
	Order    []string     `json:"order,omitempty"`
	Name     string       `json:"name,omitempty"`
}

type tabName struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (r *record) title() string { return r.Host + "/" + r.Name }

// do 让本机 App 执行一个操作。
func (a *app) do(v any, command string, args map[string]any) error {
	data, err := json.Marshal(args)
	if err != nil {
		return err
	}
	var reply struct {
		Error json.RawMessage
		OK    *bool
	}
	out, err := a.capture(10*time.Second, "herdr-app", "do", command, string(data))
	if err != nil {
		return err
	}
	if json.Unmarshal(out, &reply) != nil || len(reply.Error) > 0 && string(reply.Error) != "null" || reply.OK != nil && !*reply.OK || v != nil && json.Unmarshal(out, v) != nil {
		return fmt.Errorf(textAppReply, command)
	}
	return nil
}

func (a *app) spaces() ([]appSpace, error) {
	out, err := a.capture(10*time.Second, "herdr-app", "ls")
	if err != nil {
		return nil, err
	}
	all, err := parseApp(out)
	if err != nil {
		return nil, fmt.Errorf(textAppReply, "ls")
	}
	return all, nil
}

func findSpace(all []appSpace, id string) *appSpace {
	if i := slices.IndexFunc(all, func(s appSpace) bool { return s.ID == id && s.Machine == "" }); i >= 0 {
		return &all[i]
	}
	return nil
}

// locate 找到终端在本机 App 中的位置。
func locate(all []appSpace, address string) (space, tab string) {
	for _, s := range all {
		for _, t := range s.Tabs {
			if s.Machine == "" && slices.ContainsFunc(t.Terminals, func(p appPane) bool { return p.Terminal == address }) {
				return s.ID, t.ID
			}
		}
	}
	return "", ""
}

// live 是本机终端的当前状态。
type liveTerminal struct {
	Argv       []string // 启动参数，创建后不变
	Address    string
	State      string
	CreatedMS  int64 `json:"created_ms"`
	Labels     map[string]string
	Foreground struct {
		PID  int
		Argv []string
	}
}

func (a *app) terminal(address string) (t liveTerminal, err error) {
	err = a.ask(10*time.Second, &t, "hc", "get", address, "--json")
	return
}

// caller 确认自己运行在本机 App 的普通终端中。
func (a *app) caller() (string, error) {
	address := owner()
	if !bareRE.MatchString(address) {
		return "", errors.New(textNeedApp)
	}
	t, err := a.terminal(address)
	if err != nil {
		return "", err
	}
	if t.State != "live" || t.Address != address {
		return "", errors.New(textSelfUnknown)
	}
	all, err := a.spaces()
	if err != nil {
		return "", err
	}
	if space, _ := locate(all, address); space == "" {
		return "", errors.New(textNotInApp)
	}
	return address, nil
}

type tabGroup struct {
	id   string
	rows []row
}

// groups 按 Tab 归类，保持清单中的顺序。
func groups(rows []row) (all []tabGroup) {
	for _, r := range rows {
		i := slices.IndexFunc(all, func(g tabGroup) bool { return g.id == r.TabID })
		if i < 0 {
			all = append(all, tabGroup{id: r.TabID})
			i = len(all) - 1
		}
		all[i].rows = append(all[i].rows, r)
	}
	return
}

func inSpace(rows []row, id string) []row {
	return slices.DeleteFunc(slices.Clone(rows), func(r row) bool { return r.SpaceID != id })
}

// resolveSpace 按名称或 ID 查找 Space，重名时拒绝。
func resolveSpace(rows []row, name string) (string, error) {
	found := ""
	for _, r := range rows {
		if (r.SpaceID == name || r.Space == name) && r.SpaceID != found {
			if found != "" {
				return "", errors.New(textSpaceAmbiguous)
			}
			found = r.SpaceID
		}
	}
	if found == "" {
		return "", errors.New(textSpaceAmbiguous)
	}
	return found, nil
}

// sameTargets 判断两组终端的身份是否完全相同，不计顺序。
func sameTargets(a, b []row) bool {
	tokens := func(rows []row) (all []string) {
		for _, r := range rows {
			all = append(all, r.TabID+" "+r.Token)
		}
		slices.Sort(all)
		return
	}
	return slices.Equal(tokens(a), tokens(b))
}

var keyRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (a *app) recordFile(key string) string { return filepath.Join(a.state(), key+".json") }

func (a *app) stateFile(key string, index int) string {
	return filepath.Join(a.state(), fmt.Sprintf("%s-%d.state", key, index))
}

func (a *app) save(r *record) error { return replace(a.recordFile(r.Key), r) }

func (a *app) forget(r *record) {
	os.Remove(a.recordFile(r.Key))
	for _, item := range r.Created {
		os.Remove(a.stateFile(r.Key, item.Index))
	}
}

func readRecord(file string) (r *record, err error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(data, &r) != nil || r == nil || r.Key+".json" != filepath.Base(file) || !r.valid() {
		return nil, fmt.Errorf(textBadRecord, file)
	}
	return r, nil
}

// valid 确认记录的各部分互相对应。之后按下标取用，并按它关闭本机的 Tab，对不上就不能操作。
func (r *record) valid() bool {
	var index []int
	var tabs, terminals []string
	for _, item := range r.Created {
		if item.Index < 0 || item.Index >= len(r.Tabs) || len(r.Tabs[item.Index]) == 0 {
			return false
		}
		index, tabs, terminals = append(index, item.Index), append(tabs, item.Tab), append(terminals, item.Terminal)
	}
	if len(tabs) == 0 || !distinct(index) || !distinct(tabs) || !distinct(terminals) {
		return false
	}
	j := r.Pending
	if j == nil {
		return true
	}
	// 同步只新增代理，原有的在移除之前都还在。
	old := j.Before
	if old == nil || old.Pending != nil || old.Key != r.Key || old.Local != r.Local || !old.valid() || !within(old.Created, r.Created) {
		return false
	}
	switch j.Phase {
	case "prepare": // 用户可能已自行关闭其中一些
		var before []string
		for _, item := range old.Created {
			before = append(before, item.Tab)
		}
		original := ids(j.Original)
		return len(original) > 0 && distinct(original) && within(original, before)
	case "commit": // 每个代理要么移除，要么在最终的顺序中
		var all []string
		for _, item := range j.Obsolete {
			all = append(all, item.Tab)
		}
		all = append(all, j.Order...)
		return len(j.Order) > 0 && within(j.Obsolete, old.Created) && len(all) == len(tabs) && distinct(all) && within(all, tabs)
	}
	return false
}

func distinct[T comparable](items []T) bool {
	seen := map[T]bool{}
	for _, item := range items {
		if seen[item] {
			return false
		}
		seen[item] = true
	}
	return true
}

func within[T comparable](items, all []T) bool {
	return !slices.ContainsFunc(items, func(item T) bool { return !slices.Contains(all, item) })
}

// readRecords 读取本机 Core 的全部记录。
func (a *app) readRecords(origin string) (all []*record, err error) {
	files, _ := filepath.Glob(filepath.Join(a.state(), "*.json"))
	for _, file := range files {
		r, err := readRecord(file)
		if errors.Is(err, os.ErrNotExist) {
			continue // 另一个窗口刚完成断开
		}
		if err != nil {
			return nil, err
		}
		if r.Origin == origin {
			all = append(all, r)
		}
	}
	return all, nil
}

// registry 在锁内处理映射记录。用户已经关闭的 Space，记录随之清除。
func (a *app) registry(run func(records []*record) error) error {
	if _, err := a.caller(); err != nil {
		return err
	}
	if err := os.MkdirAll(a.state(), 0o700); err != nil {
		return err
	}
	lock, err := a.lock(filepath.Join(a.state(), "lock"), 0)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := a.spaces()
	if err != nil {
		return err
	}
	origin, err := a.local()
	if err != nil {
		return err
	}
	all, err := a.readRecords(origin)
	if err != nil {
		return err
	}
	return run(slices.DeleteFunc(all, func(r *record) bool {
		gone := !slices.ContainsFunc(current, func(s appSpace) bool { return s.ID == r.Local })
		if gone {
			a.forget(r)
		}
		return gone
	}))
}

func (a *app) bridgeArgs(key string, index int) []string {
	return []string{a.self, "--bridge", key, strconv.Itoa(index)}
}

// startWait 是关闭代理之前等它启动的时限。登录 shell 的启动脚本可能要运行十几秒。
var startWait = 40 * time.Second

// bridgeStage 确认终端仍是自己创建的代理，running 为假表示它还在启动。
//
// App 经登录 shell 启动代理，启动脚本运行期间前台是 shell 或脚本中的其他程序，也可能还没有。
// shell 的参数也以代理的命令结尾，所以前台必须恰好是代理本身。
//
// 终端的启动参数不会改变，代理一运行就写下状态文件。因此启动参数相符、还没有状态文件的是在启动，
// 已有状态文件而前台不是它的，说明代理已经结束，用户可能正在使用这个 shell。
func (a *app) bridgeStage(r *record, item bridgeItem, t liveTerminal) (running bool, err error) {
	ours := func(args []string) bool {
		return len(args) == 4 && filepath.Base(args[0]) == "hv" && slices.Equal(args[1:], []string{"--bridge", r.Key, strconv.Itoa(item.Index)})
	}
	if t.Address == item.Terminal && t.State == "live" && t.Labels["herdr.space"] == r.Local && t.Labels["herdr.tab"] == item.Tab &&
		(item.CreatedMS == 0 || t.CreatedMS == item.CreatedMS) {
		if ours(t.Foreground.Argv) {
			return true, nil
		}
		launched := t.Argv[max(0, len(t.Argv)-4):]
		if _, err := os.Lstat(a.stateFile(r.Key, item.Index)); ours(launched) && errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
	}
	return false, errors.New(textNotOurs)
}

// awaitBridges 等 items 中仍在的代理都运行起来，之后才能关闭它们的 Tab。
// 代理若没能启动，用户会得到一个可用的 shell，这时不能替用户关闭。
func (a *app) awaitBridges(r *record, items ...bridgeItem) error {
	told := false
	for end := time.Now().Add(startWait); ; {
		_, starting, err := a.inspect(r)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(items, func(item bridgeItem) bool { return slices.Contains(starting, item.Tab) }) {
			return nil
		}
		if time.Now().After(end) {
			return errors.New(textNotStarted)
		}
		if !told {
			told = true
			fmt.Fprintln(os.Stderr, textStarting)
		}
		if err := a.sleep(150 * time.Millisecond); err != nil {
			return err
		}
	}
}

// inspect 确认本机 Space 中只有自己创建的代理，返回现有的 Tab，
// 以及其中仍在启动的。用户添加的内容不能随映射关闭。
func (a *app) inspect(r *record) (tabs []appTab, starting []string, err error) {
	all, err := a.spaces()
	if err != nil {
		return nil, nil, err
	}
	local := findSpace(all, r.Local)
	switch {
	case local == nil:
		return nil, nil, errors.New(textNoMapping)
	case len(local.Tabs) == 0:
		return nil, nil, errors.New(textNoTabs)
	}
	for _, t := range local.Tabs {
		i := slices.IndexFunc(r.Created, func(item bridgeItem) bool { return item.Tab == t.ID })
		if i < 0 || len(t.Terminals) != 1 || t.Terminals[0].Terminal != r.Created[i].Terminal {
			return nil, nil, errors.New(textForeignTab)
		}
		live, err := a.terminal(r.Created[i].Terminal)
		if err != nil {
			return nil, nil, err
		}
		running, err := a.bridgeStage(r, r.Created[i], live)
		if err != nil {
			return nil, nil, err
		}
		if !running {
			starting = append(starting, t.ID)
		}
		if r.Created[i].CreatedMS == 0 {
			r.Created[i].CreatedMS = live.CreatedMS
		}
	}
	return local.Tabs, starting, nil
}

func (a *app) removeMapping(r *record) error {
	if err := a.awaitBridges(r, r.Created...); err != nil {
		return err
	}
	if err := a.do(nil, "space.close", map[string]any{"id": r.Local, "confirmed": true}); err != nil {
		return err
	}
	all, err := a.spaces()
	if err != nil {
		return err
	}
	if findSpace(all, r.Local) != nil {
		return errors.New(textCloseUnknown)
	}
	a.forget(r)
	return nil
}

// mapping 是菜单和 hv list 显示的映射状态。
type mapping struct {
	key      string
	observe  bool
	count    int
	complete bool
	states   map[string]bridgeState // 键为远端 Tab
}

// mappings 只读本机记录和 App 快照，不访问远端，也不占用创建锁。键为远端 Space。
func (a *app) mappings(host, origin string) (map[string]mapping, error) {
	all, err := a.readRecords(origin)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(r *record) bool { return r.Host != host || !r.Ready })
	if len(all) == 0 {
		return nil, nil
	}
	current, err := a.spaces()
	if err != nil {
		return nil, err
	}
	result := map[string]mapping{}
	for _, r := range all {
		local := findSpace(current, r.Local)
		if local == nil {
			continue
		}
		m := mapping{key: r.Key, observe: r.Observe, count: len(local.Tabs), complete: r.Pending == nil && len(local.Tabs) == len(r.Created), states: map[string]bridgeState{}}
		for _, item := range r.Created {
			i := slices.IndexFunc(local.Tabs, func(t appTab) bool { return t.ID == item.Tab })
			present := i >= 0 && len(local.Tabs[i].Terminals) == 1 && local.Tabs[i].Terminals[0].Terminal == item.Terminal
			s, err := a.bridgeStatus(r, item)
			if err != nil && final(err) {
				return nil, err
			}
			if err != nil {
				s = bridgeState{State: stateUnknown}
			}
			if i < 0 {
				s.State = stateRemoved
			}
			m.complete = m.complete && present && err == nil
			if group := r.Tabs[item.Index]; len(group) > 0 {
				m.states[group[0].TabID] = s
			}
		}
		result[r.SpaceID] = m
	}
	return result, nil
}

// bridgeStatus 读取代理报告的状态。报告它的进程必须仍在运行，否则状态已经过时。
func (a *app) bridgeStatus(r *record, item bridgeItem) (s bridgeState, err error) {
	data, err := os.ReadFile(a.stateFile(r.Key, item.Index))
	if errors.Is(err, os.ErrNotExist) {
		return bridgeState{State: stateWaiting}, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	if err != nil {
		return s, err
	}
	t, err := a.terminal(item.Terminal)
	if err == nil {
		_, err = a.bridgeStage(r, item, t)
	}
	if err == nil && t.Foreground.PID != s.PID {
		err = errors.New(textNotOurs)
	}
	return s, err
}

// withKey 处理用户看到的那一次映射。不按名称操作，以免影响断开后新建的同名 Space。
func (a *app) withKey(key string, run func(*record) error) error {
	return a.registry(func(all []*record) error {
		i := slices.IndexFunc(all, func(r *record) bool { return r.Key == key && r.Ready })
		if i < 0 {
			return errors.New(textMappingChanged)
		}
		return run(all[i])
	})
}

func (a *app) openMapping(key string) error {
	return a.withKey(key, func(r *record) error {
		if _, _, err := a.inspect(r); err != nil {
			return err
		}
		return a.selectSpace(r.Local)
	})
}

func (a *app) closeMapping(key string) error { return a.withKey(key, a.removeMapping) }

func (a *app) selectSpace(id string) error {
	return a.do(nil, "space.select", map[string]any{"id": id})
}

// named 按本机 Space 的 ID 或 主机/Space 查找唯一的映射。
func named(all []*record, target string) *record {
	var found *record
	for _, r := range all {
		if target == r.Local || target == r.title() {
			if found != nil {
				return nil
			}
			found = r
		}
	}
	return found
}

func (a *app) listMappings() error {
	return a.registry(func(all []*record) error {
		if len(all) == 0 {
			fmt.Println(textNoMappings)
		}
		for _, r := range all {
			fmt.Printf("%s  %s  %s\n", clean(r.title()), modeName(r.Observe), r.Local)
			current, err := a.mappings(r.Host, r.Origin)
			if err != nil {
				return err
			}
			for _, group := range r.Tabs {
				if len(group) == 0 {
					continue
				}
				s, ok := current[r.SpaceID].states[group[0].TabID]
				if !ok {
					s.State = textUnknown
				}
				fmt.Printf("  %s · %s %s\n", clean(group[0].Tab), s.State, clean(s.Address))
			}
		}
		return nil
	})
}

func (a *app) unmount(target string) error {
	return a.registry(func(all []*record) error {
		r := named(all, target)
		if r == nil {
			return errors.New(textMappingAmbiguous)
		}
		if err := a.removeMapping(r); err != nil {
			return err
		}
		fmt.Println(textUnmounted)
		return nil
	})
}

// newBridge 在本机创建一个运行代理的 Tab，index 为 0 且还没有 Space 时一并创建。
func (a *app) newBridge(r *record, index int, group []row) (bridgeItem, error) {
	title := clean(group[0].Tab)
	if title == "" {
		title = strconv.Itoa(index + 1)
	}
	args := map[string]any{"argv": a.bridgeArgs(r.Key, index), "folder": a.home, "focus": false}
	var made struct{ Space, Tab, Terminal string }
	command := "tab.new"
	if r.Local == "" {
		command = "space.new"
		args["name"], args["machine"], args["tab"] = clean("↗ "+r.Host+" / "+r.Name), "", title
	} else {
		args["space"], args["name"] = r.Local, title
	}
	if err := a.do(&made, command, args); err != nil {
		return bridgeItem{}, err
	}
	if made.Tab == "" || made.Terminal == "" || r.Local == "" && made.Space == "" {
		return bridgeItem{}, fmt.Errorf(textAppReply, command)
	}
	if r.Local == "" {
		r.Local = made.Space
	}
	return bridgeItem{Tab: made.Tab, Terminal: made.Terminal, Index: index}, nil
}

// mount 把一个远端 Space 的全部 Tab 映射到本机。已经映射时切换过去，members 须来自同一个 Space。
func (a *app) mount(host, origin string, members []row, observe bool, idle int, visits bool) (local string, err error) {
	err = a.registry(func(all []*record) error {
		first := members[0]
		for _, r := range all {
			if r.Host == host && r.SpaceID == first.SpaceID {
				local = r.Local
				return a.reuseMapping(r, members, observe, visits)
			}
		}
		key := make([]byte, 16)
		rand.Read(key)
		r := &record{Key: hex.EncodeToString(key), Idle: idle, Visits: visits, Host: host, Origin: origin, SpaceID: first.SpaceID, Name: first.Space, Observe: observe}
		for _, g := range groups(members) {
			r.Tabs = append(r.Tabs, g.rows)
		}
		if err := a.build(r); err != nil {
			if len(r.Created) > 0 {
				// 中断时同样要收回已创建的 Tab，收不回的由用户核对。
				if undo := a.undoing(func() error { return a.removeMapping(r) }); undo != nil && !final(err) {
					err = fmt.Errorf(textRollback, err, undo)
				}
			}
			return err
		}
		local = r.Local
		return a.selectSpace(r.Local)
	})
	return local, err
}

func (a *app) build(r *record) error {
	for i, group := range r.Tabs {
		item, err := a.newBridge(r, i, group)
		if err != nil {
			return err
		}
		r.Created = append(r.Created, item)
		if err := a.save(r); err != nil {
			return err
		}
	}
	if err := a.settle(r, len(r.Created)); err != nil {
		return err
	}
	r.Ready = true
	return a.save(r)
}

// undoing 在收到中断后仍完成收尾，结束后恢复原来的中断状态。
func (a *app) undoing(run func() error) error {
	old := a.stopper
	a.stopper = &stopper{wake: [2]int{-1, -1}}
	a.stopper.ctx, a.stopper.cancel = context.WithTimeout(context.Background(), time.Minute)
	defer func() { a.stopper.cancel(); a.stopper = old }()
	return run()
}

func (a *app) reuseMapping(r *record, members []row, observe, visits bool) error {
	if r.Pending != nil {
		return errors.New(textNeedRecover)
	}
	existing := slices.Concat(r.Tabs...)
	if visits {
		if slices.ContainsFunc(existing, func(t row) bool { return t.Token == members[0].Token }) {
			return errors.New(textAlreadyMapped)
		}
		if _, err := a.update(r, append(existing, members...)); err != nil {
			return err
		}
		found, err := a.focusTerminal(r.Created[len(r.Created)-1].Terminal)
		if err == nil && !found {
			err = errors.New(textNoNewTab)
		}
		return err
	}
	if r.Observe != observe {
		return errors.New(textModeDiffers)
	}
	if !sameTargets(existing, members) {
		return errors.New(textNeedSync)
	}
	tabs, _, err := a.inspect(r)
	if err != nil {
		return err
	}
	if len(tabs) != len(r.Created) || !r.Ready {
		return errors.New(textNeedUnmount)
	}
	return a.selectSpace(r.Local)
}

// focusTerminal 切换到终端所在的本机 Tab，找不到时返回假。
func (a *app) focusTerminal(address string) (bool, error) {
	all, err := a.spaces()
	if err != nil {
		return false, err
	}
	space, tab := locate(all, address)
	if space == "" {
		return false, nil
	}
	if err := a.selectSpace(space); err != nil {
		return false, err
	}
	return true, a.do(nil, "tab.select", map[string]any{"id": tab})
}

// redirect 在终端已经映射时切换到对应的 Tab，返回是否已切换。
func (a *app) redirect(origin string, target row, observe bool) (done bool, err error) {
	if files, _ := filepath.Glob(filepath.Join(a.state(), "*.json")); owner() == "" || len(files) == 0 {
		return false, nil
	}
	err = a.registry(func(all []*record) error {
		for _, r := range all {
			if r.Observe != observe || !r.Ready {
				continue
			}
			for _, item := range r.Created {
				group := r.Tabs[item.Index]
				if !slices.ContainsFunc(group, func(t row) bool { return t.Token == target.Token }) {
					continue
				}
				if _, _, err := a.inspect(r); err != nil {
					return err
				}
				if r.Pending != nil {
					return errors.New(textNeedRecover)
				}
				if len(group) > 1 {
					// 只有当前接入的窗格相同才能复用，避免误入另一个会话。
					if s, err := a.bridgeStatus(r, item); err != nil || s.State != stateConnected || s.Address != target.Address {
						continue
					}
				}
				found, err := a.focusTerminal(item.Terminal)
				if err == nil && !found {
					err = errors.New(textTabClosed)
				}
				done = err == nil
				return err
			}
		}
		return nil
	})
	return done, err
}

// openTab 把一个终端加入本机的临时访问 Space。
func (a *app) openTab(host, origin string, r row, observe bool, idle int) error {
	done, err := a.redirect(origin, r, observe)
	if err != nil {
		return err
	}
	if done {
		fmt.Println(textTabFound)
		return nil
	}
	title := clean(strings.Join([]string{host, r.Space, r.Tab, r.Address}, " / "))
	r.SourceHost, r.SourceSpace, r.SourceTab = host, r.SpaceID, r.TabID
	r.SpaceID, r.Space = "visits-"+map[bool]string{true: "observe", false: "interact"}[observe], textVisits+modeName(observe)
	r.TabID, r.Tab = r.Token, title
	local, err := a.mount("visits", origin, []row{r}, observe, idle, true)
	if err == nil {
		fmt.Println(local)
	}
	return err
}

func (a *app) layout(r *record) ([]tabName, error) {
	all, err := a.spaces()
	if err != nil {
		return nil, err
	}
	local := findSpace(all, r.Local)
	if local == nil {
		return nil, errors.New(textLocalChanged)
	}
	tabs := []tabName{}
	for _, t := range local.Tabs {
		tabs = append(tabs, tabName{t.ID, t.Name})
	}
	return tabs, nil
}

func ids(tabs []tabName) (all []string) {
	for _, t := range tabs {
		all = append(all, t.ID)
	}
	return
}

// arrange 把 Tab 调整为给定的名称和顺序。不增加也不关闭 Tab，已经一致的不重复操作。
func (a *app) arrange(r *record, want []tabName) error {
	current, err := a.layout(r)
	if err != nil {
		return err
	}
	actual, order := ids(current), ids(want)
	if !slices.Equal(slices.Sorted(slices.Values(actual)), slices.Sorted(slices.Values(order))) {
		return errors.New(textLayoutChanged)
	}
	for i, t := range want {
		if t.Name != "" && !slices.Contains(current, t) {
			if err := a.do(nil, "tab.rename", map[string]any{"id": t.ID, "name": t.Name}); err != nil {
				return err
			}
		}
		if actual[i] != t.ID {
			if err := a.do(nil, "tab.move", map[string]any{"id": t.ID, "index": i + 1}); err != nil {
				return err
			}
			at := slices.Index(actual, t.ID)
			actual = slices.Insert(slices.Delete(actual, at, at+1), i, t.ID)
		}
	}
	result, err := a.layout(r)
	if err != nil {
		return err
	}
	if !slices.EqualFunc(result, want, func(a, b tabName) bool { return a.ID == b.ID && (b.Name == "" || a.Name == b.Name) }) {
		return errors.New(textLayoutUnknown)
	}
	return nil
}

// closeBridge 关闭一个代理。已经不在时只清理状态文件，因此可以重复执行。
func (a *app) closeBridge(r *record, item bridgeItem) error {
	present := func() (bool, error) {
		tabs, err := a.layout(r)
		return slices.Contains(ids(tabs), item.Tab), err
	}
	found, err := present()
	if err != nil {
		return err
	}
	if found {
		if err := a.awaitBridges(r, item); err != nil {
			return err
		}
		if err := a.do(nil, "tab.close", map[string]any{"id": item.Tab, "confirmed": true}); err != nil {
			return err
		}
		if found, err = present(); err != nil || found {
			return errors.Join(err, errors.New(textTabCloseUnknown))
		}
	}
	os.Remove(a.stateFile(r.Key, item.Index))
	return nil
}

// finish 完成或退回一次同步。每一步先读实际布局，中断后可以再次执行。
func (a *app) finish(r *record) error {
	if _, _, err := a.inspect(r); err != nil {
		return err
	}
	j := r.Pending
	if j.Phase == "prepare" {
		for _, item := range slices.Backward(slices.Clone(r.Created)) {
			if !slices.ContainsFunc(j.Before.Created, func(old bridgeItem) bool { return old.Tab == item.Tab }) {
				if err := a.closeBridge(r, item); err != nil {
					return err
				}
			}
		}
		if err := a.arrange(j.Before, j.Original); err != nil {
			return err
		}
		return a.save(j.Before)
	}
	// 开始移除旧代理后只能向前完成。
	for _, item := range j.Obsolete {
		if err := a.closeBridge(r, item); err != nil {
			return err
		}
		r.Created = slices.DeleteFunc(r.Created, func(c bridgeItem) bool { return c.Tab == item.Tab })
		r.Tabs[item.Index] = nil
	}
	if r.Name != j.Name {
		if err := a.do(nil, "space.rename", map[string]any{"id": r.Local, "name": clean("↗ " + r.Host + " / " + j.Name)}); err != nil {
			return err
		}
		r.Name = j.Name
	}
	tabs, _, err := a.inspect(r)
	if err != nil {
		return err
	}
	var order []string
	for _, t := range tabs {
		order = append(order, t.ID)
	}
	if !slices.Equal(order, j.Order) || len(tabs) != len(r.Created) {
		return errors.New(textLayoutPending)
	}
	r.Pending = nil
	return a.save(r)
}

func (a *app) recoverMapping(target string) error {
	return a.registry(func(all []*record) error {
		r := named(all, target)
		if r == nil || r.Pending == nil {
			return errors.New(textNothingToRecover)
		}
		if err := a.finish(r); err != nil {
			return err
		}
		fmt.Println(textRecovered)
		return nil
	})
}

// plan 比较映射与远端的现状。
type plan struct {
	keep     map[string]bridgeItem // 键为远端 Tab
	add      []tabGroup
	obsolete []bridgeItem
}

func planSync(r *record, tabs []tabName, wanted []tabGroup) plan {
	p := plan{keep: map[string]bridgeItem{}}
	for _, item := range r.Created {
		old := r.Tabs[item.Index]
		i := slices.IndexFunc(wanted, func(g tabGroup) bool { return g.id == old[0].TabID })
		if slices.Contains(ids(tabs), item.Tab) && i >= 0 && sameTargets(old, wanted[i].rows) {
			p.keep[old[0].TabID] = item
		} else {
			p.obsolete = append(p.obsolete, item)
		}
	}
	for _, g := range wanted {
		if _, ok := p.keep[g.id]; !ok {
			p.add = append(p.add, g)
		}
	}
	return p
}

// preview 说明同步会改动什么，不作任何改动。
func (a *app) preview(key string, members []row) (text string, err error) {
	err = a.registry(func(all []*record) error {
		i := slices.IndexFunc(all, func(r *record) bool { return r.Key == key })
		if i < 0 || !all[i].Ready || len(members) == 0 || all[i].Pending != nil || all[i].Visits {
			return errors.New(textCannotSync)
		}
		r := all[i]
		if _, _, err := a.inspect(r); err != nil {
			return err
		}
		tabs, err := a.layout(r)
		if err != nil {
			return err
		}
		p := planSync(r, tabs, groups(members))
		var closing []string
		for _, t := range tabs {
			if slices.ContainsFunc(p.obsolete, func(item bridgeItem) bool { return item.Tab == t.ID }) {
				closing = append(closing, t.Name)
			}
		}
		text = clean(fmt.Sprintf(textSyncPreview, len(p.add), len(closing), strings.Join(closing, "、")))
		return nil
	})
	return text, err
}

func (a *app) sync(key string, members []row) (text string, err error) {
	err = a.registry(func(all []*record) error {
		i := slices.IndexFunc(all, func(r *record) bool { return r.Key == key })
		if i < 0 || !all[i].Ready || len(members) == 0 || all[i].Visits || slices.ContainsFunc(members, func(m row) bool { return m.SpaceID != all[i].SpaceID }) {
			return errors.New(textSyncTarget)
		}
		text, err = a.update(all[i], members)
		return err
	})
	return text, err
}

// update 让映射与 members 一致。先新增和排列，全部就绪后才移除旧代理。每一步之前都写入记录，
// 中途被强制结束时由 hv recover 继续。
func (a *app) update(r *record, members []row) (string, error) {
	if r.Pending != nil {
		return "", errors.New(textNeedRecover)
	}
	if _, _, err := a.inspect(r); err != nil {
		return "", err
	}
	tabs, err := a.layout(r)
	if err != nil {
		return "", err
	}
	before, err := copyRecord(r)
	if err != nil {
		return "", err
	}
	r.Pending = &journal{Phase: "prepare", Before: before, Original: tabs}
	if err := a.save(r); err != nil {
		return "", err
	}
	wanted := groups(members)
	p := planSync(r, tabs, wanted)
	renamed, err := a.prepare(r, tabs, wanted, p)
	if err != nil {
		undo := a.undoing(func() error {
			saved, err := readRecord(a.recordFile(r.Key))
			if err != nil {
				return err
			}
			return a.finish(saved)
		})
		if undo != nil && !final(err) {
			return "", fmt.Errorf(textRollback, err, undo)
		}
		return "", err
	}
	if err := a.finish(r); err != nil {
		if final(err) {
			return "", err
		}
		return "", fmt.Errorf(textCommitPending, err)
	}
	return fmt.Sprintf(textSynced, len(p.add), len(p.obsolete), renamed), nil
}

func (a *app) prepare(r *record, tabs []tabName, wanted []tabGroup, p plan) (renamed int, err error) {
	at := map[string]string{} // 远端 Tab 对应的本机 Tab
	for id, item := range p.keep {
		at[id] = item.Tab
		i := slices.IndexFunc(wanted, func(g tabGroup) bool { return g.id == id })
		r.Tabs[item.Index] = wanted[i].rows
	}
	for _, g := range p.add {
		item, err := a.newBridge(r, len(r.Tabs), g.rows)
		if err != nil {
			return 0, err
		}
		r.Tabs, r.Created = append(r.Tabs, g.rows), append(r.Created, item)
		at[g.id] = item.Tab
		if err := a.save(r); err != nil {
			return 0, err
		}
	}
	if len(p.add) > 0 {
		if err := a.settle(r, len(tabs)+len(p.add)); err != nil {
			return 0, err
		}
	}
	var want []tabName
	for _, g := range wanted {
		title := ""
		if _, kept := p.keep[g.id]; kept {
			title = clean(g.rows[0].Tab)
			if title != "" && !slices.Contains(tabs, tabName{at[g.id], title}) {
				renamed++
			}
		}
		want = append(want, tabName{at[g.id], title})
	}
	order := ids(want)
	for _, item := range p.obsolete {
		if slices.Contains(ids(tabs), item.Tab) {
			want = append(want, tabName{ID: item.Tab})
		}
	}
	if err := a.arrange(r, want); err != nil {
		return 0, err
	}
	r.Pending.Phase, r.Pending.Obsolete, r.Pending.Order, r.Pending.Name = "commit", p.obsolete, order, wanted[0].rows[0].Space
	return renamed, a.save(r)
}

// settle 等待本机恰好有 count 个已核验的 Tab。
func (a *app) settle(r *record, count int) error {
	for end := time.Now().Add(6 * time.Second); ; {
		tabs, _, err := a.inspect(r)
		if err == nil && len(tabs) == count {
			return nil
		}
		if err != nil && final(err) {
			return err
		}
		if time.Now().After(end) {
			if err == nil {
				err = errors.New(textIncompleteTabs)
			}
			return err
		}
		if err := a.sleep(150 * time.Millisecond); err != nil {
			return err
		}
	}
}

func copyRecord(r *record) (*record, error) {
	data, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	var c record
	return &c, json.Unmarshal(data, &c)
}

func (a *app) syncTarget(target string) error {
	var r *record
	err := a.registry(func(all []*record) error {
		if r = named(all, target); r == nil {
			return errors.New(textMappingAmbiguous)
		}
		if r.Visits {
			return errors.New(textVisitsSync)
		}
		return nil
	})
	if err != nil {
		return err
	}
	rows, err := a.catalog(r.Host, r.Origin, nil)
	if err != nil {
		return err
	}
	text, err := a.sync(r.Key, inSpace(rows, r.SpaceID))
	if err == nil {
		fmt.Println(text)
	}
	return err
}

// focusedTab 是本机 App 当前的 Tab。多个等待连接的代理共用最近一次查询，避免各自轮询 App。
func (a *app) focusedTab() (string, error) {
	f, err := a.lock(filepath.Join(a.state(), "focus"), 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, 256)
	n, _ := f.ReadAt(buf, 0)
	stamp, tab, _ := strings.Cut(string(buf[:n]), " ")
	if at, err := strconv.ParseInt(stamp, 10, 64); err == nil {
		if age := time.Since(time.Unix(0, at)); age >= 0 && age < 350*time.Millisecond {
			return tab, nil
		}
	}
	all, err := a.spaces()
	if err != nil {
		return "", err
	}
	tab = ""
	for _, s := range all {
		for _, t := range s.Tabs {
			if s.Active && t.Active && tab == "" {
				tab = t.ID
			}
		}
	}
	f.Truncate(0)
	f.WriteAt([]byte(strconv.FormatInt(time.Now().UnixNano(), 10)+" "+tab), 0)
	return tab, nil
}

var (
	spaceIDRE = regexp.MustCompile(`^sp[0-9a-f]{32}$`)
	tabIDRE   = regexp.MustCompile(`^tb[0-9a-f]{32}$`)
)

// mirrorLabel 是代理终端上的来源标记，侧栏据此去重。只含 ID，不含主机名、项目名或终端内容。
// 只有原生的 App 布局可以标记。
func mirrorLabel(rows []row) string {
	var space, tab string
	var addresses []string
	for _, r := range rows {
		s, t := r.SourceSpace, r.SourceTab
		if s == "" {
			s, t = r.SpaceID, r.TabID
		}
		if len(addresses) > 0 && (s != space || t != tab) || !bareRE.MatchString(r.Address) {
			return ""
		}
		space, tab, addresses = s, t, append(addresses, r.Address)
	}
	if !spaceIDRE.MatchString(space) || !tabIDRE.MatchString(tab) {
		return ""
	}
	return "v1/" + space + "/" + tab + "/" + strings.Join(addresses, ",")
}

func (a *app) markBridge(r *record, item bridgeItem) error {
	value := mirrorLabel(r.Tabs[item.Index])
	if value == "" {
		return nil
	}
	t, err := a.terminal(item.Terminal)
	if err != nil {
		return err
	}
	if _, err := a.bridgeStage(r, item, t); err != nil {
		return err
	}
	switch t.Labels["hv.mirror"] {
	case value:
		return nil
	case "":
		_, err := a.capture(10*time.Second, "hc", "label", item.Terminal, "hv.mirror="+value, "--json")
		return err
	}
	return errors.New(textOtherMark)
}

// bridge 是代理 Tab 中运行的程序：切换到此 Tab 时连接远端终端，脱离后等待重新连接。
func (a *app) bridge(key, number string) error {
	index, err := strconv.Atoi(number)
	if !keyRE.MatchString(key) || err != nil {
		return errors.New(textBadKey)
	}
	origin, err := a.local()
	if err != nil {
		return err
	}
	r, item, err := a.awaitRecord(key, index, origin)
	if err != nil {
		return err
	}
	if _, err := a.caller(); err != nil {
		return err
	}
	rows := r.Tabs[index]
	if err := a.markBridge(r, item); err != nil {
		if final(err) {
			return err
		}
		fmt.Println(textNoMark, clean(err.Error())) // 不妨碍原有连接
	}
	act := func() *activity {
		return &activity{file: a.stateFile(r.Key, index), idle: time.Duration(r.Idle) * time.Second, hidden: func() (bool, error) {
			tab, err := a.focusedTab()
			return tab != item.Tab, err
		}}
	}
	title := clean(strings.Join([]string{r.Host, r.Name, rows[0].Tab}, " / "))
	auto, waiting := true, stateWaiting
	for {
		if auto {
			act().notify(waiting, "")
			fmt.Printf(textBridgeWaiting+"\n", title)
			err = a.awaitFocus(item.Tab)
		} else {
			var text string
			if text, err = a.line(textBridgeDetached); err == nil && text != "" {
				continue // 只有直接按回车才连接
			}
		}
		if err == nil {
			err = a.openBridge(r, rows, act())
		}
		auto = false
		switch {
		case err == nil, errors.Is(err, errEnd):
			act().notify(stateDetached, "")
			if err != nil {
				return nil
			}
		case errors.Is(err, errIdle):
			auto, waiting = true, stateDetached
			fmt.Println("\n" + textIdleDetached)
		case errors.Is(err, errQuit), errors.Is(err, errInterrupt):
			a.resume()
			act().notify(stateDetached, "")
			fmt.Println(textCancelled)
		case final(err):
			return err
		default:
			act().notify(stateFailed, "")
			fmt.Println(clean(err.Error()))
		}
	}
}

// registerWait 是代理等待登记的时限。App 启动代理早于创建命令返回。
var registerWait = time.Minute

// awaitRecord 等待映射登记完成，并写下状态文件，说明代理已经运行，见 bridgeStage。
//
// 已经登记的代理一直等到映射可用。同步中断后由 hv recover 继续，代理若先退出，
// 留下的 shell 就可能被用户使用，不能再关闭，映射也就无法恢复。
func (a *app) awaitRecord(key string, index int, origin string) (*record, bridgeItem, error) {
	begin := time.Now()
	var registered time.Time
	announced, told := false, ""
	for {
		r, err := readRecord(a.recordFile(key))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, bridgeItem{}, err
		}
		i := -1
		if err == nil {
			i = slices.IndexFunc(r.Created, func(item bridgeItem) bool { return item.Index == index })
		}
		if i < 0 {
			if time.Since(begin) > registerWait {
				return nil, bridgeItem{}, errors.New(textNotReady)
			}
		} else {
			if r.Created[i].Terminal != owner() || r.Origin != origin {
				return nil, bridgeItem{}, errors.New(textWrongBridge)
			}
			if registered.IsZero() {
				registered = time.Now()
			}
			// hc 报告的前台程序会滞后零点几秒。先等它看到自己，否则别的 hv 会以为代理已经结束。
			if !announced {
				t, err := a.terminal(owner())
				if err != nil && final(err) {
					return nil, bridgeItem{}, err
				}
				if announced = err == nil && t.Address == owner() && t.Foreground.PID == os.Getpid(); announced {
					(&activity{file: a.stateFile(key, index)}).notify(stateWaiting, "")
				} else if time.Since(registered) > 10*time.Second {
					return nil, bridgeItem{}, errors.New(textSelfUnknown)
				}
			}
			if announced && r.Ready && r.Pending == nil {
				return r, r.Created[i], nil
			}
			note := textBridgeChecking
			switch {
			case r.Pending != nil:
				note = fmt.Sprintf(textBridgeSyncing, r.Local)
			case !r.Ready:
				note = fmt.Sprintf(textBridgeCreating, r.Local)
			}
			if note != told && time.Since(registered) > 3*time.Second {
				told = note
				fmt.Println(note)
			}
		}
		if err := a.sleep(100 * time.Millisecond); err != nil {
			return nil, bridgeItem{}, err
		}
	}
}

// awaitFocus 等到切换到此 Tab，或用户按回车。
func (a *app) awaitFocus(tab string) error {
	for {
		now, err := a.focusedTab()
		if err != nil || now == tab {
			return err
		}
		r, err := a.wait(500*time.Millisecond, []int{0})
		if err != nil {
			return err
		}
		if r.Read(0) {
			_, err := a.line("")
			return err
		}
	}
}

func (a *app) openBridge(r *record, rows []row, act *activity) error {
	target := rows[0]
	if len(rows) > 1 {
		picked, err := a.pickPane(rows)
		if err != nil || picked == nil {
			return err
		}
		target = *picked
	}
	host := r.Host
	if target.SourceHost != "" {
		host = target.SourceHost
	}
	if r.Observe {
		fmt.Println(textObserveHint)
	} else {
		fmt.Println(textBridgeHint)
	}
	return a.visit(host, r.Origin, target, r.Observe, act)
}
