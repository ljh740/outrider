package hr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/txn"
)

const noDaemon = "--no-daemon" // Codex 不使用多个会话共用的后台进程

// 启动命令、Herdr 上报的应用名和包装器 exec 后的程序名可能不同。
type client struct {
	command        string
	apps, programs []string
}

var (
	clientKinds = []string{"codex", "claude", "devin", "dsh", "agy"}
	clients     = map[string]client{
		"codex":  {"codex", []string{"codex"}, []string{"codex"}},
		"claude": {"claude", []string{"claude-code"}, []string{"claude"}},
		"devin":  {"devin", []string{"devin"}, []string{"devin"}},
		"dsh":    {"dsh", []string{"dsh"}, []string{"dsh"}},
		"agy":    {"agy", []string{"agy", "antigravity", "antigravity-cli"}, []string{"agy", "antigravity"}},
	}
)

// kindOfApp 由 Herdr 上报的应用名得到客户端类型，未知时为空。
func kindOfApp(app string) string {
	return kindWhere(func(c client) bool { return slices.Contains(c.apps, app) })
}

// kindOfProgram 由前台程序名得到客户端类型，未知时为空。
func kindOfProgram(program string) string {
	return kindWhere(func(c client) bool { return slices.Contains(c.programs, program) })
}

func kindWhere(match func(client) bool) string {
	for _, kind := range clientKinds {
		if match(clients[kind]) {
			return kind
		}
	}
	return ""
}

func homeDir() string {
	return txn.Expand("~")
}

// envPath 返回环境变量指定的路径，没有时用默认值。
func envPath(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		if slices.Contains(strings.Split(v, "/"), "..") {
			return txn.Absolute(v)
		}
		return txn.Expand(v)
	}
	return txn.Expand(fallback)
}

// 指定位置的环境变量。
var (
	claimPaths = []string{"HOME", "HERDR_ROLES_STATE_DIR"}
	allPaths   = append([]string{"XDG_DATA_HOME", "XDG_STATE_HOME", "HERDR_ROLES_REGISTRY", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "ZDOTDIR"}, claimPaths...)
)

// checkPaths 确认环境变量指定的位置可用。在使用之前检查，避免读写到别的目录。
func checkPaths(names []string) error {
	for _, name := range names {
		if v := os.Getenv(name); v != "" {
			if err := txn.Check(v); err != nil {
				return problemf(textBadPath, name, v, err)
			}
		}
	}
	return nil
}

// registryPath 是角色注册表。它是用户数据，不随程序安装、升级或卸载。
func registryPath() string {
	return envPath("HERDR_ROLES_REGISTRY", "~/.agents/herdr-roles/roles.json")
}

// beside 是与注册表在同一目录的文件。
func beside(name string) string { return filepath.Join(filepath.Dir(registryPath()), name) }

func stateDir() string { return envPath("HERDR_ROLES_STATE_DIR", "~/.local/state/herdr-roles") }

