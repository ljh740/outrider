package buildinfo

import (
	"crypto/sha256"
	"fmt"
	"os"
	"runtime/debug"
	"testing"
)

func TestBuildMetadata(t *testing.T) {
	for _, test := range []struct{ mod, dirty, want string }{
		{"v0.4.0", "false", "0.4.0"},
		{"v0.4.1-0.20261230121000-123456abcdef+dirty", "true", "0.4.1-0.20261230121000-123456abcdef+dirty"},
		{"(devel)", "", "dev"},
	} {
		b := &debug.BuildInfo{Main: debug.Module{Version: test.mod}, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "123456abcdef"}, {Key: "vcs.modified", Value: test.dirty}}}
		got := fromBuild(b)
		if got.Version != test.want || got.Commit != "123456abcdef" || (got.Dirty == nil) != (test.dirty == "") || (got.Dirty != nil && *got.Dirty != (test.dirty == "true")) {
			t.Errorf("%s: %+v", test.mod, got)
		}
	}
	if fallback := fromBuild(nil); fallback.Dirty != nil || fallback.Version != "dev" {
		t.Fatal(fallback)
	}
}

func TestFingerprintIsExecutableNotWorkingTree(t *testing.T) {
	t.Chdir(t.TempDir())
	v, err := Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	p, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if v.BinarySHA256 != fmt.Sprintf("%x", sha256.Sum256(b)) || v.Version != Current().Version {
		t.Fatal(v)
	}
}

func TestComponentBuildVersionRequiresCleanGitSource(t *testing.T) {
	old := releaseVersion
	t.Cleanup(func() { releaseVersion = old })
	releaseVersion = "2.1.0"
	for _, component := range []string{"ask-human", "handoff"} {
		b := &debug.BuildInfo{Path: "example/cmd/" + component, Main: debug.Module{Version: "v0.4.0"}, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abcdef"}, {Key: "vcs.modified", Value: "false"}}}
		if got := fromBuild(b); got.Version != "2.1.0" || got.Component != component {
			t.Fatal(got)
		}
		b.Settings[1].Value = "true"
		if got := fromBuild(b); got.Version == "2.1.0" {
			t.Fatal(got)
		}
		b.Settings = nil
		if got := fromBuild(b); got.Version == "2.1.0" {
			t.Fatal(got)
		}
	}
}
