package hr

import (
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/ljh740/outrider/internal/proc"
)

// 判断显示为忙碌的会话是否其实能接收消息。证据不足时一律保持 busy。
//
//	Claude  主轮已结束、只剩后台命令时，状态文字固定为“1 shell still running”一类，此时可以接新任务。
//	Codex   前台运行 hc wait 或 handoff wait 时占用整个轮次，只适合投递协调消息。

// 整串匹配 Claude Code 自己的文字。含子 agent 等其他内容，或以后文字改变时都不匹配。
var backgroundText = regexp.MustCompile(`^([1-9][0-9]*) (shell|monitor)(s?)(?:, ([1-9][0-9]*) (shell|monitor)(s?))? still running$`)

func refine(out *outcome, kind string) {
	agents, listed := out.pane.SubAgents.([]any)
	if kind == "claude" && listed && len(agents) == 0 {
		if n := background(text(out.live.Status, "msg")); n > 0 {
			out.Status, out.Background = "ready", n
		}
	}
	if kind == "codex" && HoldsWait(out.live.Foreground.PID) {
		out.Status, out.Next = "waiting", textWaitingNext
	}
}

// background 在状态文字表明只剩后台命令时返回数量，否则为 0。并列时两类必须不同，单复数也要正确。
func background(msg string) int {
	m := backgroundText.FindStringSubmatch(msg)
	if m == nil || m[2] == m[5] {
		return 0
	}
	total := 0
	for _, item := range [][]string{m[1:4], m[4:7]} {
		if item[0] == "" {
			continue
		}
		n, err := strconv.Atoi(item[0])
		if err != nil || (n == 1) != (item[2] == "") {
			return 0
		}
		total += n
	}
	return total
}

// HoldsWait 报告客户端进程之下是否有正在运行的 hc wait 或 handoff wait。
func HoldsWait(client int) bool {
	all, err := proc.List()
	if client <= 1 || err != nil {
		return false
	}
	parents := map[int]int{}
	for _, p := range all {
		parents[p.PID] = p.Parent
	}
	for _, p := range all {
		if p.Name != "hc" && p.Name != "handoff" {
			continue
		}
		if args := proc.Args(p.PID); len(args) < 2 || filepath.Base(args[0]) != p.Name || args[1] != "wait" {
			continue
		}
		for pid, n := p.PID, 0; n < 64 && pid > 1; n++ {
			if pid = parents[pid]; pid == client {
				return true
			}
		}
	}
	return false
}
