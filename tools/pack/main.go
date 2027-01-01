// Command pack 从带版本标签的干净提交生成全部程序的可重复发布包，或校验已生成的包。
// 只写入输出目录，不创建标签、不上传、不安装。
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	debuginfo "debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ljh740/outrider/internal/buildinfo"
)

var allPlatforms = []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64"}

var tagRe = regexp.MustCompile(`^v((?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*))$`)

// bundle 是包含全部程序的包，也是整个项目的名称。
const bundle = "outrider"

// tool 是一个程序。每个程序按平台单独打包，另有一个包含全部程序的包。
type tool struct {
	ledger   bool              // 与其他组件共用台账
	licenses map[string]string // 依赖以外的第三方代码，名称对应仓库中的许可文件
}

var tools = map[string]tool{"handoff": {ledger: true}, "ask-human": {ledger: true}, "hv": {}, "hr": {}, "herdr-prefs": {},
	"herdr-mods": {licenses: map[string]string{
		"Herdr App 面板（personal-agents 和 personal-spaces）": "mods/personal-agents/LICENSE",
		"herdr-agent-recency": "internal/mods/LICENSE-herdr-agent-recency"}}}

// programs 返回一个包中的程序。
func programs(pack string) []string {
	if pack == bundle {
		return slices.Sorted(maps.Keys(tools))
	}
	return []string{pack}
}

// packs 是每个平台要生成的包。全部程序的包排在最后。
func packs() []string { return append(programs(bundle), bundle) }

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

const (
	metadataSchema = 1
	noticesName    = "THIRD_PARTY_NOTICES.txt"
	licenseName    = "LICENSE"
	sumsName       = "SHA256SUMS"
	maxArchive     = 256 << 20
)

// Manifest 描述一个版本的全部资产。内容只取决于提交、平台列表和 Go 工具链。
type Manifest struct {
	Schema     int          `json:"schema"`
	Version    string       `json:"version"`
	Tag        string       `json:"tag"`
	Commit     string       `json:"commit"`
	CommitTime string       `json:"commit_time"`
	GoVersion  string       `json:"go_version"`
	Data       DataVersions `json:"data_versions"` // handoff 与 ask-human 共用的台账
	Assets     []Asset      `json:"assets"`
}

// DataVersions 与 handoff、ask-human 的 version 报告中的共享数据版本字段一致。
// 不引用台账包：打包程序只依赖标准库，本机模块目录被改动时不会混入打包过程。
type DataVersions struct {
	Schema int `json:"schema_version"`
	Input  int `json:"input_schema"`
}

type Asset struct {
	Name     string            `json:"name"`
	Pack     string            `json:"pack"` // 程序名，全部程序的包为 outrider
	Platform string            `json:"platform"`
	Size     int64             `json:"size"`
	SHA256   string            `json:"sha256"`
	Programs map[string]Digest `json:"programs"`
}

type Digest struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func (m Manifest) base() string { return bundle + "-" + m.Version }
func (m Manifest) assetBase(pack, platform string) string {
	return pack + "-" + m.Version + "-" + strings.ReplaceAll(platform, "/", "-")
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "打包失败：", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	// 来源由 package.sh 按固定位置传入，先于公开参数取出，不注册为选项。
	if len(args) < 3 || !filepath.IsAbs(args[0]) || !commitRe.MatchString(args[1]) || !filepath.IsAbs(args[2]) {
		return errors.New("请通过 package.sh 运行")
	}
	from := source{args[0], args[1], args[2]}
	args = args[3:]
	fs := flag.NewFlagSet("package.sh", flag.ContinueOnError)
	tag := fs.String("tag", "", "要求 HEAD 上的版本标签与此完全一致，例如 v1.2.3")
	dir := fs.String("out", "", "输出目录，默认 dist/packages")
	list := fs.String("platforms", strings.Join(allPlatforms, ","), "目标平台，逗号分隔")
	check := fs.String("verify", "", "静态校验已生成的版本目录，不执行其中的程序")
	execute := fs.Bool("execute", false, "与 -verify 同用：静态校验通过后执行本机平台的程序。仅限自己构建等可信来源")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "用法：./package.sh [选项]\n      ./package.sh -verify 版本目录 [-execute]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	// 按选项是否出现判断模式。空变量传来的空值不能当成没有指定，否则会改变模式或跳过核对。
	given := map[string]bool{}
	empty := ""
	fs.Visit(func(f *flag.Flag) {
		given[f.Name] = true
		if f.Value.String() == "" {
			empty = f.Name
		}
	})
	if empty != "" {
		return fmt.Errorf("-%s 的值不能为空", empty)
	}
	if given["verify"] {
		// 不能忽略 -platforms 等参数，让人误以为已按它校验。
		if fs.NArg() != 0 || given["tag"] || given["out"] || given["platforms"] {
			return errors.New("-verify 总是校验整个目录，不能与打包参数同时使用")
		}
		dir, err := physical(*check)
		if err != nil {
			return err
		}
		_, err = verify(ctx, dir, *execute, out)
		return err
	}
	if given["execute"] {
		return errors.New("-execute 只能与 -verify 同时使用")
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return fmt.Errorf("不认识参数 %q。一次打包全部程序，不能只选其中几个", fs.Arg(0))
	}
	if *tag != "" && !tagRe.MatchString(*tag) {
		return fmt.Errorf("标签 %q 不是 vX.Y.Z", *tag)
	}
	platforms, err := parsePlatforms(*list)
	if err != nil {
		return err
	}
	return pack(ctx, from, *tag, *dir, platforms, out)
}

