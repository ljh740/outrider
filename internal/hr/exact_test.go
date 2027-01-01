package hr

import (
	"reflect"
	"testing"
)

func TestFieldNamesMatchExactly(t *testing.T) {
	r, err := parseRegistry([]byte(`{
		"roles": {"old": {}}, "Clients": {"claude": "/wrong"},
		"roles": {"writer": {"kind": "claude", "Kind": "codex", "argv": ["claude"], "ARGV": ["codex"]}, "Writer": {"kind": "codex"}},
		"Roles": {"writer": {"kind": "codex"}},
		"projects": [{"root": "/a", "Root": "/b", "Roles": {"x": {}}}], "PROJECTS": []}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := newRole(r.Roles.by["writer"]); got.Kind != "claude" || !reflect.DeepEqual(got.Argv, []string{"claude"}) {
		t.Error(got)
	}
	if !reflect.DeepEqual(r.Roles.names, []string{"writer", "Writer"}) || r.Clients != nil || len(r.Projects) != 1 || r.Projects[0].Root != "/a" || r.Projects[0].Roles.names != nil {
		t.Error(r.Roles.names, r.Clients, r.Projects)
	}
	for _, bad := range []string{`[]`, `{"roles": []}`, `{"projects": {}}`, `{"projects": [1]}`, `{"roles": {}`, `null`} {
		if _, err := parseRegistry([]byte(bad)); err == nil {
			t.Error("应当报错", bad)
		}
	}
}
