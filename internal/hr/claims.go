package hr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ljh740/outrider/internal/proc"
)

// 用户口头任命后，由受命的会话为自己登记角色实例。
//
// 登记只对登记它的客户端进程和对话有效。它说明“谁是这个实例”，不授予权限，也不转移任务。
// Tab 名称本身不作数：没有有效登记的名称按启动模板严格核验。
// 登记、撤销和 SessionStart hook 都先取得终端锁再查询，因此不会互相交错。

var (
	claimName     = regexp.MustCompile(`^[a-z][a-z0-9_-]*#[a-zA-Z0-9_-]{1,64}$`)
	claimTerminal = regexp.MustCompile(`^t[a-z0-9]{1,32}$`)
	sessionEnv    = map[string]string{"claude": "CLAUDE_CODE_SESSION_ID", "codex": "CODEX_THREAD_ID"}
)

// 登记的状态。
const (
	claimPending    = "pending"
	claimActive     = "active"
	claimEnded      = "ended"
	claimReplaced   = "replaced"
	claimUnverified = "unverified"
)

var claimStates = map[string]string{claimPending: textClaimPending, claimReplaced: textClaimReplaced, claimUnverified: textClaimUnverified}

type claimRecord struct {
	Schema        int    `json:"schema"`
	Core          string `json:"core"`
	Terminal      string `json:"terminal"`
	CreatedMS     int64  `json:"created_ms"`
	ClientPID     int    `json:"client_pid"`
	ClientStarted string `json:"client_started"`
	ClientArgv    string `json:"client_argv"` // 启动参数的摘要
	Kind          string `json:"kind"`
	Session       string `json:"session"` // 对话标识的摘要，读不到时为空
	Space         string `json:"space"`
	Tab           string `json:"tab"`
	Target        string `json:"target"`
	Folder        string `json:"folder"`
	Previous      string `json:"previous"` // 任命之前的 Tab 名称
	Stale         string `json:"stale"`    // 更早的、已失效的任命留下的名称
	State         string `json:"state"`
	ClaimedMS     int64  `json:"claimed_ms"`
}

// 记录

func claimsDir() string                { return filepath.Join(stateDir(), "claims") }
func claimPath(terminal string) string { return filepath.Join(claimsDir(), terminal+".json") }

func private(info fs.FileInfo) bool {
	return int(info.Sys().(*syscall.Stat_t).Uid) == os.Getuid() && info.Mode().Perm()&0o077 == 0
}

func checkClaimsDir() error {
	info, err := os.Lstat(claimsDir())
	if err == nil && (!info.IsDir() || !private(info)) {
		err = problemf(textPrivateDir, claimsDir())
	}
	return err
}