func parsePlatforms(list string) ([]string, error) {
	platforms := strings.Split(list, ",")
	slices.Sort(platforms)
	for i, p := range platforms {
		if !slices.Contains(allPlatforms, p) || (i > 0 && platforms[i-1] == p) {
			return nil, fmt.Errorf("平台 %q 重复或不受支持，可选：%s", p, strings.Join(allPlatforms, "、"))
		}
	}
	return platforms, nil
}

// cleanEnv 去掉会改变仓库定位或编译结果的环境变量，再追加指定值。
func cleanEnv(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "GO") || strings.HasPrefix(name, "CGO_") || name == "ASK_HUMAN_ROLE" {
			continue
		}
		env = append(env, kv)
	}
	return append(env, extra...)
}

func command(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, name, args...)
	c.Dir, c.Env = dir, env
	c.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		if ctx.Err() != nil {
			return "", errors.New("已中断")
		}
		return "", fmt.Errorf("%s：%w\n%s", filepath.Base(name), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(stdout.String(), "\n"), nil
}

// commitFile 从提交中读取普通文件，不经过工作区路径。软链接和经链接目录的路径都会被拒绝。
func commitFile(ctx context.Context, src, commit, name string) ([]byte, error) {
	env := cleanEnv("GIT_NO_REPLACE_OBJECTS=1")
	entry, err := command(ctx, src, env, "git", "ls-tree", commit, "--", name)
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(entry)
	if len(fields) != 4 || (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" || fields[3] != name {
		return nil, fmt.Errorf("提交中的 %s 不是普通文件", name)
	}
	c := exec.CommandContext(ctx, "git", "cat-file", "blob", fields[2])
	c.Dir, c.Env = src, env
	return c.Output()
}

// source 是 package.sh 已固定的仓库、提交和取自该提交的标签校验脚本。
type source struct{ root, commit, tagScript string }

// release 是已通过标签校验的提交，以及它在输出目录旁的干净副本。
type release struct {
	version, tag, commit string
	when                 time.Time
	outDir, stage, src   string
}

func (r release) commitTime() string { return r.when.Format(time.RFC3339) }

// prepare 校验标签和输出目录，再取出该提交的独立副本。成功后由调用者清理 stage。
func prepare(ctx context.Context, from source, wantTag, out string) (r release, err error) {
	root := from.root
	gitEnv := cleanEnv("GIT_NO_REPLACE_OBJECTS=1")
	// 标签、版本和工作区规则与 build.sh release 使用同一份脚本。
	checked, err := command(ctx, root, gitEnv, from.tagScript, root)
	if err != nil {
		return r, err
	}
	fields := strings.Fields(checked)
	if len(fields) != 3 {
		return r, fmt.Errorf("无法识别标签校验结果 %q", checked)
	}
	r.commit, r.tag, r.version = fields[0], fields[1], fields[2]
	if match := tagRe.FindStringSubmatch(r.tag); match == nil || match[1] != r.version {
		return r, fmt.Errorf("标签 %s 与版本不一致", r.tag)
	}
	if r.commit != from.commit {
		return r, fmt.Errorf("打包期间 HEAD 从 %s 变为 %s", from.commit, r.commit)
	}
	if target, err := command(ctx, root, gitEnv, "git", "rev-parse", "--verify", "refs/tags/"+r.tag+"^{commit}"); err != nil || target != r.commit {
		return r, fmt.Errorf("标签 %s 不存在或不指向 %s", r.tag, r.commit)
	}
	if wantTag != "" && wantTag != r.tag {
		return r, fmt.Errorf("HEAD 的标签是 %s，不是要求的 %s", r.tag, wantTag)
	}
	if r.outDir, err = prepareOutput(ctx, root, out, gitEnv); err != nil {
		return r, err
	}
	if r.stage, err = os.MkdirTemp(r.outDir, ".pack-"); err != nil {
		return r, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(r.stage)
		}
	}()
	r.src = filepath.Join(r.stage, "src")
	if err = checkout(ctx, root, r.src, r.commit); err != nil {
		return r, err
	}
	seconds, err := command(ctx, r.src, gitEnv, "git", "show", "-s", "--format=%ct", "HEAD")
	if err != nil {
		return r, err
	}
	unix, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return r, err
	}
	r.when = time.Unix(unix, 0).UTC()
	return r, nil
}

