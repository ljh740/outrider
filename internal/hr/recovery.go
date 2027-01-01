package hr

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/proc"
	"github.com/ljh740/outrider/internal/txn"
)

// Herdr App 会话恢复。由 SessionStart 登记，恢复时只接受原终端的结构化记录。

var (
	resumable     = []string{"claude", "codex", "devin"}
	uuidPattern   = regexp.MustCompile(`^[0-9a-f]{8}-([0-9a-f]{4}-){3}[0-9a-f]{12}$`)
	devinPattern  = regexp.MustCompile(`^[A-Za-z0-9]+(-[A-Za-z0-9]+){1,7}$`)
	resumeAddress = regexp.MustCompile(`^t[0-9a-z]+$`)
	modelPattern  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:\[\]-]{0,110}$`)
	efforts       = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"}
)

//go:embed recovery.zsh
var recoveryScript string

func resumeDir() string { return filepath.Join(homeDir(), ".local/state/herdr-roles/resume") }

func resumeDisabled() bool {
	_, err := os.Lstat(filepath.Join(resumeDir(), "disabled"))
	return err == nil
}

// clientPath 返回恢复会话时使用的客户端：注册表中指定的，其次是 PATH 中的。
func clientPath(kind string) (string, error) {
	if path := registryPath(); isFile(path) {
		reg, err := loadRegistry()
		if err != nil {
			return "", problem(textResumeRegistry)
		}
		if chosen, ok := reg.Clients[kind]; ok {
			if chosen = txn.Expand(chosen); !filepath.IsAbs(chosen) || !executable(chosen) {
				return "", problem(textResumeClient)
			}
			return chosen, nil
		}
	}
	found := which(kind)
	if found == "" {
		return "", problemf(textResumeNoClient, kind)
	}
	return filepath.Abs(found)
}

// resumeHC 在登录脚本中调用 hc，PATH 可能还不完整，因此先看默认安装位置，并用较短的时限。
func resumeHC(v any, args ...string) error {
	program := filepath.Join(homeDir(), ".local/bin/hc")
	if !executable(program) {
		program = "hc"
	}
	res, err := hcrun.Exec{Timeout: 2 * time.Second}.Run(context.Background(), program, append(args, "--json"), nil)
	if err == nil && (res.Code != 0 || exact(res.Stdout, v) != nil) {
		err = errors.New("hc " + args[0])
	}
	if err != nil {
		return problemf(textResumeHC, err)
	}
	return nil
}

func resumeCore() (string, error) {
	var v struct {
		Core struct {
			ID string `json:"id"`
		} `json:"core"`
	}
	err := resumeHC(&v, "server", "status")
	return v.Core.ID, err
}

// binding 是终端在本机的唯一身份，在记录中写成数组。
type binding struct {
	Core, Terminal string
	CreatedMS      int64
}

func (b binding) MarshalJSON() ([]byte, error) {
	return json.Marshal([]any{b.Core, b.Terminal, b.CreatedMS})
}

func (b *binding) UnmarshalJSON(data []byte) error {
	var all []json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	if len(all) != 3 {
		return errors.New(textResumeUntrusted)
	}
	return errors.Join(json.Unmarshal(all[0], &b.Core), json.Unmarshal(all[1], &b.Terminal), json.Unmarshal(all[2], &b.CreatedMS))
}

func (b binding) path() string {
	return filepath.Join(resumeDir(), b.Terminal+"-"+digestOf(sprintf("[%q, %q, %d]", b.Core, b.Terminal, b.CreatedMS))[:24]+".json")
}

func bind(t *terminal, core string) (binding, error) {
	if !resumeAddress.MatchString(t.Address) || t.CreatedMS == 0 || core == "" {
		return binding{}, problem(textResumeIdentity)
	}
	return binding{core, t.Address, t.CreatedMS}, nil
}

// currentKept 返回本终端及其身份。终端须设为保留，否则重启后不会再出现。
func currentKept() (*terminal, binding, error) {
	address := os.Getenv("HC_TERMINAL_ID")
	if !resumeAddress.MatchString(address) {
		return nil, binding{}, problem(textResumeNoTerminal)
	}
	t := &terminal{}
	if err := resumeHC(t, "get", address); err != nil {
		return nil, binding{}, err
	}
	if t.Address != address || t.State != "live" || !t.Keep {
		return nil, binding{}, problem(textResumeNotKept)
	}
	core, err := resumeCore()
	if err != nil {
		return nil, binding{}, err
	}
	b, err := bind(t, core)
	return t, b, err
}

func resumeLock() (release func(), err error) {
	dir := resumeDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(dir); err != nil {
		return nil, err
	} else if !info.IsDir() || !private(info) {
		return nil, problemf(textPrivateDir, dir)
	}
	return lock(filepath.Join(dir, ".lock"), true)
}

// launchFlags 是恢复时沿用的启动参数。只保存模型、已知配置文件和思考等级，不记录提示词、环境和任意命令。
type launchFlags struct {
	Model    string `json:"model,omitempty"`
	Settings string `json:"settings,omitempty"`
	Effort   string `json:"effort,omitempty"`
	NoDaemon bool   `json:"no_daemon,omitempty"`
}

// args 检查各项并给出命令行参数。
func (f launchFlags) args(kind string) (out []string, err error) {
	if f.Settings != "" {
		file, err := filepath.EvalSymlinks(txn.Expand(f.Settings))
		if err != nil || kind != "claude" || filepath.Dir(file) != realPath(filepath.Join(homeDir(), ".claude/profiles")) || filepath.Ext(file) != ".json" {
			return nil, problem(textResumeSettings)
		}
		out = append(out, "--settings", file)
	}
	if f.Model != "" {
		if !modelPattern.MatchString(f.Model) {
			return nil, problem(textResumeModel)
		}
		out = append(out, "--model", f.Model)
	}
	if f.Effort != "" {
		if kind != "codex" || !slices.Contains(efforts, f.Effort) {
			return nil, problem(textResumeEffort)
		}
		out = append(out, "-c", fmt.Sprintf("model_reasoning_effort=%q", f.Effort))
	}
	if f.NoDaemon {
		if kind != "codex" {
			return nil, problem(textResumeDaemon)
		}
		out = append(out, noDaemon)
	}
	return out, nil
}

// read 从启动参数中取出可以沿用的各项，后出现的优先。
func (f *launchFlags) read(kind string, argv []string) {
	if len(argv) == 0 || programName(argv[0]) != kind {
		return
	}
	if end := slices.Index(argv, "--"); kind == "codex" && slices.Contains(argv[1:max(1, orEnd(end, len(argv)))], noDaemon) {
		f.NoDaemon = true // 恢复后仍不与其他会话共用后台进程
	}
	for i, word := range argv {
		name, value, joined := strings.Cut(word, "=")
		if !joined && i+1 < len(argv) {
			value = argv[i+1]
		}
		switch name {
		case "--model", "-m":
			if value != "" {
				f.Model = value
			}
		case "--settings":
			if value != "" && kind == "claude" {
				f.Settings = value
			}
		case "-c", "--config":
			if effort, ok := strings.CutPrefix(value, "model_reasoning_effort="); ok && kind == "codex" {
				f.Effort = strings.Trim(effort, `"'`)
			}
		}
	}
}

