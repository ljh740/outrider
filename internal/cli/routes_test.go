package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ljh740/outrider/internal/route"
)

func (w *world) config(name string, v any) {
	w.t.Helper()
	dir := filepath.Join(w.root, ".config", "outrider")
	if err := os.MkdirAll(dir, 0700); err != nil {
		w.t.Fatal(err)
	}
	data, err := json.Marshal(v)
	if err != nil {
		w.t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, name+".json"), data, 0600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) here(args ...string) result { return w.run(w.laptop, w.laptopEnv, w.repo, "", args...) }

func (w *world) homeProject() string {
	w.t.Helper()
	r := w.run(w.home, w.homeEnv, w.repo, "", "project", "resolve")
	id, _ := get(r.out, "project", "project_id").(string)
	if id == "" {
		w.t.Fatal(r.raw)
	}
	return id
}

func TestManagedRoutePermissionAndReuse(t *testing.T) {
	w := newWorld(t)
	id := w.homeProject()
	w.config("routes", map[string]any{"schema": 1, "routes": map[string]route.Target{"lab-route": {CoreID: homeID, SSHHost: "lab-host", Projects: []string{id}}}})
	if r := w.here("capabilities", "--via", "lab-route", "--require", "handoff"); r.code != 0 {
		t.Fatal(r.raw)
	}
	if r := w.here("list", "--via", "lab-route", "--project", id); r.code != 0 || r.out["project_id"] != id {
		t.Fatal(r.raw)
	}
	count := len(w.execArgs)
	for _, args := range [][]string{
		{"show", "T1", "--via", "lab-route", "--project", "pOther"},
		{"append", "T1", "--via", "lab-route"},
		{"capabilities", "--via", "lab-route", "--on", "home"},
		{"routes", "recover", homeID, "--on", "home"},
		{"list", "--via", "missing", "--project", id},
		{"create", "--via", "lab-route", "--project", id},
		{"version", "--via", "lab-route", "--remote-bin", "custom"},
	} {
		if r := w.here(args...); r.code == 0 {
			t.Fatal(args, r.raw)
		}
	}
	if count != len(w.execArgs) {
		t.Fatal("invalid request dialed peer")
	}
	if r := w.here("routes", "recover", homeID); r.code != 0 || r.out["state"] != "unmanaged" {
		t.Fatal(r.raw)
	}
	delete(w.laptopEnv, "HC_TERMINAL_ID")
	if r := w.here("version", "--via", "lab-route"); r.code != 6 {
		t.Fatal(r.raw)
	}
}

func TestBadConfigurationCannotEnableAnything(t *testing.T) {
	w := newWorld(t)
	w.config("routes", map[string]any{"schema": 1, "routes": map[string]any{}, "shell": "something"})
	if r := w.here("version", "--via", "lab-route"); r.code != 2 {
		t.Fatal(r.raw)
	}
	// 键名只按原样匹配，大小写不同的键按不认识处理，不能改变授信的对象。
	route := func(extra ...string) map[string]any {
		r := map[string]any{"core_id": homeID, "ssh_host": "home-host", "projects": []string{}}
		for _, k := range extra {
			r[k] = "other"
		}
		return r
	}
	for _, cfg := range []map[string]any{
		{"schema": 1, "routes": map[string]any{"lab-route": route("SSH_HOST")}},
		{"schema": 1, "routes": map[string]any{"lab-route": route("Core_ID")}},
		{"schema": 1, "routes": map[string]any{"lab-route": route("Projects")}},
		{"schema": 1, "routes": map[string]any{"lab-route": route()}, "Routes": map[string]any{}},
		{"SCHEMA": 1, "routes": map[string]any{"lab-route": route()}},
	} {
		w.config("routes", cfg)
		if r := w.here("version", "--via", "lab-route"); r.code != 2 {
			t.Fatal(cfg, r.raw)
		}
	}
	if err := os.Chmod(filepath.Join(w.root, ".config", "outrider", "routes.json"), 0666); err != nil {
		t.Fatal(err)
	}
	if r := w.here("version", "--via", "lab-route"); r.code != 5 {
		t.Fatal(r.raw)
	}
	if len(w.execArgs) != 0 {
		t.Fatal("配置无效时仍访问了对方")
	}
}
