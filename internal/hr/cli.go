// Package hr 在 Herdr App 中按角色启动、复用和检查 agent 会话，并配置本机的 agent 规则。
package hr

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/ljh740/outrider/internal/buildinfo"
	"github.com/ljh740/outrider/internal/cmdline"
)

// Main 执行 hr，返回退出码。
func Main(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, textUsage)
		return 2
	}
	name, rest := args[0], args[1:]
	if slices.ContainsFunc(args, func(a string) bool { return a == "-h" || a == "--help" }) {
		if name == "setup" {
			fmt.Print(textSetupUsage)
		} else {
			fmt.Print(textUsage)
		}
		return 0
	}
	switch name {
	case "-V", "--version":
		fmt.Println("hr " + buildinfo.Current().Version)
		return 0
	case "version":
		info, err := buildinfo.Fingerprint()
		if err != nil {
			return fail(err)
		}
		printJSON(info)
		return 0
	case "setup": // 错误以 JSON 返回
		return setupCommand(rest)
	case "hook": // 错误写进提示
		return hookCommand(rest)
	}
	if err := checkPaths(allPaths); err != nil {
		return fail(err)
	}
	switch name {
	case "_resume": // 由会话恢复脚本调用
		return resumeCommand(rest)
	case "card":
		return cardCommand(rest)
	case "init":
		return initCommand(rest)
	case "claim":
		return claimCommand(rest)
	case "recovery":
		return recoveryCommand(rest)
	case "doctor":
		return doctorCommand(rest)
	case "shell-init":
		if !slices.Equal(rest, []string{"zsh"}) {
			return fail(problem(textShellUsage))
		}
		script, err := shellScript()
		if err != nil {
			return fail(err)
		}
		fmt.Print(script)
		return 0
	}
	code, err := roleCommand(name, rest)
	var usage cmdline.UsageError
	if errors.As(err, &usage) {
		fail(err)
		return 2
	}
	if err != nil {
		return fail(err)
	}
	return code
}

func initCommand(args []string) int {
	if len(args) > 0 {
		return fail(problem(textInitUsage))
	}
	defaults, note := defaultRoles()
	path := registryPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return fail(problemf(textInitFailed, path, reason(err)))
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fail(problemf(textInitExists, path))
	}
	if err == nil {
		_, err = f.WriteString(exampleRegistry(defaults))
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		return fail(problemf(textInitFailed, path, reason(err)))
	}
	var uses []string
	for _, r := range defaults {
		uses = append(uses, sprintf(textInitRole, r.name, r.spec.Argv[0]))
	}
	fmt.Println(sprintf(textInitDone, path) + strings.Join(uses, "，"))
	if note == "" {
		note = textInitNext
	}
	fmt.Println(note)
	return 0
}

// exampleRegistry 是 hr init 写入的注册表，角色按介绍的顺序排列。
func exampleRegistry(roles []namedRole) string {
	var lines []string
	for _, r := range roles {
		spec, _ := json.Marshal(r.spec)
		lines = append(lines, fmt.Sprintf("    %q: %s", r.name, spec))
	}
	return "{\n  \"roles\": {\n" + strings.Join(lines, ",\n") + "\n  },\n  \"projects\": []\n}\n"
}

// roleCommand 处理需要角色注册表的命令：ls、ensure 和 <角色>。
func roleCommand(name string, args []string) (int, error) {
	var key string
	var dryRun, asJSON, focus bool
	var words []string
	p := cmdline.Spec{Usage: textUsage, Bools: map[string]*bool{"--dry-run": &dryRun}}
	switch name {
	case "ls":
		p.Bools["--json"] = &asJSON
		p.Texts = map[string]*string{"-p": &key, "--project": &key}
	case "ensure":
		p.Bools["--focus"], p.Words = &focus, &words
	default:
		if strings.HasPrefix(name, "-") {
			return 2, cmdline.Unknown(name, textUsage)
		}
	}
	if err := p.Parse(args); err != nil {
		return 2, err
	}
	target := name
	if name == "ensure" {
		if len(words) != 1 {
			return 2, cmdline.UsageError(textEnsureUsage)
		}
		target = words[0]
	}
	reg, err := loadRegistry()
	if err != nil {
		return 1, err
	}
	known := name == "ls"
	for _, p := range append([]*project{nil}, reg.Projects...) {
		known = known || reg.roles(p).has(baseName(target))
	}
	if known && !dryRun && key == "" {
		autoSync()
	}
	switch name {
	case "ls":
		var out listing
		if key != "" {
			out, err = listProject(reg, key)
		} else if out, err = listHere(reg); err == nil && !dryRun {
			archivePending()
		}
		if err != nil {
			return 1, err
		}
		if asJSON {
			printJSON(out)
		} else {
			fmt.Println(out)
		}
		return 0, nil
	case "ensure":
		out, err := ensure(reg, target, dryRun, focus)
		if err != nil {
			return 1, err
		}
		printJSON(out)
		if slices.Contains([]string{"ready", "starting", "would_create"}, out.Status) {
			return 0, nil
		}
		return 2, nil
	}
	return 0, launchHere(reg, target, dryRun)
}