func orEnd(i, end int) int {
	if i < 0 {
		return end
	}
	return i
}

// 启动参数经这些环境变量传给客户端启动后的 hook。登记时终端可能只看到 zsh，读不到客户端参数。
const (
	envClient   = "HR_RECOVERY_CLI"
	envModel    = "HR_RECOVERY_MODEL"
	envSettings = "HR_RECOVERY_SETTINGS"
	envEffort   = "HR_RECOVERY_EFFORT"
	envNoDaemon = "HR_RECOVERY_NO_DAEMON"
	envOneShot  = "HR_RECOVERY_NONINTERACTIVE"
)

func captureFlags(kind string, t *terminal) (launchFlags, error) {
	var f launchFlags
	f.read(kind, t.Argv)
	f.read(kind, t.Foreground.Argv)
	if os.Getenv(envClient) == kind {
		for name, field := range map[string]*string{envModel: &f.Model, envSettings: &f.Settings, envEffort: &f.Effort} {
			if v := os.Getenv(name); v != "" {
				*field = v
			}
		}
		if kind == "codex" && os.Getenv(envNoDaemon) == "1" {
			f.NoDaemon = true
		}
	}
	_, err := f.args(kind)
	return f, err
}

func (f launchFlags) export(kind string) {
	os.Setenv(envClient, kind)
	daemon := ""
	if f.NoDaemon {
		daemon = "1"
	}
	for name, v := range map[string]string{envModel: f.Model, envSettings: f.Settings, envEffort: f.Effort, envNoDaemon: daemon} {
		os.Unsetenv(name)
		if v != "" {
			os.Setenv(name, v)
		}
	}
}

