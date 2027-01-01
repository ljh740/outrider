package hr

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// 创建记录在这段时间内不归档：终端可能还没有出现在 core 或 App 中。
const pendingGrace = 10 * time.Minute

var shells = []string{"zsh", "bash", "sh", "fish"}

// outcome 是 hr ensure 的结果，也用来表示找到的会话。
type outcome struct {
	Status      string     `json:"status"`
	Created     *bool      `json:"created,omitempty"`
	Role        string     `json:"role"`
	Space       string     `json:"space"`
	Tab         string     `json:"tab,omitempty"`
	Terminal    string     `json:"terminal,omitempty"`
	CreatedMS   int64      `json:"created_ms,omitempty"`
	AgentState  *string    `json:"agent_state,omitempty"`
	Folder      string     `json:"folder"`
	Claimed     bool       `json:"claimed,omitempty"`
	Client      string     `json:"client,omitempty"`
	LaunchModel *model     `json:"launch_model,omitempty"`
	Background  int        `json:"background,omitempty"`
	Requested   string     `json:"requested,omitempty"`
	Ignored     []string   `json:"ignored,omitempty"`
	Candidates  []*outcome `json:"candidates,omitempty"`
	Argv        []string   `json:"argv,omitempty"`
	Next        string     `json:"next,omitempty"`

	live *terminal // 核验所依据的终端快照
	pane pane
}

var no, yes = false, true

// model 是启动参数中写明的模型，没有写明时输出 null。
type model string

func (m model) MarshalJSON() ([]byte, error) {
	if m == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(m))
}

// launchModel 取启动参数中写明的模型。没有写明时未知，不根据模板推测。
func launchModel(t *terminal) *model {
	var m model
	argv := t.Foreground.Argv
	for i := 1; i < len(argv); i++ {
		name, inline, _ := strings.Cut(argv[i], "=")
		if name == "--model" || name == "-m" {
			if m = model(inline); inline == "" && i+1 < len(argv) {
				m = model(argv[i+1])
			}
			break
		}
	}
	return &m
}

// resumeArgs 仅接受无额外覆盖参数的显式 resume，按会话 ID 只读核验模型和工作目录。是否使用后台进程不影响模型。
func resumeArgs(given []string, folder string) ([]string, error) {
	actual := slices.DeleteFunc(slices.Clone(given), func(a string) bool { return a == noDaemon })
	if len(actual) != 3 || actual[1] != "resume" || !threadID.MatchString(actual[2]) {
		return given, nil
	}
	row, err := readRow(filepath.Join(realPath(envPath("CODEX_HOME", "~/.codex")), "state_5.sqlite"),
		"SELECT model, reasoning_effort, cwd FROM threads WHERE id=? AND archived=0", actual[2], 3)
	if err != nil {
		return nil, problem(textNoThreads)
	}
	if row == nil || slices.Contains(row, "") || realPath(row[2]) != realPath(folder) {
		return nil, problem(textThreadMismatch)
	}
	return []string{actual[0], "--model", row[0], "-c", fmt.Sprintf("model_reasoning_effort=%q", row[1])}, nil
}

var threadID = regexp.MustCompile(`^[0-9a-f-]{36}$`)

// readRow 只读打开 SQLite 文件并取出一行的前 n 列，没有时返回 nil。空值记为空字符串。
func readRow(path, query, id string, n int) ([]string, error) {
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(1000)"}).String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	values, into := make([]sql.NullString, n), make([]any, n)
	for i := range values {
		into[i] = &values[i]
	}
	if err := db.QueryRow(query, id).Scan(into...); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	out := make([]string, n)
	for i, v := range values {
		out[i] = v.String
	}
	return out, nil
}