func pack(ctx context.Context, from source, wantTag, out string, platforms []string, log io.Writer) error {
	r, err := prepare(ctx, from, wantTag, out)
	if err != nil {
		return err
	}
	defer os.RemoveAll(r.stage)
	outDir, stage, src, when := r.outDir, r.stage, r.src, r.when
	m := Manifest{Schema: metadataSchema, Commit: r.commit, Tag: r.tag, Version: r.version, CommitTime: r.commitTime()}
	tc, err := toolchain(ctx, src, filepath.Join(stage, "mod"))
	if err != nil {
		return err
	}
	m.GoVersion = tc.version
	license, err := commitFile(ctx, src, m.Commit, licenseName)
	if err != nil {
		return err
	}
	// 无论目标平台有哪些，都先构建并执行本机版本，确认标签版本确实写入了程序。
	host := runtime.GOOS + "/" + runtime.GOARCH
	built := map[string]string{}
	compile := func(platform string) (string, error) {
		if dir := built[platform]; dir != "" {
			return dir, nil
		}
		dir := filepath.Join(stage, "bin-"+strings.ReplaceAll(platform, "/", "-"))
		if err := os.Mkdir(dir, 0o755); err != nil {
			return "", err
		}
		for _, name := range programs(bundle) {
			if err := tc.build(ctx, src, filepath.Join(dir, name), m, name, platform); err != nil {
				return "", err
			}
		}
		built[platform] = dir
		return dir, nil
	}
	own, err := compile(host)
	if err != nil {
		return err
	}
	for _, name := range programs(bundle) {
		if err := m.runReport(ctx, filepath.Join(own, name), name, host); err != nil {
			return err
		}
	}
	ready := filepath.Join(stage, "ready")
	if err := os.Mkdir(ready, 0o755); err != nil {
		return err
	}
	for _, platform := range platforms {
		bins, err := compile(platform)
		if err != nil {
			return err
		}
		for _, name := range packs() {
			readme, err := commitFile(ctx, src, m.Commit, "packaging/"+name+".md")
			if err != nil {
				return err
			}
			c := contents{"README.md": readme, licenseName: license}
			if c[noticesName], err = tc.notices(ctx, src, bins, programs(name)); err != nil {
				return err
			}
			for _, p := range programs(name) {
				if c[p], err = os.ReadFile(filepath.Join(bins, p)); err != nil {
					return err
				}
			}
			asset, err := writeArchive(ready, m, name, platform, when, c)
			if err != nil {
				return err
			}
			m.Assets = append(m.Assets, asset)
		}
	}
	if err := writeIndex(ready, m); err != nil {
		return err
	}
	if _, err := verify(ctx, ready, slices.Contains(platforms, host), log); err != nil {
		return fmt.Errorf("回读校验：%w", err)
	}
	if ctx.Err() != nil {
		return errors.New("已中断")
	}
	return publish(ready, filepath.Join(outDir, m.base()), log)
}

// physical 返回已存在路径的真实位置。filepath 的 Abs、Join 会按字面消去 ..，
// 经过目录链接时会指向另一个目录，因此使用用户给出的路径前必须先解析。
func physical(p string) (string, error) {
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		p = wd + string(filepath.Separator) + p
	}
	return filepath.EvalSymlinks(p)
}