// exportFlags 在原地启动客户端之前，把它的参数留给之后的 hook。
func exportFlags(kind string, argv []string) error {
	var f launchFlags
	f.read(kind, argv)
	if _, err := f.args(kind); err != nil {
		return err
	}
	f.export(kind)
	return nil
}

// resumeRecord 是一个终端中可以恢复的会话。
type resumeRecord struct {
	Binding  binding     `json:"binding"`
	Shell    int         `json:"shell"` // 登记时终端的根进程
	PID      int         `json:"pid"`   // 客户端进程
	Kind     string      `json:"kind"`
	SID      string      `json:"sid"`
	Cwd      string      `json:"cwd"`
	Flags    launchFlags `json:"flags"`
	Method   string      `json:"method"` // 固定为 shell，由恢复脚本启动
	Boot     string      `json:"boot"`
	Recorded int64       `json:"recorded"`
}

func loadResume(path string) (*resumeRecord, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !private(info) || info.Size() > 16384 {
		return nil, problem(textResumeUntrusted)
	}
	data, err := os.ReadFile(path)
	r := &resumeRecord{}
	if err != nil || json.Unmarshal(data, r) != nil || r.Binding.Core == "" || r.PID < 2 {
		return nil, problem(textResumeUntrusted)
	}
	return r, nil
}

func validSession(kind, sid string) bool {
	pattern := uuidPattern
	if kind == "devin" {
		pattern = devinPattern
	}
	return slices.Contains(resumable, kind) && len(sid) <= 100 && pattern.MatchString(sid)
}

// topClient 返回启动本 hook 的客户端进程，它必须是终端内交互式的顶层客户端，否则为 0。
// 嵌套 CLI 和工具子进程不能接管父会话。SessionStart 可能早于 core 的前台程序缓存，因此看进程组和根进程。
func topClient(t *terminal, kind string) int {
	found := 0
	for pid, n := os.Getppid(), 0; pid > 1 && n < 12; n++ {
		p, ok := proc.Get(pid)
		if !ok {
			return 0
		}
		if name := programName(p.Name); slices.Contains(resumable, name) {
			if found != 0 || name != kind || p.Group != p.Foreground || !p.Terminal {
				return 0
			}
			found = pid
		}
		if pid == t.PID {
			return found
		}
		pid = p.Parent
	}
	return 0
}

