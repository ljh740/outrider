package project

import (
	"context"
	"encoding/json"
	"github.com/ljh740/outrider/internal/hcrun"
	"os"
	"path/filepath"
	"testing"
)

func TestNonGitMapping(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	cfg := filepath.Join(home, ".config/outrider")
	root := filepath.Join(home, "my project")
	sub := filepath.Join(root, "sub")
	anchor := filepath.Join(home, ".local/state/herdr-handoff/anchors/test")
	for _, p := range []string{cfg, sub, anchor} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	git(t, anchor, "init", "-q")
	data, _ := json.Marshal(map[string]string{root: "test"})
	if err := os.WriteFile(filepath.Join(cfg, "non-git.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	resolve := func(p string) (Project, error) { return Resolve(context.Background(), hcrun.Exec{}, p) }
	a, err := resolve(anchor)
	if err != nil {
		t.Fatal(err)
	}
	b, err := resolve(sub)
	if err != nil || a.ID != b.ID {
		t.Fatal(b, err)
	}
	if _, err := resolve(home); err == nil {
		t.Fatal("unmapped parent accepted")
	}
	git(t, sub, "init", "-q")
	if c, err := resolve(sub); err != nil || a.ID == c.ID {
		t.Fatal(c, err)
	}
}