// localRules 是注册表旁的本机角色说明，由用户自己编写。没有时为空。
func localRules() string {
	if path := beside("roles.md"); isFile(path) {
		return path
	}
	return ""
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

// which 在 PATH 中查找程序，没有时为空。
func which(name string) string {
	path, err := exec.LookPath(name)
	if err != nil && !errors.Is(err, exec.ErrDot) {
		return ""
	}
	return path
}

// run 执行命令并返回去掉首尾空白的输出。失败或没有输出时为空。
func run(dir, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Dir = dir
	out, err := c.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// succeeds 执行命令，只关心是否成功。
func succeeds(name string, args ...string) bool {
	res, err := hcrun.Exec{Timeout: 10 * time.Second}.Run(context.Background(), name, args, nil)
	return err == nil && res.Code == 0
}

// codexSupports 报告这个 Codex 是否有 --no-daemon。不能确认时 known 为 false。
// 在临时目录中执行，不写用户的配置。
func codexSupports(program string) (yes, known bool) {
	out, ok := askCodex(program, "--help")
	if !ok || strings.TrimSpace(out) == "" {
		return false, false
	}
	return codexFlag.MatchString(out), true
}

var codexFlag = regexp.MustCompile(`(?m)^\s*(-\w, )?` + regexp.QuoteMeta(noDaemon) + `\b`)

func askCodex(program string, args ...string) (string, bool) {
	empty, err := os.MkdirTemp("", "hr-codex-")
	if err != nil {
		return "", false
	}
	defer os.RemoveAll(empty)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, program, args...)
	c.Dir, c.Env, c.WaitDelay = empty, append(os.Environ(), "CODEX_HOME="+empty), time.Second
	out, err := c.Output()
	return string(out), err == nil
}

// checkCommand 在启动之前确认客户端可用。旧版 Codex 遇到不认识的参数会立即退出，先说明。
func checkCommand(r role) error {
	switch r.Kind {
	case "dsh", "agy", "devin":
		if which(r.Argv[0]) == "" {
			return problemf(textNotInstalled, r.Argv[0])
		}
	case "codex":
		if program := which(r.Argv[0]); program != "" && slices.Contains(r.Argv, noDaemon) {
			if yes, known := codexSupports(program); known && !yes {
				return problemf(textCodexTooOld, noDaemon, registryPath())
			}
		}
	}
	return nil
}

// role 是角色的启动模板。raw 保留注册表中的全部字段，用于列出。
type role struct {
	Kind        string   `json:"kind"`
	Argv        []string `json:"argv"`
	Duty        string   `json:"duty"`
	CheckResume bool     `json:"check_resume"`
	raw         map[string]any
	broken      bool // 字段类型不符
}

func newRole(raw map[string]any) role {
	r := role{}
	data, _ := json.Marshal(raw)
	r.broken = exact(data, &r) != nil
	r.raw = raw
	return r
}

// roles 按注册表中的顺序保存角色。
type roles struct {
	names []string
	by    map[string]map[string]any
}

func (r *roles) UnmarshalJSON(data []byte) error {
	var all map[string]any
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	names, err := keys(data)
	if err != nil {
		return err
	}
	r.names, r.by = names, map[string]map[string]any{}
	for name, v := range all {
		r.by[name], _ = v.(map[string]any) // 不是对象的条目记为空，由使用它的命令报告
	}
	return nil
}

// keys 按出现顺序列出对象的键。
func keys(data []byte) (out []string, err error) {
	d := json.NewDecoder(bytes.NewReader(data))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, err
	}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return nil, err
		}
		name := t.(string)
		var skip json.RawMessage
		if err := d.Decode(&skip); err != nil {
			return nil, err
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

type project struct {
	Name    string   `json:"name"`
	Root    string   `json:"root"`
	Spaces  []string `json:"spaces"`
	Roles   roles    `json:"roles"`
	Exclude []string `json:"exclude_roles"`
	Doc     string   `json:"doc"`
}

func (p *project) root() string { return realPath(p.Root) }

// in 报告项目是否可以在这个 Space 中使用。没有写明时不限制。
func (p *project) in(space string) bool {
	return p == nil || p.Spaces == nil || slices.Contains(p.Spaces, space)
}

func (p *project) doc() string {
	if doc := txn.Expand(p.Doc); filepath.IsAbs(doc) {
		return doc
	}
	return txn.Absolute(p.root() + "/" + p.Doc)
}

type registry struct {
	Roles    roles             `json:"roles"`
	Projects []*project        `json:"projects"`
	Clients  map[string]string `json:"clients"`
}

func loadRegistry() (*registry, error) {
	path := registryPath()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, problemf(textNoRegistry, path)
	}
	if err != nil {
		return nil, problemf(textBadRegistry, path, err)
	}
	r, err := parseRegistry(data)
	if err == nil && slices.ContainsFunc(r.Projects, func(p *project) bool { return p.Root == "" }) {
		err = errors.New(textNoRoot)
	}
	for i := 0; err == nil && i < len(r.Projects); i++ {
		err = txn.Check(r.Projects[i].Root)
	}
	if err != nil {
		return nil, problemf(textBadRegistry, path, err)
	}
	return r, nil
}