// physicalOutput 解析输出路径中的 ..。最后一级可以不存在，也不跟随它，仍由后续检查拒绝链接。
func physicalOutput(p string) (string, error) {
	if !slices.Contains(strings.Split(filepath.ToSlash(p), "/"), "..") {
		return filepath.Abs(p)
	}
	// 去掉末尾的 / 和 /.，它们不改变位置，却会让最后一级链接被提前跟随。
	for len(p) > 1 && (strings.HasSuffix(p, "/") || strings.HasSuffix(p, "/.")) {
		p = strings.TrimSuffix(strings.TrimSuffix(p, "."), "/")
	}
	dir, base := filepath.Split(p)
	if base == ".." {
		dir, base = p, ""
	} else if dir == "" {
		dir = "."
	}
	dir, err := physical(dir)
	if err != nil {
		return "", fmt.Errorf("输出路径含有 ..，其上级目录必须已存在：%w", err)
	}
	return filepath.Join(dir, base), nil
}

// prepareOutput 只接受普通目录。位于仓库内时必须已被忽略，不能写进源码或 Git 目录。
func prepareOutput(ctx context.Context, root, out string, gitEnv []string) (string, error) {
	if out == "" {
		out = filepath.Join(root, "dist", "packages")
		if fi, err := os.Lstat(filepath.Dir(out)); err == nil && !fi.IsDir() {
			return "", errors.New("dist 不是普通目录，请先检查")
		}
	}
	out, err := physicalOutput(out)
	if err != nil {
		return "", err
	}
	if fi, err := os.Lstat(out); err == nil && !fi.IsDir() {
		return "", fmt.Errorf("%s 已存在且不是普通目录", out)
	} else if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	// 先找到最近的已存在上级并解析真实位置，确认安全后才创建目录。
	existing, rest := out, ""
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = filepath.Dir(existing)
	}
	if existing, err = filepath.EvalSymlinks(existing); err != nil {
		return "", err
	}
	dirs, err := command(ctx, root, gitEnv, "git", "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	if err != nil {
		return "", err
	}
	for _, d := range strings.Split(dirs, "\n") {
		if _, in, err := within(existing, d); err != nil {
			return "", err
		} else if in {
			return "", errors.New("输出目录不能位于 Git 目录内")
		}
	}
	rel, in, err := within(existing, root)
	if err != nil {
		return "", err
	}
	if in {
		if rel = filepath.Join(rel, rest); rel == "." {
			return "", errors.New("输出目录不能是仓库根目录")
		}
		if _, err := command(ctx, root, gitEnv, "git", "check-ignore", "-q", "--", rel+"/x"); err != nil {
			return "", fmt.Errorf("输出目录 %s 位于仓库内且未被忽略", rel)
		}
	}
	out = filepath.Join(existing, rest)
	return out, os.MkdirAll(out, 0o755)
}

// within 逐级比较文件身份，判断已存在的 path 是否位于 dir 内。
// 大小写不敏感的文件系统上 .GIT 与 .git 是同一目录，不能只比较路径文字。
func within(path, dir string) (string, bool, error) {
	want, err := os.Stat(dir)
	if err != nil {
		return "", false, err
	}
	for p, rel := path, "."; ; p, rel = filepath.Dir(p), filepath.Join(filepath.Base(p), rel) {
		got, err := os.Stat(p)
		if err != nil {
			return "", false, err
		}
		if os.SameFile(got, want) {
			return rel, true, nil
		}
		if p == filepath.Dir(p) {
			return "", false, nil
		}
	}
}

// checkout 取出该提交的独立副本。被忽略或标记为 assume-unchanged 的本地内容、
// 其他标签和用户 Git 配置都不会进入构建。
func checkout(ctx context.Context, root, src, commit string) error {
	if err := os.Mkdir(src, 0o755); err != nil {
		return err
	}
	env := cleanEnv("GIT_NO_REPLACE_OBJECTS=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TEMPLATE_DIR=")
	for _, args := range [][]string{
		{"init", "-q"},
		// 软链接只还原为普通文本文件，编译和打包都不会读到提交以外的内容。
		{"config", "core.symlinks", "false"},
		{"fetch", "-q", "--no-tags", "--update-shallow", root, "HEAD"},
		{"checkout", "-q", "--detach", "FETCH_HEAD"},
	} {
		if _, err := command(ctx, src, env, "git", args...); err != nil {
			return err
		}
	}
	got, err := command(ctx, src, env, "git", "rev-parse", "HEAD")
	if err == nil && got != commit {
		err = fmt.Errorf("打包期间 HEAD 从 %s 变为 %s", commit, got)
	}
	return err
}

type goTool struct {
	env           []string
	version, root string
}

