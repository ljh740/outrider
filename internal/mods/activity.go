// 会话活动的判定沿用 herdr-agent-recency 的语义（MIT，Copyright (c) 2026 Ugur Tarlig，
// 见 LICENSE-herdr-agent-recency）。其余部分为 outrider contributors 编写。

package mods

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/txn"
)

// activityRow 是一个终端中最后一次对话的时间。没有时间时 Reason 说明原因。不含对话正文。
type activityRow struct {
	Terminal  string   `json:"terminal"`
	Timestamp *float64 `json:"timestamp"` // Unix 时间，单位为秒
	Reason    *string  `json:"reason"`
}

var localTerminal = regexp.MustCompile(`^t[a-zA-Z0-9]+$`)

func activity(ctx context.Context, terminals []string) ([]activityRow, error) {
	if len(terminals) == 0 {
		return nil, txn.Problem(textNoTerminals)
	}
	for _, t := range terminals {
		if !localTerminal.MatchString(t) {
			return nil, txn.Problemf(textTerminal, t)
		}
	}
	rows := make([]activityRow, 0, len(terminals))
	for _, t := range terminals {
		at, err := lastTalk(ctx, t)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		row := activityRow{Terminal: t}
		if err != nil {
			why := err.Error()
			row.Reason = &why
		} else {
			seconds := float64(at.UnixMicro()) / 1e6
			row.Timestamp = &seconds
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// command 执行只读命令，返回标准输出。
func command(ctx context.Context, name string, args ...string) ([]byte, error) {
	res, err := hcrun.Exec{Timeout: 8 * time.Second}.Run(ctx, name, args, nil)
	if err != nil {
		return nil, err
	}
	if res.Code != 0 {
		why := strings.TrimSpace(string(res.Stderr))
		if why == "" {
			why = fmt.Sprint(filepath.Base(name), " ", res.Code)
		}
		return res.Stdout, errors.New(why)
	}
	return res.Stdout, nil
}

func lastTalk(ctx context.Context, terminal string) (last time.Time, err error) {
	// 远端执行命令时 PATH 可能不完整。
	hc, err := exec.LookPath("hc")
	if err != nil {
		hc = txn.Expand("~/.local/bin/hc")
	}
	out, err := command(ctx, hc, "get", terminal, "--json")
	if err != nil {
		return last, txn.Problemf(textHCFailed, err)
	}
	var now struct {
		Status     struct{ App string }
		Foreground struct{ PID int }
	}
	if json.Unmarshal(out, &now) != nil {
		return last, txn.Problem(textHCOutput)
	}
	if now.Foreground.PID <= 0 {
		return last, txn.Problem(textNoPID)
	}
	files, err := transcripts(ctx, now.Foreground.PID, now.Status.App)
	if err != nil {
		return last, err
	}
	for _, f := range files {
		at, err := lastActivity(f, now.Status.App)
		if err != nil {
			return last, err
		}
		if at.After(last) {
			last = at
		}
	}
	if last.IsZero() {
		return last, txn.Problem(textNoRecord)
	}
	return last, nil
}

const (
	appClaude = "claude-code"
	appCodex  = "codex"
)

var sessionID = regexp.MustCompile(`^[a-zA-Z0-9-]+$`)

// transcripts 找出进程的对话记录。绝不以工作目录或“最新会话”猜测归属。
func transcripts(ctx context.Context, pid int, app string) (out []string, err error) {
	switch app {
	case appClaude:
		roots := []string{"~/.claude", "~/.config/claude"}
		if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
			roots = append(roots, dir)
		}
		for _, root := range roots {
			root = txn.Expand(root)
			data, err := os.ReadFile(filepath.Join(root, "sessions", fmt.Sprint(pid, ".json")))
			var s struct {
				PID       int    `json:"pid"`
				SessionID string `json:"sessionId"`
			}
			if err != nil || json.Unmarshal(data, &s) != nil || s.PID != pid || !sessionID.MatchString(s.SessionID) {
				continue
			}
			projects, _ := os.ReadDir(filepath.Join(root, "projects"))
			for _, p := range projects {
				if file := filepath.Join(root, "projects", p.Name(), s.SessionID+".jsonl"); regular(file) {
					out = append(out, file)
				}
			}
		}
	case appCodex:
		// 用进程实际打开的文件定位。
		names, err := openFiles(ctx, pid)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			if base := filepath.Base(name); strings.HasPrefix(base, "rollout-") && strings.HasSuffix(base, ".jsonl") && regular(name) {
				out = append(out, name)
			}
		}
	}
	return out, nil
}

func regular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func openFiles(ctx context.Context, pid int) (out []string, err error) {
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	if list, err := os.ReadDir(dir); err == nil {
		for _, fd := range list {
			if name, err := os.Readlink(filepath.Join(dir, fd.Name())); err == nil { // 可能在枚举期间关闭
				out = append(out, name)
			}
		}
		return out, nil
	}
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		lsof = "/usr/sbin/lsof"
	}
	text, err := command(ctx, lsof, "-a", "-p", fmt.Sprint(pid), "-Fn")
	if err != nil {
		return nil, txn.Problemf(textLsofFailed, err)
	}
	for line := range strings.Lines(string(text)) {
		if name, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "n"); ok {
			out = append(out, name)
		}
	}
	return out, nil
}

// lastActivity 从尾部逐块扫描，避免载入整个对话。忽略写入中的不完整行。没有时返回零值。
func lastActivity(file, app string) (time.Time, error) {
	f, err := os.Open(file)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	pos, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return time.Time{}, err
	}
	// parts 是还没有遇到行首的一行，由后到前排列。逐块拼接会让很长的行反复复制。
	var parts [][]byte
	for pos > 0 {
		chunk := make([]byte, min(pos, 1<<16))
		pos -= int64(len(chunk))
		if _, err := f.ReadAt(chunk, pos); err != nil {
			return time.Time{}, err
		}
		for {
			i := bytes.LastIndexByte(chunk, '\n')
			if i < 0 {
				break
			}
			if at, ok := talk(join(chunk[i+1:], parts), app); ok {
				return at, nil
			}
			chunk, parts = chunk[:i], nil
		}
		parts = append(parts, chunk)
	}
	at, _ := talk(join(nil, parts), app)
	return at, nil
}

func join(head []byte, parts [][]byte) []byte {
	out := bytes.Clone(head)
	for i := len(parts) - 1; i >= 0; i-- {
		out = append(out, parts[i]...)
	}
	return out
}

// talk 报告这一行是不是对话，以及它的时间。
func talk(line []byte, app string) (time.Time, bool) {
	var row struct {
		Type      string          `json:"type"`
		IsMeta    any             `json:"isMeta"`
		Timestamp string          `json:"timestamp"`
		Payload   json.RawMessage `json:"payload"`
		Message   json.RawMessage `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		return time.Time{}, false
	}
	said := func(role string) bool { return role == "user" || role == "assistant" }
	ok := row.Type == "response_item" && bytes.HasPrefix(row.Payload, []byte("{"))
	if app != appCodex {
		var message struct {
			Role string `json:"role"`
		}
		ok = said(row.Type) && (row.IsMeta == nil || row.IsMeta == false) && json.Unmarshal(row.Message, &message) == nil && said(message.Role)
	}
	if !ok {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, row.Timestamp)
	return at, err == nil
}