// registerSession 供 SessionStart hook 使用，登记当前会话供以后恢复。不符合条件时不登记，也不报错。
func registerSession(kind string, p hookPayload) error {
	sid := p.session()
	if p.Event != "" && p.Event != "SessionStart" || resumeDisabled() || !validSession(kind, sid) {
		return nil
	}
	t, id, err := currentKept()
	if err != nil {
		return err
	}
	pid := topClient(t, kind)
	if pid == 0 || os.Getenv(envOneShot) == kind {
		return nil
	}
	cwd := p.Cwd
	if cwd == "" {
		cwd = t.Foreground.Cwd
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	real, err := filepath.EvalSymlinks(cwd)
	if err != nil || !filepath.IsAbs(cwd) {
		return problem(textResumeFolder)
	}
	flags, err := captureFlags(kind, t)
	if err != nil {
		return err
	}
	boot, err := proc.Boot()
	if err != nil {
		return err
	}
	release, err := resumeLock()
	if err != nil {
		return err
	}
	defer release()
	// 同一会话明确转移到另一个终端时，仅保留最后一次登记。
	all, _ := filepath.Glob(filepath.Join(resumeDir(), "t*-*.json"))
	for _, other := range all {
		if other == id.path() {
			continue
		}
		r, err := loadResume(other)
		if err != nil {
			note(textResumeIsolated)
		} else if r.Binding.Core == id.Core && r.Kind == kind && r.SID == sid {
			if err := os.Remove(other); err != nil {
				return err
			}
		}
	}
	return writePrivate(id.path(), resumeRecord{Binding: id, Shell: t.PID, PID: pid, Kind: kind, SID: sid, Cwd: real, Flags: flags, Method: "shell", Boot: boot, Recorded: time.Now().Unix()})
}

var notWord = regexp.MustCompile(`[^A-Za-z0-9]`)

// exists 确认客户端自己的历史中还有这个会话。
func (r *resumeRecord) exists() bool {
	if !validSession(r.Kind, r.SID) || !filepath.IsAbs(r.Cwd) || !isDir(r.Cwd) {
		return false
	}
	switch r.Kind {
	case "claude":
		folder := notWord.ReplaceAllString(r.Cwd, "-")
		info, err := os.Lstat(filepath.Join(homeDir(), ".claude/projects", folder, r.SID+".jsonl"))
		return err == nil && info.Mode().IsRegular() && info.Size() > 0
	case "codex":
		row, err := readRow(filepath.Join(homeDir(), ".codex/state_5.sqlite"),
			"SELECT cwd,rollout_path FROM threads WHERE id=? AND archived=0 AND source='cli'", r.SID, 2)
		return err == nil && row != nil && realPath(row[0]) == r.Cwd && isFile(row[1])
	default:
		row, err := readRow(filepath.Join(homeDir(), ".local/share/devin/cli/sessions.db"),
			"SELECT working_directory FROM sessions WHERE id=? AND hidden=0", r.SID, 1)
		return err == nil && row != nil && realPath(row[0]) == r.Cwd
	}
}

// command 核对记录，返回恢复会话的参数，不含程序。不查找客户端，调用者的 PATH 可能与终端不同。
func (r *resumeRecord) command(id binding) ([]string, error) {
	if r.Binding != id {
		return nil, problem(textResumeChanged)
	}
	if !r.exists() {
		return nil, problem(textResumeMissing)
	}
	args, err := r.Flags.args(r.Kind)
	if err != nil {
		return nil, err
	}
	how := "--resume"
	if r.Kind == "codex" {
		how = "resume"
	}
	return append(args, how, r.SID), nil
}

func forgetSession() error {
	_, id, err := currentKept()
	if err != nil {
		return err
	}
	release, err := resumeLock()
	if err != nil {
		return err
	}
	defer release()
	if err := os.Remove(id.path()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	fmt.Println(textResumeForgotten)
	return nil
}

type resumeRow struct {
	Terminal string `json:"terminal"`
	Agent    string `json:"agent"`
	Session  string `json:"session"`
	Status   string `json:"status"`
}

func resumeStatus(asJSON bool) error {
	core, err := resumeCore()
	if err != nil {
		return err
	}
	// 只取地址。hc ls 中的 status 是字符串，与 hc get 不同，不能用 terminal 解析。
	var all struct {
		Terminals []struct {
			Address string `json:"address"`
		} `json:"terminals"`
	}
	if err := resumeHC(&all, "ls"); err != nil {
		return err
	}
	rows := []resumeRow{}
	for _, item := range all.Terminals {
		if !resumeAddress.MatchString(item.Address) {
			continue
		}
		t := &terminal{}
		if err := resumeHC(t, "get", item.Address); err != nil {
			return err
		}
		id, err := bind(t, core)
		if err != nil {
			return err
		}
		row := resumeRow{Terminal: item.Address, Status: textResumeNone}
		r, err := loadResume(id.path())
		if err == nil {
			_, err = r.command(id)
		}
		switch {
		case err == nil:
			row.Agent, row.Session, row.Status = r.Kind, r.SID[:min(8, len(r.SID))], textResumeReady
		case !errors.Is(err, fs.ErrNotExist):
			row.Status = textResumeUnsure
		}
		if !t.Keep && row.Status != textResumeUnsure {
			row.Status = textResumeUnkept
		}
		if resumeDisabled() {
			row.Status = textResumeOff
		}
		rows = append(rows, row)
	}
	if asJSON {
		printJSON(rows)
		return nil
	}
	for _, r := range rows {
		fmt.Printf("%-5s %-8s %-8s %s\n", r.Terminal, r.Status, r.Agent, r.Session)
	}
	return nil
}

func recoveryCommand(args []string) int {
	var err error
	switch {
	case slices.Equal(args, []string{"--forget"}):
		err = forgetSession()
	case len(args) == 0 || slices.Equal(args, []string{"--json"}):
		err = resumeStatus(len(args) == 1)
	default:
		fail(problem(textResumeUsage))
		return 2
	}
	if err != nil {
		return fail(err)
	}
	return 0
}

// shellScript 是可选的 zsh 恢复脚本。只输出，不写入任何 shell 配置。
func shellScript() (string, error) {
	self, err := ownProgram()
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(recoveryScript, "@HR@", quote(self)), nil
}

// resumeCommand 由 recoveryScript 在提示符出现之前调用，成功时换成原来的客户端，不再返回。
func resumeCommand(args []string) int {
	if len(args) != 1 || args[0] != "startup" && args[0] != "clear" {
		return 2
	}
	if err := resume(args[0] == "clear"); err != nil {
		note(textResumeFailed, err)
		return 1
	}
	return 0
}

func resume(clear bool) error {
	if resumeDisabled() || !isDir(resumeDir()) {
		return nil
	}
	t, id, err := currentKept()
	if err != nil {
		return err
	}
	if t.PID != os.Getppid() {
		return nil // 子 Shell、旁路执行不拥有原终端
	}
	release, err := resumeLock()
	if err != nil {
		return err
	}
	defer release()
	path := id.path()
	r, err := loadResume(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.Binding != id {
		return problem(textResumeChanged)
	}
	boot, err := proc.Boot()
	if err != nil {
		return err
	}
	sameBoot := r.Boot == boot
	if sameBoot && r.Shell == t.PID {
		return os.Remove(path) // 原 Shell 已回到提示符
	}
	if clear {
		return nil
	}
	// 原进程仍在运行时不能再启动它，即便登录脚本被多次加载。
	if p, alive := proc.Get(r.PID); sameBoot && alive && programName(p.Name) == r.Kind {
		return problem(textResumeRunning)
	}
	command, err := r.command(id)
	if err != nil {
		return err
	}
	program, err := clientPath(r.Kind)
	if err != nil {
		return err
	}
	// 在改动记录之前检查。不悄悄去掉参数，否则会与其他会话共用后台进程，记错终端。
	if r.Flags.NoDaemon {
		if yes, known := codexSupports(program); known && !yes {
			return problemf(textResumeOldCodex, noDaemon)
		}
	}
	if err := os.Chdir(r.Cwd); err != nil {
		return err
	}
	// Codex 的旧会话可能没有新的 SessionStart。exec 保留进程号，先绑定本次进程，后续 hook 可用新 ID 替换。
	if r.Kind == "codex" {
		next := *r
		next.Shell, next.PID, next.Boot, next.Recorded = t.PID, os.Getpid(), boot, time.Now().Unix()
		err = writePrivate(path, next)
	} else {
		err = os.Remove(path)
	}
	if err != nil {
		return err
	}
	r.Flags.export(r.Kind)
	// 启动成功后锁随之释放。失败时在锁内还原，留待下次恢复。
	err = syscall.Exec(program, append([]string{program}, command...), os.Environ())
	return errors.Join(problemf(textResumeExec, reason(err)), writePrivate(path, *r))
}
