package mods

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/testkit"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func at(hour int) string { return fmt.Sprintf("2026-11-20T%02d:00:00Z", hour) }

func lines(rows ...any) string {
	var out strings.Builder
	for _, r := range rows {
		data, err := json.Marshal(r)
		if err != nil {
			panic(err)
		}
		out.Write(append(data, '\n'))
	}
	return out.String()
}

type row = map[string]any

func said(role string, hour int) row {
	return row{"type": role, "message": row{"role": role, "content": "谈话内容"}, "timestamp": at(hour)}
}

func TestLastActivity(t *testing.T) {
	meta := said("user", 9)
	meta["isMeta"] = true
	codex := row{"type": "response_item", "payload": row{}, "timestamp": at(1)}
	long := strings.Repeat("x", 140000)
	for name, c := range map[string]struct {
		app, text string
		want      int // 0 表示没有
	}{
		"忽略说明和没写完的行":  {appClaude, lines(said("assistant", 1), meta) + `{"broken`, 1},
		"取最后一条":       {appClaude, lines(said("user", 1), said("assistant", 2), row{"type": "progress"}), 2},
		"没有换行的最后一行":   {appClaude, lines(said("user", 1)) + strings.TrimSpace(lines(said("user", 3))), 3},
		"时间无法识别时看前一条": {appClaude, lines(said("user", 1), row{"type": "user", "message": row{"role": "user"}, "timestamp": "昨天"}), 1},
		"不是对话的角色":     {appClaude, lines(row{"type": "user", "message": row{"role": "system"}, "timestamp": at(1)}, row{"type": "user", "message": "x", "timestamp": at(1)}), 0},
		"跨越多块":        {appCodex, lines(codex, row{"type": "event_msg", "payload": row{"text": long}, "timestamp": at(2)}), 1},
		"很长的对话":       {appCodex, lines(row{"type": "response_item", "payload": row{"text": long}, "timestamp": at(4)}, row{"type": "x"}), 4},
		"块边界正好是换行":    {appCodex, lines(codex) + strings.Repeat("\n", 1<<16), 1},
		"Codex 其他字段":  {appCodex, lines(row{"type": "response_item", "payload": row{}, "message": "x", "timestamp": at(5)}), 5},
		"Codex 没有内容":  {appCodex, lines(row{"type": "response_item", "timestamp": at(5)}), 0},
		"没有对话":        {appClaude, lines(row{}, row{"type": "progress"}, 1, nil), 0},
		"空文件":         {appClaude, "", 0},
	} {
		file := filepath.Join(t.TempDir(), "session.jsonl")
		must(t, os.WriteFile(file, []byte(c.text), 0o600))
		got, err := lastActivity(file, c.app)
		want := time.Time{}
		if c.want > 0 {
			want = time.Date(2026, 11, 20, c.want, 0, 0, 0, time.UTC)
		}
		if err != nil || !got.Equal(want) {
			t.Error(name, got, err)
		}
	}
}

// 用替身 hc 走完整个过程。Codex 的会话由进程打开的文件确定，Claude 的由进程号对应的记录确定。
func TestActivity(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", home+"/custom")
	t.Setenv("PATH", home+"/bin:/usr/bin:/bin:/usr/sbin")
	put := func(path, text string, mode os.FileMode) {
		t.Helper()
		must(t, os.MkdirAll(filepath.Dir(home+path), 0o755))
		must(t, os.WriteFile(home+path, []byte(text), mode))
	}
	put("/bin/hc", "#!/bin/sh\ncat \"$HOME/$2.json\" || exit 3\n", 0o755)
	terminal := func(name, app string, pid int) {
		v := row{"status": row{"app": app}, "foreground": row{"pid": pid}}
		must(t, testkit.Herdr("hc get", v))
		put("/"+name+".json", lines(v), 0o600)
	}
	pid := os.Getpid()
	rollout, err := os.Create(home + "/rollout-1.jsonl")
	must(t, err)
	defer rollout.Close()
	_, err = rollout.WriteString(lines(row{"type": "response_item", "payload": row{"text": "谈话内容"}, "timestamp": at(1)}))
	must(t, err)
	terminal("t1", appCodex, pid)
	// 两个位置都有这个进程的记录时取较晚的。另一个进程号的记录不算。
	put(fmt.Sprintf("/.claude/sessions/%d.json", pid), lines(row{"pid": pid, "sessionId": "s-1"}), 0o600)
	put(fmt.Sprintf("/custom/sessions/%d.json", pid), lines(row{"pid": pid, "sessionId": "s-2"}), 0o600)
	put(fmt.Sprintf("/.config/claude/sessions/%d.json", pid), lines(row{"pid": 1, "sessionId": "s-3"}), 0o600)
	put("/.claude/projects/a/s-1.jsonl", lines(said("user", 2)), 0o600)
	put("/custom/projects/b/s-2.jsonl", lines(said("user", 3)), 0o600)
	put("/.config/claude/projects/b/s-3.jsonl", lines(said("user", 9)), 0o600)
	terminal("t2", appClaude, pid)
	terminal("t3", "other", pid)
	terminal("t4", appCodex, 0)
	put("/t5.json", "not json", 0o600)

	rows, err := activity(t.Context(), []string{"t1", "t2", "t3", "t4", "t5", "t6"})
	must(t, err)
	text, err := json.Marshal(rows)
	must(t, err)
	if strings.Contains(string(text), "谈话内容") {
		t.Fatal(string(text))
	}
	base := float64(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC).Unix())
	for i, want := range []any{base + 3600, base + 3*3600, textNoRecord, textNoPID, textHCOutput, "hc get 没有成功"} {
		r := rows[i]
		if when, ok := want.(float64); ok {
			if r.Timestamp == nil || *r.Timestamp != when || r.Reason != nil {
				t.Error(string(text), want)
			}
		} else if r.Timestamp != nil || r.Reason == nil || !strings.HasPrefix(*r.Reason, want.(string)) {
			t.Error(string(text), want)
		}
	}
	for _, bad := range [][]string{nil, {"lab/t1"}, {"t1", "--x"}, {"t1;id"}} {
		if _, err := activity(t.Context(), bad); err == nil {
			t.Error("应当拒绝", bad)
		}
	}
}

// 进程打开的其他文件、连接和已删除的文件不会出错，也不会被当作会话。
func TestOpenFilesOfAnotherProcess(t *testing.T) {
	file := filepath.Join(t.TempDir(), "rollout-x.jsonl")
	must(t, os.WriteFile(file, nil, 0o600))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer l.Close()
	c := exec.Command("/bin/sh", "-c", `exec 7<"$1"; echo; read -r _`, "sh", file) // 之后不再 exec：Linux 上换程序的瞬间读不到 /proc/<pid>/fd
	in, err := c.StdinPipe()
	must(t, err)
	out, err := c.StdoutPipe()
	must(t, err)
	must(t, c.Start())
	defer c.Wait()
	defer in.Close()
	_, err = out.Read(make([]byte, 1)) // 已经打开
	must(t, err)
	got, err := transcripts(t.Context(), c.Process.Pid, appCodex)
	if err != nil || len(got) != 1 || filepath.Base(got[0]) != "rollout-x.jsonl" {
		t.Fatal(got, err)
	}
}