// loadClaim 读取登记。没有时返回 nil，不可信时报错，不能当作没有。
func loadClaim(terminal string) (*claimRecord, error) {
	if !claimTerminal.MatchString(terminal) {
		return nil, nil
	}
	var known problem
	err := checkClaimsDir()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if errors.As(err, &known) {
		return nil, err
	} else if err != nil {
		return nil, problem(textClaimUnreadable)
	}
	f, err := os.OpenFile(claimPath(terminal), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, problem(textClaimUnreadable)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !private(info) {
		return nil, problem(textClaimUntrusted)
	}
	r := &claimRecord{}
	data, err := io.ReadAll(io.LimitReader(f, 16384))
	if err != nil || json.Unmarshal(data, r) != nil || r.Schema != 1 || r.Terminal != terminal ||
		r.Core == "" || r.CreatedMS == 0 || r.ClientPID == 0 || r.Kind == "" || r.Target == "" || r.State == "" {
		return nil, problem(textClaimUntrusted)
	}
	return r, nil
}

func saveClaim(r claimRecord) error { return writePrivate(claimPath(r.Terminal), r) }

// writePrivate 写好同目录的临时文件再替换，中断时不会留下不完整的记录。
func writePrivate(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".new-") // 权限为 0600
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// terminalLock 取得本终端的登记锁，须在任何查询之前取得。
func terminalLock(wait bool) (release func(), err error) {
	terminal := os.Getenv("HC_TERMINAL_ID")
	if !claimTerminal.MatchString(terminal) {
		return nil, problem(textClaimNoTerminal)
	}
	if err := os.MkdirAll(claimsDir(), 0o700); err != nil {
		return nil, err
	}
	if err := checkClaimsDir(); err != nil {
		return nil, err
	}
	release, err = lock(filepath.Join(claimsDir(), terminal+".lock"), wait)
	if err == nil && release == nil {
		err = problemf(textClaimBusy, sprintf(textClaimOf, terminal))
	}
	return release, err
}

// roleLocks 取得与 hr ensure 共用的角色锁，期间不会有人同时创建同名角色。
func roleLocks(space, target string) (release func(), err error) {
	var held []func()
	release = func() {
		for _, r := range held {
			r()
		}
	}
	for _, name := range []string{baseName(target), target} {
		one, err := tryLock(filepath.Join(stateDir(), roleKey(space, name)+".lock"))
		if err == nil && one == nil {
			err = problemf(textClaimBusy, name)
		}
		if err != nil {
			release()
			return nil, err
		}
		held = append(held, one)
	}
	return release, nil
}

// of 报告登记是否属于这个终端。地址被重新使用时，旧登记与它无关。
func (r *claimRecord) of(t *terminal) bool { return r != nil && r.CreatedMS == t.CreatedMS }

// 核验

// clientOf 返回实际客户端的类型、进程和启动参数摘要。App 上报与前台程序必须一致。
func clientOf(t *terminal) (kind string, pid int, argv string, err error) {
	program := ""
	if len(t.Foreground.Argv) > 0 {
		program = programName(t.Foreground.Argv[0])
	}
	kind = kindOfApp(t.app())
	if kind == "" || kindOfProgram(program) != kind || t.Foreground.PID <= 1 {
		return "", 0, "", problem(textClientUnknown)
	}
	return kind, t.Foreground.PID, digestOf(strings.Join(t.Foreground.Argv, "\x00")), nil
}

func programName(path string) string { return strings.TrimSuffix(filepath.Base(path), ".exe") }

func digestOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// startedAt 是进程的启动时刻，进程已退出时为空。
func startedAt(pid int) string { p, _ := proc.Get(pid); return p.Start }

// clientsBetween 返回本命令与祖先进程之间隔着几个客户端。不是由它启动时返回 -1。
func clientsBetween(ancestor int) int {
	count, pid := 0, os.Getppid()
	for range 64 {
		if pid == ancestor && ancestor > 1 {
			return count
		}
		p, ok := proc.Get(pid)
		if !ok {
			return -1
		}
		if kindOfProgram(strings.TrimLeft(programName(p.Name), "-")) != "" {
			count++
		}
		pid = p.Parent
	}
	return -1
}

// trouble 返回登记不能用于当前会话的原因，空字符串表示有效。所有入口都以此为准。
func (r *claimRecord) trouble(s *space, b *tab, t *terminal) (string, error) {
	if r.State != claimActive {
		if why := claimStates[r.State]; why != "" {
			return why, nil
		}
		return textClaimEnded, nil
	}
	if t.Address != r.Terminal || t.State != "live" || t.CreatedMS != r.CreatedMS {
		return textClaimTerminal, nil
	}
	if r.Space != s.ID || r.Tab != b.ID || r.Target != b.name() {
		return textClaimMoved, nil
	}
	if !placed(t, s, b) {
		return textClaimPlace, nil
	}
	if len(b.Terminals) != 1 {
		return textClaimPanes, nil
	}
	kind, pid, argv, err := clientOf(t)
	if err != nil {
		return textClaimExited, nil
	}
	if r.Kind != kind || r.ClientPID != pid || r.ClientArgv != argv || r.ClientStarted == "" || startedAt(pid) != r.ClientStarted {
		return textClaimClient, nil
	}
	if cwd := t.cwd(); cwd == "" || realPath(worktree(cwd)) != r.Folder {
		return textClaimFolder, nil
	}
	core, err := coreID()
	if err != nil {
		return "", err
	}
	if core != r.Core {
		return textClaimCore, nil
	}
	return "", nil
}

type heldClaim struct {
	*claimRecord
	live *terminal
}

// claimsIn 列出 Tab 中各终端的登记和终端现状。地址被重新使用后遗留的登记不算。
func claimsIn(b *tab) (out []heldClaim, err error) {
	for _, p := range b.Terminals {
		r, err := loadClaim(p.Terminal)
		if err != nil {
			return out, err
		}
		if r == nil {
			continue
		}
		live, err := getTerminal(r.Terminal)
		if err != nil {
			return out, err
		}
		if r.of(live) {
			out = append(out, heldClaim{r, live})
		}
	}
	return out, nil
}

// appointed 报告 Tab 的名称是否来自用户任命，不论是否仍然有效。
func appointed(b *tab) (bool, error) {
	all, err := claimsIn(b)
	return slices.ContainsFunc(all, func(c heldClaim) bool { return b.name() == c.Target || b.name() == c.Stale }), err
}

// unfinished 列出改名之前就中断的任命。Tab 仍是旧名称，但受命的进程还在，不能当作没有人担任。
func unfinished(s *space, target string) (out []string, err error) {
	for _, b := range s.Tabs {
		all, err := claimsIn(b)
		if err != nil {
			return nil, err
		}
		for _, c := range all {
			if c.State == claimPending && b.name() != c.Target && (target == c.Target || target == baseName(c.Target)) &&
				c.live.State == "live" && c.ClientStarted != "" && startedAt(c.ClientPID) == c.ClientStarted {
				out = append(out, sprintf(textClaimUnfinished, c.Terminal, c.Target))
			}
		}
	}
	return out, nil
}

// check 返回对当前会话有效的登记。没有登记时返回 nil，登记失效时报错。
func check(s *space, b *tab, t *terminal) (*claimRecord, error) {
	r, err := loadClaim(t.Address)
	if err != nil || !r.of(t) {
		return nil, err
	}
	if b.name() == r.Stale && r.Stale != r.Target && r.Stale != "" {
		return nil, problemf(textClaimInvalid, b.name(), textClaimSuperseded)
	}
	if r.Target != b.name() {
		return nil, nil // Tab 已改名，登记与新名称无关，按启动模板严格核验
	}
	why, err := r.trouble(s, b, t)
	if err != nil {
		return nil, err
	}
	if why != "" {
		return nil, problemf(textClaimInvalid, b.name(), why)
	}
	return r, nil
}

// claimState 是列表和诊断使用的任命状态。
type claimState struct {
	Terminal    string `json:"terminal"`
	Valid       bool   `json:"valid"`
	Client      string `json:"client,omitempty"`
	LaunchModel *model `json:"launch_model,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// describe 只读，不报错。没有登记时返回 nil。defined 不为空时，还要求角色仍在其中。
func describe(s *space, b *tab, defined *roleSet) *claimState {
	if s.remote() {
		return nil
	}
	all, err := claimsIn(b)
	for _, c := range all {
		found, err := check(s, b, c.live)
		if c.live.Address != c.Terminal {
			err = problem(textClaimIdentity)
		} else if err == nil && found != nil && defined != nil && !defined.has(baseName(found.Target)) {
			err = problem(textClaimNoRole)
		}
		if err != nil {
			return &claimState{Terminal: c.Terminal, Reason: err.Error()}
		}
		if found != nil {
			return &claimState{Terminal: c.Terminal, Valid: true, Client: found.Kind, LaunchModel: launchModel(c.live)}
		}
	}
	if err != nil {
		return &claimState{Terminal: terminals(b), Reason: err.Error()}
	}
	return nil
}

// 命令

// rename 改名并以回读为准，返回实际名称。命令超时不代表没有生效，因此不看它的返回值。
func rename(terminal, spaceID, tabID, name string) (string, error) {
	succeeds("herdr-app", "do", "tab.rename", "--id", tabID, "--name", name)
	actual, read := "", false
	for _, delay := range []time.Duration{0, 50, 150, 300, 500, 1000} {
		time.Sleep(delay * time.Millisecond)
		p, err := locate(terminal)
		if err != nil {
			continue
		}
		if p.space.ID != spaceID || p.tab.ID != tabID {
			return "", problem(textRenameMoved)
		}
		actual, read = p.tab.name(), true
		if actual == name || name == "" && !strings.Contains(actual, "#") {
			return actual, nil
		}
	}
	if !read {
		return "", problem(textRenameUnread)
	}
	return actual, nil
}

func sameName(s *space, name, tabID string) bool {
	return slices.ContainsFunc(s.Tabs, func(b *tab) bool { return b.name() == name && b.ID != tabID })
}

// claimReport 是 hr claim 的输出。
type claimReport struct {
	Status      string   `json:"status"`
	Changed     *bool    `json:"changed,omitempty"`
	Role        string   `json:"role,omitempty"`
	Space       string   `json:"space,omitempty"`
	Tab         string   `json:"tab,omitempty"`
	Terminal    string   `json:"terminal"`
	Client      string   `json:"client,omitempty"`
	LaunchModel *model   `json:"launch_model,omitempty"`
	Previous    *string  `json:"previous_name,omitempty"`
	Name        *string  `json:"name,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	Cards       []string `json:"cards,omitempty"`
	Ignored     []string `json:"ignored,omitempty"`
	Next        string   `json:"next,omitempty"`
	Notice      string   `json:"notice,omitempty"`
}

func (r *claimRecord) report(t *terminal, status string, changed *bool) (*claimReport, error) {
	out := &claimReport{Status: status, Changed: changed, Role: r.Target, Space: r.Space, Tab: r.Tab, Terminal: r.Terminal,
		Client: r.Kind, LaunchModel: launchModel(t), Previous: &r.Previous, Notice: textClaimNotice}
	if status == "invalid" {
		return out, nil
	}
	found, err := cardsFor(r.Target, r.Folder)
	if err != nil {
		return nil, err
	}
	if len(found.paths) > 0 {
		out.Cards, out.Ignored, out.Next = found.paths, found.ignored, textCardNext
	}
	return out, nil
}

// sessionDigest 是当前对话标识的摘要，没有时为空。
func sessionDigest(id string) string {
	if id == "" {
		return ""
	}
	return digestOf(id)[:32]
}

func ownSession(kind string) string {
	if name := sessionEnv[kind]; name != "" {
		return sessionDigest(os.Getenv(name))
	}
	return ""
}

// myself 核验本命令确由所在终端的客户端执行，返回位置和新登记的身份字段。
func myself(target string) (place, claimRecord, error) {
	fail := func(err error) (place, claimRecord, error) { return place{}, claimRecord{}, err }
	r, err := loadRegistry()
	if err != nil {
		return fail(err)
	}
	here, err := whereAmI(r)
	if err != nil {
		return fail(err)
	}
	if _, err := r.spec(here.project, target); err != nil {
		return fail(err)
	}
	if len(here.tab.Terminals) != 1 {
		return fail(problem(textClaimShared))
	}
	kind, pid, argv, err := clientOf(here.actor)
	if err != nil {
		return fail(err)
	}
	hint := ""
	if kind == "codex" {
		hint = textCodexHint
	}
	switch between := clientsBetween(pid); {
	case between < 0:
		return fail(problem(textClaimNotOwn + hint))
	case between > 0:
		return fail(problem(textClaimNested + hint))
	}
	begun := startedAt(pid)
	if begun == "" {
		return fail(problem(textClaimStart))
	}
	core, err := coreID()
	if err != nil {
		return fail(err)
	}
	return here.place, claimRecord{Schema: 1, Core: core, Terminal: here.actor.Address, CreatedMS: here.actor.CreatedMS, ClientPID: pid,
		ClientStarted: begun, ClientArgv: argv, Kind: kind, Session: ownSession(kind), Space: here.space.ID, Tab: here.tab.ID,
		Target: target, Folder: here.folder}, nil
}

// draft 是核验后将要写入的登记。
type draft struct {
	report *claimReport
	record claimRecord
	old    *claimRecord
	name   string // 当前名称
}

// prepareClaim 核验并给出将要写入的登记，不做改动。
func prepareClaim(target string) (d draft, err error) {
	p, mine, err := myself(target)
	if err != nil {
		return d, err
	}
	old, err := loadClaim(p.actor.Address)
	if err != nil {
		return d, err
	}
	if !old.of(p.actor) {
		old = nil
	}
	if sameName(p.space, target, p.tab.ID) {
		return d, problemf(textClaimTaken, target)
	}
	d = draft{record: mine, old: old, name: p.tab.name()}
	d.record.Previous, d.record.State, d.record.ClaimedMS = d.name, claimPending, time.Now().UnixMilli()
	if old != nil {
		why, err := old.trouble(p.space, p.tab, p.actor)
		if err != nil {
			return d, err
		}
		valid := why == "" && old.Session == mine.Session
		if valid && old.Target != target {
			return d, problemf(textClaimOther, old.Target)
		}
		if valid {
			d.record = *old
			d.report, err = old.report(p.actor, claimActive, &no)
			return d, err
		}
		// 重试或重新任命时沿用最初的名称，撤销才能还原到任命之前。
		// 当前名称若来自失效的任命，也要记下，改名没有完成时不能把它当作普通实例。
		if d.name == old.Target || d.name == old.Stale {
			d.record.Stale = d.name
		}
		if d.name == old.Target || d.name == old.Stale || d.name == target {
			d.record.Previous = old.Previous
		}
	}
	d.report, err = d.record.report(p.actor, "would_claim", &no)
	return d, err
}

func claim(target string, dryRun bool) (*claimReport, error) {
	if !claimName.MatchString(target) {
		return nil, problem(textClaimUsage)
	}
	if dryRun {
		d, err := prepareClaim(target)
		return d.report, err
	}
	release, err := terminalLock(false)
	if err != nil {
		return nil, err
	}
	defer release()
	here, err := locate("")
	if err != nil {
		return nil, err
	}
	unlock, err := roleLocks(here.space.ID, target)
	if err != nil {
		return nil, err
	}
	defer unlock()
	d, err := prepareClaim(target)
	if err != nil || d.report.Status == claimActive {
		return d.report, err
	}
	// 先写未完成的登记再改名。中断后名称可能已变，但未完成的登记不会被当作有效。
	r := d.record
	if err := saveClaim(r); err != nil {
		return nil, err
	}
	actual := target
	if d.name != target {
		if actual, err = rename(r.Terminal, r.Space, r.Tab, target); err != nil {
			return nil, problemf(textRenameUnknown, err)
		}
	}
	if actual != target {
		// 保留原来的失效登记，避免旧名称被误当作普通实例。
		if d.old != nil {
			err = saveClaim(*d.old)
		} else {
			err = os.Remove(claimPath(r.Terminal))
		}
		if actual == "" {
			actual = textUnnamed
		}
		return nil, errors.Join(problemf(textRenameFailed, actual), err)
	}
	// 改名期间可能有人用了同一名称，或客户端已经更换。
	after, err := locate(r.Terminal)
	if err != nil {
		return nil, err
	}
	r.State = claimActive
	why := textClaimDuplicate
	if !sameName(after.space, target, after.tab.ID) {
		if why, err = r.trouble(after.space, after.tab, after.actor); err != nil {
			return nil, err
		}
	}
	if why != "" {
		r.State = claimPending
		restored := textNameRestored
		if done, _ := undoClaim(r, after.space, after.tab); !done {
			restored = textNameKept
		}
		return nil, problemf(textClaimRefused, why, restored)
	}
	if err := saveClaim(r); err != nil {
		return nil, err
	}
	return r.report(after.actor, claimActive, &yes)
}

// undoClaim 还原由任命产生的名称，成功后删除登记。未能还原时保留登记，旧名称不会被当作普通实例。
func undoClaim(r claimRecord, s *space, b *tab) (done bool, name string) {
	current, want := b.name(), r.Previous
	if (current == r.Target || current == r.Stale) && current != want {
		if len(b.Terminals) != 1 {
			return false, current // 改名会影响同一 Tab 中的其他终端
		}
		if digits.MatchString(want) || sameName(s, want, r.Tab) {
			want = "" // 未命名的 Tab 显示为编号，原名称已被占用时也改为未命名
		}
		actual, err := rename(r.Terminal, r.Space, r.Tab, want)
		if err != nil || actual == current {
			return false, current
		}
		current = actual
	}
	err := os.Remove(claimPath(r.Terminal))
	return err == nil || errors.Is(err, fs.ErrNotExist), current
}

var digits = regexp.MustCompile(`^[0-9]+$`)

// revokeClaim 撤销本终端的任命。可由同一终端后来的会话或登录 Shell 执行，以便清理失效的名称。
func revokeClaim() (*claimReport, error) {
	release, err := terminalLock(false)
	if err != nil {
		return nil, err
	}
	defer release()
	p, err := locate("")
	if err != nil {
		return nil, err
	}
	if p.space.remote() || strings.Contains(p.actor.Address, "/") {
		return nil, problem(textRemoteCaller)
	}
	// 只能由登录 Shell 或终端当前的客户端直接执行，不能由客户端内嵌套启动的另一个客户端执行。
	if clientsBetween(p.actor.PID) != 0 && clientsBetween(p.actor.Foreground.PID) != 0 {
		return nil, problem(textRevokeNotOwn)
	}
	r, err := loadClaim(p.actor.Address)
	if err != nil {
		return nil, err
	}
	if !r.of(p.actor) {
		return &claimReport{Status: "none", Changed: &no, Terminal: p.actor.Address}, nil
	}
	unlock, err := roleLocks(p.space.ID, r.Target)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// 先让登记失效。即使改名失败，它也不会再被当作有效任命。
	r.State = claimEnded
	if err := saveClaim(*r); err != nil {
		return nil, err
	}
	r.Space, r.Tab = p.space.ID, p.tab.ID
	done, name := undoClaim(*r, p.space, p.tab)
	if !done {
		why := textRevokeName
		if len(p.tab.Terminals) != 1 {
			why = textRevokePanes
		}
		return nil, problemf(textRevoked, why)
	}
	return &claimReport{Status: "revoked", Changed: &yes, Role: r.Target, Terminal: p.actor.Address, Name: &name}, nil
}

func showClaim() (*claimReport, error) {
	p, err := locate("")
	if err != nil {
		return nil, err
	}
	r, err := loadClaim(p.actor.Address)
	if err != nil {
		return nil, err
	}
	if !r.of(p.actor) {
		name := p.tab.name()
		return &claimReport{Status: "none", Terminal: p.actor.Address, Name: &name}, nil
	}
	why, err := r.trouble(p.space, p.tab, p.actor)
	if err != nil {
		return nil, err
	}
	if why == "" {
		reg, err := loadRegistry()
		if err != nil {
			return nil, err
		}
		here, err := whereAmI(reg)
		if err != nil {
			return nil, err
		}
		if !reg.roles(here.project).has(baseName(r.Target)) {
			why = textClaimNoRole
		} else if r.Session != "" && r.Session != ownSession(r.Kind) {
			why = textClaimReplaced
		}
	}
	status := claimActive
	if why != "" {
		status = "invalid"
	}
	out, err := r.report(p.actor, status, &no)
	if err != nil {
		return nil, err
	}
	out.Reason = why
	return out, nil
}

// claimInHook 供 SessionStart hook 使用：对话更换或无法核实时结束本终端的任命。须持有 terminalLock。
// 返回本次 hook 所属的对话不能使用任命的原因，空字符串表示可以。不查询 App 或 core，只看进程关系和对话编号。
func claimInHook(p hookPayload) (string, error) {
	r, err := loadClaim(os.Getenv("HC_TERMINAL_ID"))
	if err != nil || r == nil || r.State != claimActive {
		return "", err
	}
	between := clientsBetween(r.ClientPID)
	if between > 0 {
		return textClaimMainOnly, nil
	}
	session := sessionDigest(p.session())
	same := session == r.Session
	if session == "" || r.Session == "" {
		same = p.Source == "compact"
	}
	switch {
	case between < 0:
		r.State = claimUnverified
	case !same:
		r.State = claimReplaced
	default:
		return "", nil
	}
	return "", saveClaim(*r)
}

func claimCommand(args []string) int {
	var out *claimReport
	var err error
	switch {
	case len(args) == 0:
		out, err = showClaim()
	case len(args) == 1 && args[0] == "--revoke":
		out, err = revokeClaim()
	case len(args) == 1 || len(args) == 2 && args[1] == "--dry-run":
		out, err = claim(args[0], len(args) == 2)
	default:
		err = problem(textClaimUsageAll)
	}
	if err != nil {
		var known problem
		if !errors.As(err, &known) {
			err = problemf(textClaimIncomplete, err)
		}
		return fail(err)
	}
	printJSON(out)
	if out.Status == "invalid" {
		return 2
	}
	return 0
}

func printJSON(v any) {
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	e.Encode(v)
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "hr: "+err.Error())
	return 1
}