// returnedToShell 判断客户端已经退出，终端回到原来的登录 Shell。
// Herdr 用 "$@"; exec "$0" -li 启动客户端，退出后原 PID 变为交互登录 Shell。
func returnedToShell(t *terminal, folder string, programs []string) bool {
	argv, fg := t.Argv, t.Foreground
	if t.State != "live" || len(t.Status) > 0 || t.PID == 0 || t.PID != fg.PID || t.CreatedMS <= 0 ||
		time.Since(time.UnixMilli(t.CreatedMS)) < pendingGrace || len(argv) < 5 || folder == "" || fg.Cwd == "" {
		return false
	}
	shell := argv[0]
	return slices.Contains(shells[:3], filepath.Base(shell)) &&
		slices.Equal(argv[1:4], []string{"-lic", `"$@"; exec "$0" -li`, shell}) &&
		slices.Contains(programs, filepath.Base(argv[4])) &&
		slices.Equal(fg.Argv, []string{shell, "-li"}) && fg.Name == filepath.Base(shell) && realPath(fg.Cwd) == realPath(folder)
}

// inspect 核验名为 target 的 Tab 中的会话。没有这个 Tab 时返回 nil。
func inspect(s *space, target string, want role, folder string) (*outcome, error) {
	var b *tab
	for _, t := range s.Tabs {
		if t.name() == target {
			if b != nil {
				return nil, problemf(textSameRole, target)
			}
			b = t
		}
	}
	if b == nil {
		return nil, nil
	}
	if len(b.Terminals) != 1 {
		return nil, problem(textManyPanes)
	}
	address := b.Terminals[0].Terminal
	live, err := getTerminal(address)
	if err != nil {
		return nil, err
	}
	if live.Address != address || live.State != "live" || live.CreatedMS == 0 {
		return nil, problem(textRoleEnded)
	}
	if !placed(live, s, b) {
		return nil, problem(textRoleMoved)
	}
	if returnedToShell(live, folder, clients[want.Kind].programs) && b.Terminals[0].quiet() {
		return nil, failure{stopped, problem(sprintf(textRoleStopped, address))}
	}
	// 有效任命按登记时的实际客户端核验，不要求与启动模板相同。没有登记的仍严格按模板核验。
	held, err := check(s, b, live)
	if err != nil {
		return nil, err
	}
	var unsure error
	if held == nil {
		if unsure = checkTemplate(want, live, folder); unsure != nil && !is(unsure, starting) {
			return nil, unsure
		}
	}
	cwd := live.cwd()
	if unsure != nil && cwd == "" {
		return nil, unsure
	}
	if cwd == "" || realPath(worktree(cwd)) != realPath(folder) {
		if held != nil {
			return nil, problem(textOtherFolder)
		}
		return nil, failure{elsewhere, textOtherFolder} // 目录等其他矛盾优先于"仍在启动"
	}
	if unsure != nil {
		return nil, unsure
	}
	out := &outcome{Status: "blocked", Created: &no, Role: target, Space: s.ID, Tab: b.ID, Terminal: address,
		CreatedMS: live.CreatedMS, Folder: folder, live: live, pane: b.Terminals[0]}
	state := text(live.Status, "state")
	if state != "" {
		out.AgentState = &state
	}
	switch state {
	case "idle", "done":
		out.Status = "ready"
	case "working":
		out.Status = "busy"
	}
	if held != nil {
		out.Claimed, out.Client, out.LaunchModel = true, held.Kind, launchModel(live)
	}
	return out, nil
}

// checkTemplate 核对会话由这个模板启动。
func checkTemplate(want role, live *terminal, folder string) error {
	c, app, program := clients[want.Kind], live.app(), ""
	argv := live.Foreground.Argv
	if len(argv) > 0 {
		program = filepath.Base(argv[0])
	}
	// 新会话经登录 Shell 启动，识别前可能看到 Shell。已经看到其他客户端或程序时不算启动中。
	bare := strings.TrimLeft(program, "-")
	vague := bare == "" || slices.Contains(shells, bare)
	if (app == "" || vague) && (app == "" || slices.Contains(c.apps, app)) && (vague || slices.Contains(c.programs, bare)) {
		return failure{starting, textStillStarting}
	}
	if !slices.Contains(c.apps, app) {
		return problem(textOtherAgent)
	}
	if !slices.Contains(c.programs, program) {
		return problem(textOtherProgram)
	}
	if want.Kind == "codex" && want.CheckResume {
		var err error
		if argv, err = resumeArgs(argv, folder); err != nil {
			return err
		}
	}
	// 显式的模型和 effort 必须匹配。名称不是模型身份。
	for i, word := range want.Argv[:len(want.Argv)-1] {
		aliases := []string{word}
		switch word {
		case "--model", "-m":
			aliases = []string{"--model", "-m"}
		case "-c", "--settings":
		default:
			continue
		}
		expected := want.Argv[i+1]
		var values []string
		for j, arg := range argv {
			name, inline, joined := strings.Cut(arg, "=")
			if joined && slices.Contains(aliases, name) {
				values = append(values, inline)
			} else if slices.Contains(aliases, arg) && j+1 < len(argv) {
				values = append(values, argv[j+1])
			}
		}
		if word == "-c" {
			key, _, _ := strings.Cut(expected, "=")
			values = slices.DeleteFunc(values, func(v string) bool { name, _, _ := strings.Cut(v, "="); return name != key })
		}
		if !slices.Equal(values, []string{expected}) {
			return problemf(textOtherArgs, word)
		}
	}
	return nil
}