// toolchain 固定会影响产物的 Go 设置，只沿用编译缓存、代理和校验库地址。
// 依赖解到全新的私有目录 mod：已下载的压缩包可离线复用，但须先通过 go.sum 校验，
// 本机模块目录中被改动或添加的文件不会进入构建和许可汇总。
func toolchain(ctx context.Context, src, mod string) (goTool, error) {
	names := []string{"GOVERSION", "GOROOT", "GOMODCACHE", "GOCACHE", "GOPROXY", "GOSUMDB"}
	query := cleanEnv("GOTOOLCHAIN=local")
	for _, name := range append(names[2:], "GOPATH") {
		if v, ok := os.LookupEnv(name); ok {
			query = append(query, name+"="+v)
		}
	}
	text, err := command(ctx, src, query, "go", append([]string{"env", "-json"}, names...)...)
	if err != nil {
		return goTool{}, err
	}
	var v map[string]string
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return goTool{}, err
	}
	local := url.URL{Scheme: "file", Path: filepath.Join(v["GOMODCACHE"], "cache", "download")}
	env := cleanEnv("GOENV=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=-mod=readonly -modcacherw", "GOAMD64=v1", "GOARM64=v8.0",
		"CGO_ENABLED=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GOMODCACHE="+mod, "GOPATH="+mod, "GOCACHE="+v["GOCACHE"], "GOPROXY="+local.String()+","+v["GOPROXY"], "GONOPROXY=none", "GOSUMDB="+v["GOSUMDB"])
	return goTool{env: env, version: v["GOVERSION"], root: v["GOROOT"]}, nil
}

func (g goTool) build(ctx context.Context, src, dest string, m Manifest, name, platform string) error {
	goos, arch, _ := strings.Cut(platform, "/")
	env := append(slices.Clone(g.env), "GOOS="+goos, "GOARCH="+arch)
	_, err := command(ctx, src, env, "go", "build", "-trimpath", "-buildvcs=true",
		"-ldflags=-s -w -X github.com/ljh740/outrider/internal/buildinfo.releaseVersion="+m.Version, "-o", dest, "./cmd/"+name)
	return err
}