func listHere(reg *registry) (listing, error) {
	here, err := whereAmI(reg)
	if err != nil {
		return listing{}, err
	}
	defined := reg.roles(here.project)
	return listing{here.space.ID, here.space.Name, here.folder, defined, listTabs(here.space, &defined)}, nil
}

// listProject 列出注册表中某个项目的角色和它的 Space，不要求在其中执行。
func listProject(reg *registry, key string) (listing, error) {
	p := reg.byKey(key)
	if p == nil {
		return listing{}, problemf(textNoProject, key)
	}
	if len(p.Spaces) == 0 {
		return listing{}, problem(textNoProjectSpace)
	}
	spaces, err := listSpaces()
	if err != nil {
		return listing{}, err
	}
	spaces = slices.DeleteFunc(spaces, func(s *space) bool { return s.Name != p.Spaces[0] })
	switch len(spaces) {
	case 0:
		return listing{}, problemf(textSpaceMissing, p.Spaces[0])
	case 1:
		defined := reg.roles(p)
		return listing{spaces[0].ID, spaces[0].Name, p.root(), defined, listTabs(spaces[0], &defined)}, nil
	}
	return listing{}, problemf(textSpaceTwice, p.Spaces[0])
}

// launchHere 在当前终端原地启动角色，成功时换成客户端，不再返回。已有可用会话时切换过去。
func launchHere(reg *registry, target string, dryRun bool) error {
	p, err := locate("")
	if err != nil {
		return err
	}
	if p.space.remote() || strings.Contains(p.actor.Address, "/") {
		return problem(textRemoteCaller)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	owner := reg.byRoot(mainRepo(cwd))
	want, err := reg.spec(owner, target)
	if err != nil {
		return err
	}
	if err := checkCommand(want); err != nil {
		return err
	}
	if !owner.in(p.space.Name) {
		return problem(textWrongSpace)
	}
	// 未注册项目没有预设 Space，必须匹配当前终端的实时目录。
	if live := p.actor.Foreground.Cwd; owner == nil && (live == "" || realPath(live) != realPath(cwd)) {
		return problem(textHereCwd)
	}
	if len(p.tab.Terminals) > 1 {
		return problem(textHerePanes)
	}
	// 当前 Tab 即将改名，不参与比较。角色已开时直接切过去，不在当前 Tab 再起一份。
	others := *p.space
	others.Tabs = slices.DeleteFunc(slices.Clone(others.Tabs), func(b *tab) bool { return b.ID == p.tab.ID })
	if open, err := openTab(&others, target, want, realPath(worktree(cwd))); err != nil {
		return err
	} else if open != nil {
		return showTab(p.space, open, dryRun)
	}
	if dryRun {
		fmt.Printf("herdr-app do tab.rename --id %s --name %s\ncd %s && exec %s\n", p.tab.ID, target, quote(cwd), quoteAll(want.Argv))
		return nil
	}
	program := which(want.Argv[0]) // 改名之前确认，没有安装时不留下改了一半的 Tab
	if program == "" {
		return problemf(textNotInstalled, want.Argv[0])
	}
	if p.tab.name() != target && !succeeds("herdr-app", "do", "tab.rename", "--id", p.tab.ID, "--name", target) {
		return problem(textHereRename)
	}
	fmt.Println(sprintf(textHereStarting, target, quoteAll(want.Argv)))
	if slices.Contains(resumable, want.Kind) {
		if err := exportFlags(want.Kind, want.Argv); err != nil {
			return problemf(textHereFlags, err)
		}
	}
	return problemf(textHereExec, program, reason(syscall.Exec(program, want.Argv, os.Environ())))
}

// openTab 查找已打开的角色，规则与 hr ensure 相同。有歧义或无法使用任命时报错，不新建也不切换。
func openTab(s *space, target string, want role, folder string) (*tab, error) {
	var same []*tab
	for _, b := range s.Tabs {
		if b.name() == target {
			same = append(same, b)
		}
	}
	if len(same) > 1 {
		return nil, problemf(textSameRole, target)
	}
	held, err := resolve(s, target, want, folder)
	if err != nil {
		// 按模板启动的同名 Tab 即使已退出或参数不同，也只是切换过去让用户查看。
		if len(same) == 1 {
			if claimed, again := appointed(same[0]); again == nil && !claimed {
				return same[0], nil
			}
		}
		return nil, err
	}
	if held == nil {
		return nil, nil
	}
	if held.Status == "ambiguous" {
		var names []string
		for _, c := range held.Candidates {
			names = append(names, c.Role)
		}
		return nil, problemf(textHereAmbiguous, target, strings.Join(names, "、"))
	}
	for _, b := range s.Tabs {
		if b.ID == held.Tab {
			return b, nil
		}
	}
	return nil, nil
}

func showTab(s *space, b *tab, dryRun bool) error {
	if dryRun {
		fmt.Printf("herdr-app do space.select --id %s && herdr-app do tab.select --id %s\n", s.ID, b.ID)
		return nil
	}
	if !succeeds("herdr-app", "do", "space.select", "--id", s.ID) || !succeeds("herdr-app", "do", "tab.select", "--id", b.ID) {
		return problemf(textShowFailed, b.name())
	}
	fmt.Println(sprintf(textShown, b.name(), terminals(b)))
	return nil
}
