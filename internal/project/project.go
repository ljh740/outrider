// Package project 把工作目录解析为稳定的项目归属。
package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/hcrun"
)

// Project 是由 Git common dir 决定的项目身份。
type Project struct {
	ID           string `json:"project_id"`
	Name         string `json:"name"`
	GitCommonDir string `json:"git_common_dir"`
}

// IDFor 由 canonical git common dir 生成稳定的 project_id。
func IDFor(commonDir string) string {
	sum := sha256.Sum256([]byte(commonDir))
	return "p" + hex.EncodeToString(sum[:])[:20]
}

// Resolve 用 git 解析 dir 所属仓库；linked worktree 与主仓共用 common dir，
// 不同 clone 各自独立。非 Git 目录返回 not_git_repo，不按目录名猜测。
func Resolve(ctx context.Context, runner hcrun.Runner, dir string) (Project, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Project{}, apperr.New(apperr.ExitProject, "project_unresolved", "cannot resolve directory: %v", err)
	}
	res, err := runner.Run(ctx, "git", []string{"-C", abs, "rev-parse", "--path-format=absolute", "--git-common-dir"}, nil)
	if err != nil {
		return Project{}, apperr.New(apperr.ExitProject, "git_unavailable", "cannot run git: %v", err)
	}
	if res.Code != 0 {
		return mapped(abs)
	}
	common := strings.TrimRight(string(res.Stdout), "\r\n")
	if common == "" {
		return Project{}, apperr.New(apperr.ExitProject, "project_unresolved", "git returned an empty common dir")
	}
	real, err := filepath.EvalSymlinks(common)
	if err != nil {
		return Project{}, apperr.New(apperr.ExitProject, "project_unresolved", "cannot resolve git common dir: %v", err)
	}
	return Project{ID: IDFor(real), Name: displayName(real), GitCommonDir: real}, nil
}

func displayName(common string) string {
	base := filepath.Base(common)
	if base == ".git" {
		return filepath.Base(filepath.Dir(common))
	}
	return strings.TrimSuffix(base, ".git")
}

// 本机显式映射只在非 Git 目录生效，独立锚点沿用原有项目 ID。
func mapped(dir string) (Project, error) {
	bad := func() (Project, error) {
		return Project{}, apperr.New(apperr.ExitProject, "not_git_repo", "%s has no valid handoff mapping; check non-git.json or pass --project", dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return bad()
	}
	data, err := os.ReadFile(filepath.Join(home, ".config/outrider/non-git.json"))
	var entries map[string]string
	if err != nil || json.Unmarshal(data, &entries) != nil {
		return bad()
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return bad()
	}
	best := ""
	used := map[string]bool{}
	for root, key := range entries {
		if !filepath.IsAbs(root) || root == "/" || filepath.Clean(root) != root || key == "" || key == "." || key == ".." || filepath.Base(key) != key || used[key] {
			return bad()
		}
		used[key] = true
		if (real == root || strings.HasPrefix(real, root+"/")) && len(root) > len(best) {
			best = root
		}
	}
	if best == "" {
		return bad()
	}
	// 遇到损坏或被 Git 拒绝的子仓库，不能误归属到外层台账。
	for path := real; ; path = filepath.Dir(path) {
		if _, err := os.Lstat(filepath.Join(path, ".git")); !os.IsNotExist(err) {
			return bad()
		}
		if path == best {
			break
		}
	}
	common := filepath.Join(home, ".local/state/herdr-handoff/anchors", entries[best], ".git")
	resolved, err := filepath.EvalSymlinks(common)
	if err != nil || resolved != common {
		return bad()
	}
	if st, err := os.Stat(filepath.Join(common, "HEAD")); err != nil || !st.Mode().IsRegular() {
		return bad()
	}
	return Project{ID: IDFor(common), Name: displayName(common), GitCommonDir: common}, nil
}