func parseRegistry(data []byte) (*registry, error) {
	var r *registry
	if err := exact(data, &r); err != nil {
		return nil, err
	}
	if r == nil {
		return nil, errors.New(textNotObject)
	}
	if slices.Contains(r.Projects, nil) {
		return nil, errors.New(textNotObject)
	}
	return r, nil
}

// realPath 展开 ~ 并跟随软链接，不要求路径存在。
func realPath(path string) string {
	path = filepath.Clean(txn.Absolute(path))
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return txn.Physical(path)
}

// mainRepo 返回主仓库根目录，在 worktree 里也解析回主仓库。不在仓库中时为空。
func mainRepo(dir string) string {
	common := run(dir, "git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if common == "" || filepath.Base(common) != ".git" {
		return ""
	}
	return realPath(filepath.Dir(common))
}

// worktree 返回所在仓库或 worktree 的顶层目录，不在仓库中时原样返回。
func worktree(dir string) string {
	if top := run(dir, "git", "rev-parse", "--show-toplevel"); top != "" {
		return top
	}
	return dir
}

func (r *registry) byRoot(root string) *project {
	for _, p := range r.Projects {
		if root != "" && p.root() == root {
			return p
		}
	}
	return nil
}

// byKey 按 name、root 或 root 目录名匹配项目。
func (r *registry) byKey(key string) *project {
	for _, p := range r.Projects {
		if root := p.root(); key == p.Name || key == root || key == filepath.Base(root) {
			return p
		}
	}
	return nil
}

// roleSet 是合并默认与项目角色的结果，按注册表中的顺序排列。
type roleSet struct {
	names []string
	by    map[string]role
}

func (s roleSet) has(name string) bool { _, ok := s.by[name]; return ok }

// MarshalJSON 原样输出每个角色的全部字段。
func (s roleSet) MarshalJSON() ([]byte, error) {
	out := map[string]map[string]any{}
	for name, r := range s.by {
		out[name] = r.raw
	}
	return json.Marshal(out)
}

func (r *registry) roles(p *project) roleSet {
	out := roleSet{by: map[string]role{}}
	add := func(name string, raw map[string]any) {
		if raw == nil {
			raw = map[string]any{}
		}
		if !out.has(name) {
			out.names = append(out.names, name)
		}
		out.by[name] = newRole(raw)
	}
	for _, name := range r.Roles.names {
		add(name, r.Roles.by[name])
	}
	if p == nil {
		return out
	}
	for _, name := range p.Roles.names {
		merged := map[string]any{}
		if override := p.Roles.by[name]; override != nil {
			for k, v := range r.Roles.by[name] {
				merged[k] = v
			}
			for k, v := range override {
				merged[k] = v
			}
		}
		add(name, merged)
	}
	for _, name := range p.Exclude { // 仅在当前项目排除继承的全局角色
		delete(out.by, name)
	}
	out.names = slices.DeleteFunc(out.names, func(n string) bool { return !out.has(n) })
	return out
}

var targetName = regexp.MustCompile(`^[a-z][a-z0-9_-]*(#[a-zA-Z0-9_-]+)?$`)

// spec 返回目标的启动模板，并检查它能否使用。
func (r *registry) spec(p *project, target string) (role, error) {
	if !targetName.MatchString(target) {
		return role{}, problem(textRoleName)
	}
	s, ok := r.roles(p).by[baseName(target)]
	switch {
	case !ok:
		return role{}, problemf(textUnknownRole, target)
	case s.broken || clients[s.Kind].command == "" || len(s.Argv) == 0 || slices.Contains(s.Argv, ""):
		return role{}, problem(textBadRole)
	case filepath.Base(s.Argv[0]) != clients[s.Kind].command:
		return role{}, problem(textRoleProgram)
	}
	return s, nil
}

// baseName 由 <角色>#<任务简称> 得到角色名。
func baseName(target string) string { name, _, _ := strings.Cut(target, "#"); return name }
