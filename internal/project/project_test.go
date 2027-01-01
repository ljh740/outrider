package project

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/hcrun"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// MakeRepo 在含空格的目录中建立带一次提交的仓库。
func makeRepo(t *testing.T) (root, repo string) {
	root = t.TempDir()
	repo = filepath.Join(root, "my repo $(x)")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "init")
	return
}

func TestWorktreeSharesCloneSplits(t *testing.T) {
	ctx := context.Background()
	r := hcrun.Exec{}
	root, repo := makeRepo(t)
	wt := filepath.Join(root, "wt dir")
	git(t, repo, "worktree", "add", "-q", "-b", "wt-branch", wt)
	clone := filepath.Join(root, "clone")
	git(t, root, "clone", "-q", repo, clone)
	sub := filepath.Join(repo, "sub")
	os.MkdirAll(sub, 0o755)

	main, err := Resolve(ctx, r, repo)
	if err != nil {
		t.Fatal(err)
	}
	if main.Name != "my repo $(x)" {
		t.Fatalf("name %q", main.Name)
	}
	for _, d := range []string{wt, sub} {
		p, err := Resolve(ctx, r, d)
		if err != nil || p.ID != main.ID {
			t.Fatalf("%s: %+v %v (want %s)", d, p, err, main.ID)
		}
	}
	c, err := Resolve(ctx, r, clone)
	if err != nil || c.ID == main.ID {
		t.Fatalf("clone must have its own project: %+v %v", c, err)
	}
	// 通过符号链接进入同一仓库，仍是同一项目
	link := filepath.Join(root, "link")
	os.Symlink(repo, link)
	if p, err := Resolve(ctx, r, link); err != nil || p.ID != main.ID {
		t.Fatalf("symlink: %+v %v", p, err)
	}
}

func TestNonGitFails(t *testing.T) {
	_, err := Resolve(context.Background(), hcrun.Exec{}, t.TempDir())
	if apperr.From(err).Code != "not_git_repo" || apperr.From(err).Exit != apperr.ExitProject {
		t.Fatal(err)
	}
}
