package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

// 真实程序从创建到关闭的完整过程。路径和内容都含有空格与 shell 字符。
func TestWholeExchange(t *testing.T) {
	bin := buildHandoff(t)
	root := t.TempDir()
	state, repo, home := root+"/state $(x) ;#", root+"/repo 'q'", root+"/home"
	for _, d := range []string{repo, home} {
		check(t, os.MkdirAll(d, 0o700))
	}
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	type obj = map[string]any
	h := func(code int, input obj, args ...string) obj {
		t.Helper()
		if args[0] != "--on" { // 访问其他机器时不能指定本机的状态目录
			args = append([]string{"--state-dir", state}, args...)
		}
		c := exec.Command(bin, args...)
		c.Dir, c.Env = repo, []string{"HOME=" + home, "PATH=/usr/bin:/bin", "GORACE=atexit_sleep_ms=0"}
		if input != nil {
			input["schema"] = 1
			data, err := json.Marshal(input)
			check(t, err)
			c.Stdin = strings.NewReader(string(data))
			c.Args = append(c.Args, "--input-file", "-")
		}
		out, _ := c.Output()
		var v obj
		if err := json.Unmarshal(out, &v); err != nil || c.ProcessState.ExitCode() != code {
			t.Error(args, c.ProcessState, string(out))
		}
		return v
	}
	is := func(v any, want any, path ...any) {
		t.Helper()
		for _, k := range path {
			switch k := k.(type) {
			case string:
				m, _ := v.(obj)
				v = m[k]
			case int:
				l, _ := v.([]any)
				if k >= len(l) {
					t.Fatal(path, v)
				}
				v = l[k]
			}
		}
		if !reflect.DeepEqual(v, want) {
			t.Fatal(path, v, want)
		}
	}
	const text = "x; $(rm -rf /) `id`"
	create := obj{"task_id": "T1", "event_id": "c1", "kind": "handoff", "title": "smoke", "request": text, "recipient": obj{"id": "manual:bob"}, "source_kind": "manual"}
	is(h(0, maps.Clone(create), "create", "--actor", "alice"), "queued", "receipt", "status")
	is(h(0, nil, "show", "T1"), text, "task", "request")
	is(h(0, maps.Clone(create), "create", "--actor", "alice"), true, "receipt", "duplicate")

	var all sync.WaitGroup
	for i := range 24 {
		all.Go(func() {
			h(0, obj{"kind": "note", "event_id": fmt.Sprint("n", i), "body": fmt.Sprint(i)}, "append", "T1", "--actor", []string{"alice", "bob"}[i%2])
		})
	}
	all.Wait()
	shown := h(0, nil, "show", "T1")
	is(shown, 25.0, "task", "last_sequence")
	is(len(shown["task"].(obj)["events"].([]any)), 25)

	h(5, obj{"kind": "close"}, "append", "T1", "--actor", "bob")
	h(5, obj{"kind": "started"}, "append", "T1", "--actor", "mallory")
	h(2, obj{"kind": "started", "bogus": 1}, "append", "T1", "--actor", "bob")
	is(h(0, nil, "show", "T1"), shown["task"], "task")

	is(h(0, obj{"kind": "result", "body": "done", "evidence": []string{"go test ./..."}}, "append", "T1", "--actor", "bob"), true, "receipt", "needs_review")
	is(h(0, nil, "outbox", "--actor", "alice", "--open"), "manual:bob", "tasks", 0, "latest_result", "actor", "id")
	is(h(0, obj{"kind": "close"}, "append", "T1", "--actor", "alice"), "done", "receipt", "status")

	h(6, nil, "identity") // 不在 Herdr 终端中
	project := h(0, nil, "project", "list")["projects"].([]any)[0].(obj)["project_id"].(string)
	before, err := os.ReadDir(state)
	check(t, err)
	h(8, nil, "--on", "no-such-machine", "--project", project, "list")
	after, err := os.ReadDir(state)
	check(t, err)
	name := func(e os.DirEntry) string { return e.Name() }
	if !slices.EqualFunc(before, after, func(a, b os.DirEntry) bool { return name(a) == name(b) }) {
		t.Fatal(before, after)
	}
	// 指定了状态目录，不能再写默认位置。
	left, _ := filepath.Glob(home + "/.local/state/herdr-handoff")
	if len(left) != 0 {
		t.Fatal(left)
	}
}