// 创建记录

// pending 在新建角色前写入，核验成功后删除。它防止 App 映射延迟时重复创建。
type pending struct {
	Space     string `json:"space"`
	Role      string `json:"role"`
	Folder    string `json:"folder"`
	Terminal  string `json:"terminal,omitempty"`
	Tab       string `json:"tab,omitempty"`
	CreatedMS int64  `json:"created_ms,omitempty"`
}

func roleKey(space, target string) string {
	sum := sha256.Sum256([]byte(space + "\x00" + target))
	return hex.EncodeToString(sum[:])
}

func pendingPath(key string) string { return filepath.Join(stateDir(), key+".pending.json") }

func readPending(path string) (*pending, time.Duration, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	p := &pending{}
	return p, time.Since(info.ModTime()), json.Unmarshal(data, p)
}

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

var localAddress = regexp.MustCompile(`^t[a-z0-9]+$`)

// endedPending 确认上次创建的会话已经结束，可以归档它的记录。没有记录时返回 false，不能确认时返回错误。
// sweep 表示由 hr ls 清理，此时还接受已退回登录 Shell 的角色。
func endedPending(path, spaceID, target string, sweep bool) (bool, error) {
	saved, age, err := readPending(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || saved.Tab == "" || saved.Space != spaceID || saved.Role != target {
		return false, problemf(textPendingUnsure, path)
	}
	if !localAddress.MatchString(saved.Terminal) {
		return false, problem(textPendingAddress)
	}
	live, err := getTerminal(saved.Terminal)
	var gone terminalGone
	switch {
	case errors.As(err, &gone):
		if age < pendingGrace {
			return false, problemf(textPendingFresh, err)
		}
	case err != nil:
		return false, problemf(textPendingCheck, target, err, path)
	case sweep && live.State == "live":
		return stoppedPending(saved, live)
	case live.Address != saved.Terminal || live.State != "finished" || live.FinishedMS == 0 ||
		text(live.Labels, "herdr.space") != spaceID || text(live.Labels, "herdr.tab") != saved.Tab ||
		saved.CreatedMS != 0 && saved.CreatedMS != live.CreatedMS:
		return false, problemf(textPendingAlive, path)
	}
	spaces, err := listSpaces()
	if err != nil {
		return false, err
	}
	if len(spaces) == 0 {
		return false, problem(textNoSpaces)
	}
	for _, s := range spaces {
		if s == nil || s.ID == "" || s.Tabs == nil {
			return false, problem(textPartialSpace)
		}
		for _, b := range s.Tabs {
			if b == nil || b.ID == "" || b.Title == nil || b.Terminals == nil {
				return false, problem(textPartialTab)
			}
			if b.ID == saved.Tab || s.ID == spaceID && b.name() == target ||
				slices.ContainsFunc(b.Terminals, func(p pane) bool { return p.Terminal == "" || p.Terminal == saved.Terminal }) {
				return false, problemf(textPendingAlive, path)
			}
		}
	}
	return true, nil
}

// stoppedPending 确认终端仍在，但其中的角色已经退回登录 Shell。
func stoppedPending(saved *pending, live *terminal) (bool, error) {
	var programs []string
	for _, c := range clients {
		programs = append(programs, c.command)
	}
	if live.Address != saved.Terminal || text(live.Labels, "herdr.space") != saved.Space || text(live.Labels, "herdr.tab") != saved.Tab ||
		saved.CreatedMS != 0 && saved.CreatedMS != live.CreatedMS || !returnedToShell(live, saved.Folder, programs) {
		return false, nil
	}
	spaces, err := listSpaces()
	if err != nil {
		return false, err
	}
	var home *space
	uses := 0
	for _, s := range spaces {
		if s.ID == saved.Space {
			if home != nil {
				return false, nil
			}
			home = s
		}
		for _, b := range s.Tabs {
			for _, p := range b.Terminals {
				if p.Terminal == saved.Terminal {
					uses++
				}
			}
		}
	}
	if home == nil || home.remote() || uses != 1 {
		return false, nil
	}
	var named []*tab
	for _, b := range home.Tabs {
		if b.name() == saved.Role {
			named = append(named, b)
		}
	}
	if len(named) != 1 || named[0].ID != saved.Tab || len(named[0].Terminals) != 1 ||
		named[0].Terminals[0].Terminal != saved.Terminal || !named[0].Terminals[0].quiet() {
		return false, nil
	}
	// 读 App 映射期间可能已启动其他进程，再核对一次 core。
	again, err := getTerminal(saved.Terminal)
	return err == nil && reflect.DeepEqual(again, live), err
}

func retire(path, key string) error {
	return os.Rename(path, filepath.Join(filepath.Dir(path), fmt.Sprintf("%s.retired-%d.json", key, time.Now().UnixNano())))
}

var roleKeyName = regexp.MustCompile(`^([0-9a-f]{64})\.pending\.json$`)

// archivePending 逐个归档已经结束的创建记录，与 hr ensure 使用同一把角色锁。调用者须已核验自己的终端。
func archivePending() {
	entries, _ := os.ReadDir(stateDir())
	for _, e := range entries {
		m := roleKeyName.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		archived, err := archiveOne(m[1])
		if err != nil {
			warn(textPendingKept, m[1][:8], err)
		} else if archived != "" {
			warn(textPendingArchived, archived)
		}
	}
}

func archiveOne(key string) (string, error) {
	path := pendingPath(key)
	_, age, err := readPending(path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && age < pendingGrace {
		return "", nil
	}
	release, err := tryLock(filepath.Join(stateDir(), key+".lock"))
	if err != nil || release == nil {
		return "", err // 其他调用正在处理
	}
	defer release()
	saved, _, err := readPending(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", problem(textPendingBroken)
	}
	if saved.Space == "" || saved.Role == "" || roleKey(saved.Space, saved.Role) != key {
		return "", problem(textPendingLock)
	}
	if ended, err := endedPending(path, saved.Space, saved.Role, true); err != nil || !ended {
		return "", err
	}
	return sprintf("%s (%s)", saved.Role, saved.Terminal), retire(path, key)
}

// inspectWaiting 核验角色。显示忙碌时再看它是否其实空闲，或正在等待交接结果。
func inspectWaiting(s *space, target string, want role, folder string) (*outcome, error) {
	out, err := inspect(s, target, want, folder)
	if out != nil && out.Status == "busy" {
		kind := want.Kind
		if out.Client != "" {
			kind = out.Client
		}
		refine(out, kind)
	}
	return out, err
}

// resolve 按名称定位角色。只写基础名时，也查找它的实例，唯一有效的一个可以复用。所有新建入口共用。
func resolve(s *space, target string, want role, folder string) (*outcome, error) {
	type trouble struct {
		name string
		err  error
	}
	var troubles []trouble
	waiting, err := unfinished(s, target)
	if err != nil {
		return nil, err
	}
	for _, text := range waiting {
		troubles = append(troubles, trouble{target, problem(text)})
	}
	exact := slices.ContainsFunc(s.Tabs, func(b *tab) bool { return b.name() == target })
	var names []string
	if !strings.Contains(target, "#") {
		for _, b := range s.Tabs {
			if name := b.name(); strings.HasPrefix(name, target+"#") && !slices.Contains(names, name) {
				if exact {
					// 同名 Tab 优先于按模板启动的并行实例。用户任命的实例仍须一起核对。
					if held, err := anyAppointed(s, name); err != nil {
						return nil, err
					} else if !held {
						continue
					}
				}
				names = append(names, name)
			}
		}
		slices.Sort(names)
	}
	if exact {
		names = append([]string{target}, names...)
	}
	var found []*outcome
	for _, name := range names {
		out, err := inspectWaiting(s, name, want, folder)
		if err == nil && name != target && !targetName.MatchString(name) {
			err = problemf(textBadInstance, name)
		}
		switch {
		case err == nil:
			found = append(found, out)
		case name == target:
			troubles = append([]trouble{{name, err}}, troubles...)
		case !is(err, elsewhere): // 其他 worktree 的并行实例与当前目录无关，不阻止新建
			troubles = append(troubles, trouble{name, err})
		}
	}
	switch {
	case len(found) > 1:
		return &outcome{Status: "ambiguous", Created: &no, Role: target, Space: s.ID, Folder: folder, Candidates: found, Next: textAmbiguousNext}, nil
	case len(found) == 1:
		out := found[0]
		if out.Role != target {
			out.Requested = target
		}
		for _, t := range troubles {
			out.Ignored = append(out.Ignored, t.name)
		}
		return out, nil
	case len(troubles) == 0:
		return nil, nil
	case len(troubles) == 1 || exact:
		return nil, troubles[0].err
	}
	var all []string
	for _, t := range troubles {
		all = append(all, t.name+"："+t.err.Error())
	}
	return nil, problemf(textNotCreated, strings.Join(all, "；"))
}

func anyAppointed(s *space, name string) (bool, error) {
	for _, b := range s.Tabs {
		if b.name() == name {
			if held, err := appointed(b); held || err != nil {
				return held, err
			}
		}
	}
	return false, nil
}

// justCreated 在刚由本工具新开的会话识别完成之前，按启动中返回。超过一分钟仍无法识别则照常报错。
func justCreated(path string, s *space, target, folder string, cause error) (*outcome, error) {
	saved, age, err := readPending(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, cause
	}
	if err != nil {
		return nil, problemf(textPendingUnreadable, path)
	}
	if saved.Space != s.ID || saved.Role != target || saved.Folder != folder {
		return nil, problemf(textPendingOther, path)
	}
	var here []string
	for _, b := range s.Tabs {
		if b.ID == saved.Tab && b.name() == target {
			for _, p := range b.Terminals {
				here = append(here, p.Terminal)
			}
		}
	}
	if age >= time.Minute || saved.Terminal == "" || !slices.Equal(here, []string{saved.Terminal}) {
		return nil, cause
	}
	next := textStartingNext
	if age > 10*time.Second { // 客户端停在需要用户确认的界面时，hc 没有状态
		next = textStartingLook
	}
	return &outcome{Status: "starting", Created: &no, Role: target, Space: s.ID, Tab: saved.Tab, Terminal: saved.Terminal,
		Folder: saved.Folder, Next: next}, nil
}

// ensure 在当前 Space 查找、核验角色，没有时创建。
func ensure(r *registry, target string, dryRun, focus bool) (*outcome, error) {
	here, err := whereAmI(r)
	if err != nil {
		return nil, err
	}
	want, err := r.spec(here.project, target)
	if err != nil {
		return nil, err
	}
	key := roleKey(here.space.ID, target)
	path := pendingPath(key)
	if dryRun {
		out, err := resolve(here.space, target, want, here.folder)
		if is(err, starting) {
			return justCreated(path, here.space, target, here.folder, err)
		}
		if err != nil || out != nil {
			return out, err
		}
		if err := checkCommand(want); err != nil {
			return nil, err
		}
		if _, err := endedPending(path, here.space.ID, target, false); err != nil {
			return nil, err
		}
		return &outcome{Status: "would_create", Role: target, Space: here.space.ID, Folder: here.folder, Argv: want.Argv}, nil
	}
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return nil, err
	}
	release, err := tryLock(filepath.Join(stateDir(), key+".lock"))
	if err != nil {
		return nil, err
	}
	if release == nil {
		return nil, problem(textBeingCreated)
	}
	defer release()
	// 锁内重新解析真实身份及布局，不使用锁前的过期视图。
	now, err := whereAmI(r)
	if err != nil {
		return nil, err
	}
	if now.actor.CreatedMS != here.actor.CreatedMS || now.space.ID != here.space.ID || now.folder != here.folder {
		return nil, problem(textCallerMoved)
	}
	out, err := resolve(now.space, target, want, now.folder)
	if is(err, starting) {
		return justCreated(path, now.space, target, now.folder, err)
	}
	if err != nil {
		return nil, err
	}
	if out != nil {
		if out.Role == target && out.Status != "ambiguous" {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
		if focus && out.Terminal != "" {
			if err := query(&struct{}{}, "herdr-app", "do", "agent.focus", "--terminal", out.Terminal); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	if err := checkCommand(want); err != nil {
		return nil, err
	}
	if ended, err := endedPending(path, now.space.ID, target, false); err != nil {
		return nil, err
	} else if ended {
		if err := retire(path, key); err != nil {
			return nil, err
		}
	}
	record := pending{Space: now.space.ID, Role: target, Folder: now.folder}
	if err := writeJSON(path, record); err != nil {
		return nil, err
	}
	argv, err := json.Marshal(want.Argv)
	if err != nil {
		return nil, err
	}
	var made struct {
		Terminal  string `json:"terminal"`
		Tab       string `json:"tab"`
		CreatedMS int64  `json:"created_ms"`
	}
	if err := query(&made, "herdr-app", "do", "tab.new", "--space", now.space.ID, "--name", target,
		"--folder", now.folder, "--argv", string(argv), "--focus", fmt.Sprint(focus)); err != nil {
		return nil, err
	}
	if made.Terminal == "" {
		return nil, problem(textNoNewTerminal)
	}
	// 保留记录直到后续核验成功，避免 App 映射延迟导致重复创建。
	record.Terminal, record.Tab, record.CreatedMS = made.Terminal, made.Tab, made.CreatedMS
	if err := writeJSON(path, record); err != nil {
		return nil, err
	}
	return &outcome{Status: "starting", Created: &yes, Role: target, Space: now.space.ID, Tab: made.Tab, Terminal: made.Terminal,
		CreatedMS: made.CreatedMS, Folder: now.folder, Next: textCreatedNext}, nil
}

// listing 是 hr ls 的结果。
type listing struct {
	Space  string   `json:"space"`
	Name   string   `json:"name"`
	Folder string   `json:"folder"`
	Roles  roleSet  `json:"roles"`
	Tabs   []tabRow `json:"tabs"`
}

type tabRow struct {
	Name      *string     `json:"name"`
	Terminals []pane      `json:"terminals"`
	Claim     *claimState `json:"claim,omitempty"`
}

func listTabs(s *space, defined *roleSet) []tabRow {
	rows := []tabRow{}
	for _, b := range s.Tabs {
		row := tabRow{Name: b.Title, Terminals: b.Terminals}
		if row.Terminals == nil {
			row.Terminals = []pane{}
		}
		if strings.Contains(b.name(), "#") {
			row.Claim = describe(s, b, defined)
		}
		rows = append(rows, row)
	}
	return rows
}

func (l listing) String() string {
	lines := []string{sprintf(textListHead, l.Folder, l.Name)}
	for _, name := range l.Roles.names {
		var open []string
		for _, row := range l.Tabs {
			if row.Name == nil || baseName(*row.Name) != name {
				continue
			}
			note := ""
			if c := row.Claim; c != nil && c.Valid {
				note = sprintf(textListClaim, c.Client)
			} else if c != nil {
				note = textListInvalid
			}
			open = append(open, *row.Name+":"+terminals(&tab{Terminals: row.Terminals})+note)
		}
		if len(open) == 0 {
			open = []string{"-"}
		}
		kind, _ := l.Roles.by[name].raw["kind"].(string)
		lines = append(lines, fmt.Sprintf("  %-10s %-7s %s", name, kind, strings.Join(open, " ")))
	}
	return strings.Join(lines, "\n")
}