var licenseRe = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)([-._].*)?$`)

// notices 汇总实际链接进这些程序的模块许可原文，同一份只列一次。缺少许可文件时拒绝打包。
func (g goTool) notices(ctx context.Context, src, bins string, names []string) ([]byte, error) {
	deps, extra := map[string]string{}, map[string]string{}
	for _, name := range names {
		info, err := debuginfo.ReadFile(filepath.Join(bins, name))
		if err != nil {
			return nil, err
		}
		for _, dep := range info.Deps {
			if dep.Replace != nil {
				return nil, fmt.Errorf("不打包使用 replace 的依赖 %s", dep.Path)
			}
			deps[dep.Path] = dep.Version
		}
		maps.Copy(extra, tools[name].licenses)
	}
	var b bytes.Buffer
	b.WriteString("本程序静态链接了以下第三方组件。各组件适用其自身许可。\nOutrider 本身采用 MIT 许可，全文见 LICENSE。\n")
	add := func(title string, files ...string) error {
		if len(files) == 0 {
			return fmt.Errorf("%s 没有许可文件", title)
		}
		for _, f := range files {
			text, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "\n======== %s · %s ========\n\n%s\n", title, filepath.Base(f), bytes.TrimSpace(text))
		}
		return nil
	}
	// Homebrew 把 Go 的许可文件放在 GOROOT 的上一级。
	goLicense := filepath.Join(g.root, "LICENSE")
	if _, err := os.Stat(goLicense); os.IsNotExist(err) {
		goLicense = filepath.Join(filepath.Dir(g.root), "LICENSE")
	}
	if err := add("Go "+g.version, goLicense); err != nil {
		return nil, err
	}
	for _, path := range slices.Sorted(maps.Keys(deps)) {
		dir, err := command(ctx, src, g.env, "go", "list", "-m", "-f", "{{.Dir}}", path)
		if err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		var files []string
		for _, e := range entries {
			if e.Type().IsRegular() && licenseRe.MatchString(e.Name()) {
				files = append(files, filepath.Join(dir, e.Name()))
			}
		}
		if err := add(path+" "+deps[path], files...); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(extra)) {
		if err := add(name, filepath.Join(src, filepath.FromSlash(extra[name]))); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

// contents 是包中的文件，按名称取得内容。
type contents map[string][]byte

// buildTar 生成唯一的规范归档。归属、时间和格式固定，不带构建者的用户名或本机路径。
func buildTar(m Manifest, pack, platform string, when time.Time, c contents) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range append([]string{"", "README.md", licenseName, noticesName}, programs(pack)...) {
		h := &tar.Header{Typeflag: tar.TypeReg, Name: m.assetBase(pack, platform) + "/" + name, Mode: 0o644, Size: int64(len(c[name])), ModTime: when, Format: tar.FormatUSTAR}
		if name == "" {
			h.Typeflag = tar.TypeDir
		} else if len(c[name]) == 0 {
			return nil, fmt.Errorf("%s 为空", name)
		}
		if name == "" || slices.Contains(programs(pack), name) {
			h.Mode = 0o755
		}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if _, err := tw.Write(c[name]); err != nil {
			return nil, err
		}
	}
	err := tw.Close()
	return buf.Bytes(), err
}

func writeArchive(dir string, m Manifest, pack, platform string, when time.Time, c contents) (Asset, error) {
	raw, err := buildTar(m, pack, platform, when, c)
	if err != nil {
		return Asset{}, err
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, err = zw.Write(raw)
	if err = errors.Join(err, zw.Close()); err != nil {
		return Asset{}, err
	}
	a := Asset{Name: m.assetBase(pack, platform) + ".tar.gz", Pack: pack, Platform: platform, Size: int64(buf.Len()), SHA256: digest(buf.Bytes()), Programs: map[string]Digest{}}
	for _, name := range programs(pack) {
		a.Programs[name] = digestOf(c[name])
	}
	return a, writeFile(filepath.Join(dir, a.Name), buf.Bytes())
}

// readArchive 解出程序。只接受单个 gzip 成员，且内容与规范归档逐字节相同，
// 因此多余条目、额外属性、填充区和尾部数据都会被发现。
func readArchive(m Manifest, pack, platform string, data []byte) (contents, error) {
	when, err := time.Parse(time.RFC3339, m.CommitTime)
	if err != nil {
		return nil, err
	}
	compressed := bytes.NewReader(data)
	zr, err := gzip.NewReader(compressed)
	if err != nil {
		return nil, err
	}
	zr.Multistream(false)
	if zr.Name != "" || zr.Comment != "" || len(zr.Extra) != 0 || !zr.ModTime.IsZero() {
		return nil, errors.New("gzip 头含有多余信息")
	}
	raw, err := io.ReadAll(io.LimitReader(zr, maxArchive+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxArchive {
		return nil, errors.New("解压后过大")
	}
	if compressed.Len() != 0 {
		return nil, errors.New("压缩包末尾有多余数据")
	}
	files, top := contents{}, m.assetBase(pack, platform)+"/"
	for tr := tar.NewReader(bytes.NewReader(raw)); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if files[strings.TrimPrefix(h.Name, top)], err = io.ReadAll(tr); err != nil {
			return nil, err
		}
	}
	want, err := buildTar(m, pack, platform, when, files)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(raw, want) {
		return nil, errors.New("包内条目、属性或附加数据不符合约定")
	}
	return files, nil
}

func (m Manifest) encode() ([]byte, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	return append(b, '\n'), err
}

func writeIndex(dir string, m Manifest) error {
	b, err := m.encode()
	if err != nil {
		return err
	}
	name := m.base() + ".json"
	if err := writeFile(filepath.Join(dir, name), b); err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, sumsName), sums(m, digest(b)))
}

func sums(m Manifest, manifestDigest string) []byte {
	var b strings.Builder
	for _, a := range m.Assets {
		fmt.Fprintf(&b, "%s  %s\n", a.SHA256, a.Name)
	}
	fmt.Fprintf(&b, "%s  %s.json\n", manifestDigest, m.base())
	return []byte(b.String())
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func digestOf(b []byte) Digest { return Digest{Size: int64(len(b)), SHA256: digest(b)} }

func writeFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// publish 用一次改名放入完整的版本目录。已有版本不覆盖：内容一致视为成功，不同则报错。
func publish(ready, dest string, log io.Writer) error {
	_, err := os.Lstat(dest)
	if os.IsNotExist(err) {
		if err = os.Rename(ready, dest); err == nil {
			fmt.Fprintf(log, "已生成 %s\n", dest)
			return nil
		}
		// 并发打包时对方可能先完成，按已有版本比较。
		if _, statErr := os.Lstat(dest); statErr != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	same, err := sameDir(ready, dest)
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("%s 已存在且内容不同，未覆盖。请核对后移走旧产物", dest)
	}
	fmt.Fprintf(log, "已存在且内容一致 %s\n", dest)
	return nil
}

func sameDir(a, b string) (bool, error) {
	fi, err := os.Lstat(b)
	if err != nil || !fi.IsDir() {
		return false, err
	}
	want, err := os.ReadDir(a)
	if err != nil {
		return false, err
	}
	got, err := os.ReadDir(b)
	if err != nil || len(want) != len(got) {
		return false, err
	}
	for i, e := range want {
		if got[i].Name() != e.Name() || !got[i].Type().IsRegular() {
			return false, nil
		}
		x, err := os.ReadFile(filepath.Join(a, e.Name()))
		if err != nil {
			return false, err
		}
		y, err := os.ReadFile(filepath.Join(b, e.Name()))
		if err != nil || !bytes.Equal(x, y) {
			return false, err
		}
	}
	return true, nil
}

// verify 从磁盘回读版本目录：文件集合、摘要、元数据、包内容和程序身份必须全部一致。
// 默认只做静态检查，因为摘要一致不能证明来源可信。execute 仅用于自己构建的产物：
// 全部静态检查通过后，才执行本机平台的程序核对版本报告，没有本机平台的包则报错。
func verify(ctx context.Context, dir string, execute bool, log io.Writer) (Manifest, error) {
	var m Manifest
	entries, err := os.ReadDir(dir)
	if err != nil {
		return m, err
	}
	var manifests, names []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			return m, fmt.Errorf("%s 不是普通文件", e.Name())
		}
		names = append(names, e.Name())
		if strings.HasSuffix(e.Name(), ".json") {
			manifests = append(manifests, e.Name())
		}
	}
	if len(manifests) != 1 {
		return m, errors.New("目录中必须有且只有一个元数据文件")
	}
	raw, err := os.ReadFile(filepath.Join(dir, manifests[0]))
	if err != nil {
		return m, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("元数据：%w", err)
	}
	// 重新编码后必须逐字节相同，重复字段和尾部内容都不接受。
	if canonical, err := m.encode(); err != nil || !bytes.Equal(raw, canonical) {
		return m, errors.New("元数据不是规范格式或含有多余内容")
	}
	match := tagRe.FindStringSubmatch(m.Tag)
	if m.Schema != metadataSchema || match == nil || match[1] != m.Version || len(m.Assets) == 0 || m.Data.Schema < 1 || m.Data.Input < 1 {
		return m, errors.New("元数据的格式、版本或标签不一致")
	}
	want := []string{m.base() + ".json", sumsName}
	var platforms []string
	kinds := packs()
	for i, a := range m.Assets {
		if a.Pack == bundle {
			platforms = append(platforms, a.Platform)
		}
		// 每个平台都要有全部的包，并按固定顺序排列。
		if a.Pack != kinds[i%len(kinds)] || a.Platform != m.Assets[i-i%len(kinds)].Platform || a.Name != m.assetBase(a.Pack, a.Platform)+".tar.gz" ||
			!slices.Equal(slices.Sorted(maps.Keys(a.Programs)), programs(a.Pack)) {
			return m, fmt.Errorf("资产 %s 与程序、版本或平台不一致，或缺少其中一个包", a.Name)
		}
		want = append(want, a.Name)
	}
	if len(m.Assets)%len(kinds) != 0 {
		return m, errors.New("缺少其中一个包")
	}
	if _, err := parsePlatforms(strings.Join(platforms, ",")); err != nil {
		return m, err
	}
	slices.Sort(want)
	slices.Sort(names)
	if !slices.Equal(want, names) {
		return m, fmt.Errorf("文件集合 %v 与元数据 %v 不一致", names, want)
	}
	got, err := os.ReadFile(filepath.Join(dir, sumsName))
	if err != nil {
		return m, err
	}
	if !bytes.Equal(got, sums(m, digest(raw))) {
		return m, errors.New("SHA256SUMS 与元数据不一致")
	}
	tmp, err := os.MkdirTemp("", "outrider-verify-")
	if err != nil {
		return m, err
	}
	defer os.RemoveAll(tmp)
	for _, a := range m.Assets {
		if err := verifyAsset(dir, tmp, m, a); err != nil {
			return m, fmt.Errorf("%s：%w", a.Name, err)
		}
	}
	fmt.Fprintf(log, "静态校验通过 %s（%d 个包）：文件集合、摘要、归档结构、内嵌程序名、提交、平台和 Go 版本一致\n", m.Tag, len(m.Assets))
	host := runtime.GOOS + "/" + runtime.GOARCH
	if execute {
		if !slices.Contains(platforms, host) {
			return m, fmt.Errorf("没有本机平台 %s 的包，无法执行验证", host)
		}
		// 全部程序的包与单独的包含有相同的程序，校验时已经比对，不必再执行一遍。
		for _, name := range programs(bundle) {
			if err := executeAsset(ctx, filepath.Join(tmp, m.assetBase(name, host)+"-"+name), m, name, host); err != nil {
				return m, fmt.Errorf("执行 %s：%w", m.assetBase(name, host), err)
			}
		}
	}
	for _, a := range m.Assets {
		if execute && a.Platform == host {
			fmt.Fprintf(log, "%s：已在本机执行，版本号和共享数据版本与元数据一致\n", a.Name)
		} else {
			fmt.Fprintf(log, "%s：未执行，版本号和共享数据版本仅来自元数据，无法确认\n", a.Name)
		}
	}
	fmt.Fprintln(log, "未确认：发布者身份，以及说明和许可文本是否与该提交一致")
	return m, nil
}

func verifyAsset(dir, tmp string, m Manifest, a Asset) error {
	data, err := os.ReadFile(filepath.Join(dir, a.Name))
	if err != nil {
		return err
	}
	if int64(len(data)) != a.Size || digest(data) != a.SHA256 {
		return errors.New("大小或摘要不匹配")
	}
	files, err := readArchive(m, a.Pack, a.Platform, data)
	if err != nil {
		return err
	}
	for _, name := range programs(a.Pack) {
		if digestOf(files[name]) != a.Programs[name] {
			return fmt.Errorf("%s 的大小或摘要不匹配", name)
		}
		if a.Pack == bundle { // 与单独的包是同一个程序
			i := slices.IndexFunc(m.Assets, func(b Asset) bool { return b.Pack == name && b.Platform == a.Platform })
			if m.Assets[i].Programs[name] != a.Programs[name] {
				return fmt.Errorf("%s 与单独的包不同", name)
			}
			continue
		}
		bin := filepath.Join(tmp, m.assetBase(name, a.Platform)+"-"+name)
		if err := os.WriteFile(bin, files[name], 0o600); err != nil {
			return err
		}
		if err := checkStatic(bin, m, name, a.Platform); err != nil {
			return err
		}
	}
	return nil
}

func executeAsset(ctx context.Context, bin string, m Manifest, name, platform string) error {
	if err := os.Chmod(bin, 0o700); err != nil {
		return err
	}
	return m.runReport(ctx, bin, name, platform)
}

// checkStatic 不执行程序，只核对编译时写入的程序名、提交、工作区状态、工具链和平台。
func checkStatic(bin string, m Manifest, name, platform string) error {
	if err := buildinfo.VerifyComponent(bin, name); err != nil {
		return err
	}
	info, err := debuginfo.ReadFile(bin)
	if err != nil {
		return err
	}
	set := map[string]string{}
	for _, s := range info.Settings {
		set[s.Key] = s.Value
	}
	if info.GoVersion != m.GoVersion || set["vcs.revision"] != m.Commit || set["vcs.modified"] != "false" ||
		set["GOOS"]+"/"+set["GOARCH"] != platform || set["CGO_ENABLED"] != "0" {
		return errors.New("程序内嵌的提交、平台、工具链或工作区状态不匹配")
	}
	return nil
}

// runReport 在空环境中执行 version，核对程序自己报告的身份。共用台账的程序必须报告相同的数据版本，元数据中还没有时由第一个填入。
func (m *Manifest) runReport(ctx context.Context, bin, name, platform string) error {
	if err := checkStatic(bin, *m, name, platform); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	text, err := command(ctx, filepath.Dir(bin), []string{"HOME=" + filepath.Dir(bin), "PATH="}, bin, "version")
	if err != nil {
		return err
	}
	var v struct {
		buildinfo.Info
		DataVersions
	}
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return err
	}
	b, err := os.ReadFile(bin)
	if err != nil {
		return err
	}
	if v.Component != name || v.Version != m.Version || v.Commit != m.Commit || v.Dirty == nil || *v.Dirty ||
		v.Platform != platform || v.BinarySHA256 != digest(b) || tools[name].ledger != (v.Schema > 0 && v.Input > 0) {
		return fmt.Errorf("版本报告与标签 %s 不一致：%s", m.Tag, text)
	}
	if !tools[name].ledger {
		return nil
	}
	if m.Data == (DataVersions{}) {
		m.Data = v.DataVersions
	}
	if m.Data != v.DataVersions {
		return fmt.Errorf("%s 报告的共享数据版本 %+v 与 %+v 不一致", name, v.DataVersions, m.Data)
	}
	return nil
}
