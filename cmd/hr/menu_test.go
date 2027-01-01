package main

import (
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/ljh740/outrider/internal/testkit"
)

// hr setup 的菜单，在真实伪终端中操作。
const (
	up, down, esc, enter, ctrlC = "\x1b[A", "\x1b[B", "\x1b", "\r", "\x03"
	leave                       = "\x1b[?1049l"
)

// menu 是正在运行的菜单。rows 是最近一次完整绘制的画面，focus 是反显的部分。
type menu struct {
	*setups
	*testkit.TTY
	height int
	rows   []string
	focus  string
	frames int // 已经完整绘制的次数
	from   int // 尺寸改变之前的输出不再解析
}

func (s *setups) open(cols, rows int, env ...string) *menu {
	s.t.Helper()
	return s.openProgram(s.bin+"/hr", cols, rows, env...)
}

func (s *setups) openProgram(program string, cols, rows int, env ...string) *menu {
	s.t.Helper()
	all := append(append(slices.Clip(s.env), "TERM=xterm-256color"), env...)
	return &menu{setups: s, TTY: testkit.OpenTTY(s.t, cols, rows, s.home, all, program, "setup"), height: rows}
}

var drawn = regexp.MustCompile(`(?s)\x1b\[(\d+);1H\x1b\[2K\x1b\[([\d;]*)m(.*?)\x1b\[0m`)

// look 读取当前画面。没有画完的一帧不算。
func (m *menu) look() {
	var last []string
	n := 0
	for _, part := range strings.Split(m.Output()[m.from:], "\x1b[1;1H")[1:] {
		if i := strings.Index(part, fmt.Sprintf("\x1b[%d;1H", m.height)); m.height == 1 || i >= 0 && strings.Contains(part[i:], "\x1b[0m") {
			n++
			last = drawn.FindStringSubmatch("\x1b[1;1H" + part)
			if last != nil {
				last = []string{"\x1b[1;1H" + part}
			}
		}
	}
	m.frames = n
	if last == nil {
		return
	}
	m.rows, m.focus = nil, ""
	for _, row := range drawn.FindAllStringSubmatch(last[0], -1) {
		m.rows = append(m.rows, row[3])
		if row[2] == "7" {
			m.focus += strings.TrimSpace(row[3]) + " "
		}
	}
}

func (m *menu) screen() string { m.look(); return strings.Join(m.rows, "\n") }

// see 等画面中出现这段文字。
func (m *menu) see(text string) {
	m.t.Helper()
	defer func() {
		if m.t.Failed() {
			m.t.Logf("画面：\n%s", strings.TrimSpace(regexp.MustCompile(`\n\s*\n`).ReplaceAllString(m.screen(), "\n")))
		}
	}()
	m.Until(fmt.Sprintf("%q", text), func() bool { return strings.Contains(m.screen(), text) })
}

func (m *menu) shows(texts ...string) {
	m.t.Helper()
	for _, text := range texts {
		contains(m.t, m.screen(), text)
	}
}

// press 按一个键并等待重绘。
func (m *menu) press(keys string) {
	m.t.Helper()
	m.look()
	before := m.frames
	m.Send(keys)
	m.Until("重绘", func() bool { m.look(); return m.frames > before })
}

// move 把光标移到含有 label 的选项上。
func (m *menu) move(label string) {
	m.t.Helper()
	for _, key := range []string{down, up} {
		for range 40 {
			if m.look(); strings.Contains(m.focus, label) {
				return
			}
			m.press(key)
		}
	}
	m.t.Fatalf("找不到 %q：\n%s", label, m.screen())
}

func (m *menu) pick(label string) { m.t.Helper(); m.move(label); m.Send(enter) }

// resize 改变窗口，此后只看按新尺寸绘制的画面。
func (m *menu) resize(cols, rows int) {
	m.t.Helper()
	m.from, m.height, m.rows, m.frames = len(m.Output()), rows, nil, 0
	m.Resize(cols, rows)
}

// done 按键后等它正常退出，返回离开全屏之后仍留在屏幕上的内容。
func (m *menu) done(keys string) string {
	m.t.Helper()
	m.Send(keys)
	out := m.Finish(0)
	return out[max(0, strings.LastIndex(out, leave)):]
}

func TestFirstTimeUserReachesTheEnd(t *testing.T) {
	s := newSetup(t)
	for _, name := range []string{"hc", "herdr-app", "hv"} {
		s.script(name, "exit 0")
	}
	s.script("handoff", `echo '{"version":"1","capabilities":["task.wait"]}'`)
	before := s.tree()
	m := s.open(100, 40)
	m.see("选择要配置的内容")
	m.shows("claude：未配置", "✓ hv", "ask-human：手机审批，可选。没有安装")
	m.Send(enter)
	m.see("给哪些客户端配置")
	m.shows("[x] claude", "[x] codex", "[x] 使用说明（推荐）", "[x] 触发规则（推荐）", "[ ] 启动时核对角色", "[x] dev", "[x] reviewer", "[ ] lead", "会增加少量启动时间")
	if runtime.GOOS == "darwin" {
		m.shows("[ ] 重启后自动继续会话")
		contains(t, strings.ReplaceAll(m.screen(), "\n      ", ""), "没有启用 hook 的客户端不再自动恢复")
	}
	m.pick("看看会改哪些文件")
	m.see("确认写入")
	m.shows("新建 ~/.claude/skills/outrider（6 个文件）", "给 agent 的使用说明", "登记角色和它使用的客户端")
	same(t, s.tree(), before)
	// 展开一个文件再返回，光标还在原处。
	m.pick("~/.claude/CLAUDE.md")
	m.see("+" + begin)
	m.Send(esc)
	m.see("预览改动")
	contains(t, m.focus, "CLAUDE.md")
	m.pick("确认写入")
	m.see("写入完成")
	m.shows("勾选的内容都已生效", "你来当 reviewer，看一下最近一次提交", "让 dev 改掉最重要的那条", "hv add lab --dry-run")
	m.move("完成，退出")
	out := m.done(enter)
	contains(t, out, "hv add lab --dry-run") // 离开全屏后仍能看到并复制
	contains(t, out, "telegram-setup")
	s.is("skill:claude=current", "prompt:claude=current", "skill:codex=current", "prompt:codex=current", "roles=current", "hook:claude=missing")
	same(t, s.registry(s.roles).argv(), map[string]string{"dev": "claude", "reviewer": "codex --no-daemon"})

	m = s.open(100, 40)
	m.see("推荐的内容已经配置好了")
	m.pick("撤销写入过的内容")
	m.see("全部撤销")
	m.Send(enter)
	m.see("确认撤销")
	m.pick("确认撤销")
	m.see("已撤销")
	m.Send(enter)
	m.see("检查结果")
	m.done(esc)
	same(t, s.tree(), before)
}

// 数字选择、取消勾选、更换角色的客户端。结果与同样参数的命令一致。
func TestChoicesMatchTheCommandLine(t *testing.T) {
	s := newSetup(t)
	m := s.open(100, 40)
	m.see("选择要配置的内容")
	m.press("1")
	m.Send(enter)
	m.see("给哪些客户端配置")
	m.press("2") // codex
	m.press(enter)
	m.see("[ ] codex")
	m.see("reviewer：独立挑错，不帮着改，用 claude") // 没有勾选的客户端不分给角色
	m.press(enter)
	m.see("[x] codex")
	m.press("9")
	m.press("9")
	m.Send(enter)
	m.see("没有这个编号")
	m.pick("启动时核对角色")
	m.see("[x] 启动时核对角色")
	m.pick("dev：")
	m.see("[ ] dev")
	m.pick("更换角色使用的客户端")
	m.see("reviewer：codex")
	lacks(t, m.screen(), "dev：")
	m.Send(enter)
	m.see("reviewer：claude")
	m.Send(esc)
	m.see("选好了")
	m.pick("看看会改哪些文件")
	m.see("预览改动")
	m.pick("确认写入")
	m.see("写入完成")
	m.press("0")
	m.Send(enter) // 0 与 Esc 相同，回到主菜单
	m.see("检查结果")
	contains(t, m.done(ctrlC), "已写入")
	written := s.tree()
	s.undo()
	s.apply("skill", "prompt", "hook", "--role", "reviewer=claude")
	same(t, s.tree(), written)
}

func TestLeavingEarlyWritesNothing(t *testing.T) {
	for name, sig := range map[string]syscall.Signal{"Ctrl+C": 0, "SIGINT": syscall.SIGINT, "SIGTERM": syscall.SIGTERM, "SIGHUP": syscall.SIGHUP} {
		t.Run(name, func(t *testing.T) {
			s := newSetup(t)
			before := s.tree()
			m := s.open(100, 40)
			m.see("检查结果")
			m.Send(enter)
			m.pick("看看会改哪些文件")
			m.see("确认写入")
			if sig == 0 {
				contains(t, m.done(ctrlC), "没有写入任何内容")
			} else {
				m.Signal(sig)
				m.Finish(128 + int(sig))
			}
			same(t, s.tree(), before)
			s.gone(s.state)
		})
	}
	t.Run("逐级返回", func(t *testing.T) {
		s := newSetup(t)
		before := s.tree()
		m := s.open(100, 40)
		m.see("检查结果")
		m.Send(enter)
		m.see("给哪些客户端配置")
		m.Send(esc)
		m.see("检查结果")
		contains(t, m.done(esc), "没有写入任何内容")
		same(t, s.tree(), before)
	})
}

// wide 是文字在终端中占用的列数，与被测程序分开计算。
func wide(s string) (n int) {
	for _, r := range s {
		if n++; r >= 0x2e80 && r < 0xfb00 || r >= 0xff00 && r < 0xff61 {
			n++
		}
	}
	return n
}

func TestSmallWindowAndResize(t *testing.T) {
	s := newSetup(t)
	m := s.open(30, 9)
	m.see("检查结果")
	m.shows("↓ 还有")
	m.press(enter) // 选项还没有显示时，回车只向下翻
	m.shows("检查结果")
	m.pick("选择要配置")
	m.see("[x] claude")
	m.pick("看看会改")
	m.see("预览改动")
	for _, size := range [][2]int{{20, 9}, {30, 4}, {1, 1}} {
		m.resize(size[0], size[1])
		if size[0] > 1 {
			m.see("窗口太小")
			m.press(enter) // 看不清时不接受确认
		} else {
			m.Send(enter)
		}
	}
	m.resize(30, 9)
	m.see("预览改动")
	// 缩小窗口后马上按回车，不等重新显示，也不能算确认。
	m.move("确认写入")
	m.resize(15, 5)
	m.Send(enter)
	m.see("窗口太小")
	m.press(enter)
	s.gone(s.home + "/.claude")
	m.resize(30, 9)
	m.see("预览改动")
	for _, row := range m.rows {
		if wide(row) >= 30 {
			t.Fatalf("超出窗口 %q", row)
		}
	}
	s.gone(s.home + "/.claude")
	m.pick("确认写入")
	m.see("写入完成")
	m.move("完成，退出")
	m.done(enter)
	same(t, s.setup("check").val["todo"], []string{})
}

// TERM=dumb 时用逐行的编号菜单，走完同一流程，不输出控制序列。
func TestTerminalWithoutCursorControl(t *testing.T) {
	s := newSetup(t)
	m := s.open(100, 40, "TERM=dumb")
	seen := 0
	page := func(title string) string {
		t.Helper()
		head, text := "== "+title+" ==", ""
		m.Until(head, func() bool {
			_, rest, ok := strings.Cut(m.Output()[seen:], head)
			text = rest
			return ok && strings.Contains(rest, "›")
		})
		return text
	}
	answer := func(title, want string) {
		t.Helper()
		text := page(title)
		if strings.Trim(want, "0") != "" {
			n := regexp.MustCompile(`(?m)^ *(\d+) [^\n]*` + regexp.QuoteMeta(want)).FindStringSubmatch(text)
			if n == nil {
				t.Fatal("没有选项", want, text)
			}
			want = n[1]
		}
		seen = len(m.Output())
		m.Send(want + "\n")
	}
	answer("hr setup · 检查结果", "选择要配置的内容")
	answer("选择要配置的内容", "[x] codex")
	answer("选择要配置的内容", "看看会改哪些文件")
	for _, back := range []string{"00", "000"} { // 与 0 相同，只返回
		answer("预览改动", back)
		answer("选择要配置的内容", "看看会改哪些文件")
	}
	page("预览改动")
	for _, bad := range []string{"-1", "99", "x", "", "１", "1 2"} {
		mark := len(m.Output())
		m.Send(bad + "\n")
		m.Until("没有这个编号", func() bool { return strings.Contains(m.Output()[mark:], "没有这个编号") })
	}
	s.gone(s.claude)
	answer("预览改动", "CLAUDE.md")
	answer("具体改动", "0")
	answer("预览改动", "确认写入")
	answer("写入完成", "完成，退出")
	lacks(t, m.Finish(0), "\x1b")
	same(t, []bool{exists(s.claude), exists(s.codex)}, []bool{true, false})

	m = s.open(100, 40, "TERM=dumb")
	m.Until("提示符", func() bool { return strings.Contains(m.Output(), "›") })
	m.Send(ctrlC) // 由终端转成信号
	m.Finish(0)
}

func TestColorsFollowNoColor(t *testing.T) {
	s := newSetup(t)
	for _, env := range []string{"X=", "NO_COLOR=1"} {
		m := s.open(100, 40, env)
		m.see("检查结果")
		m.done(esc)
		same(t, []any{env, strings.Contains(m.Output(), "\x1b[1;36m")}, []any{env, env == "X="})
	}
}

func TestUserChangesAreKeptUnlessChosen(t *testing.T) {
	s := newSetup(t)
	s.put(s.claude, rulesText)
	s.apply("skill:claude", "prompt:claude")
	rewrite(t, s.claude, func(text string) string { return strings.Replace(text, end, "我的改动\n"+end, 1) })
	s.put(s.skill+"/SKILL.md", "我的技能\x1b[2J")
	mine := s.slurp(s.claude)
	m := s.open(100, 40)
	m.see("claude：你改过")
	m.Send(enter)
	m.pick("看看会改哪些文件")
	m.see("这些不会改动")
	m.shows("[ ] 用新内容替换claude 的使用说明")
	lacks(t, m.screen(), "--overwrite")
	lacks(t, m.screen(), "修改 ~/.claude")
	m.pick("用新内容替换claude 的使用说明")
	m.see("[x] 用新内容替换claude 的使用说明")
	m.pick("~/.claude/skills")
	m.see("我的技能 [2J") // 文件里的控制字符不会作用到终端
	m.Send(esc)
	m.see("预览改动")
	m.pick("确认写入")
	m.see("写入完成")
	m.shows("claude 的触发规则：你改过")
	m.pick("返回主菜单")
	m.see("检查结果")
	m.done(esc)
	m = s.open(100, 40)
	m.see("有些内容你改过或无法自动处理") // 没有待办，但不能说已经配置好
	lacks(t, m.screen(), "已经配置好")
	m.done(esc)
	same(t, s.slurp(s.claude), mine)
	contains(t, s.slurp(s.skill+"/SKILL.md"), "name: outrider")
}

func TestFilesChangedAfterPreview(t *testing.T) {
	s := newSetup(t)
	s.put(s.claude, rulesText)
	m := s.open(100, 40)
	m.see("检查结果")
	m.Send(enter)
	m.pick("看看会改哪些文件")
	m.see("预览改动")
	s.put(s.claude, rulesText+"\n\n- 刚加的")
	m.pick("确认写入")
	m.see("与预览不一致")
	s.gone(s.codex)
	m.Send(enter)
	m.see("预览改动")
	m.pick("确认写入")
	m.see("写入完成")
	m.done(ctrlC)
	if !strings.HasPrefix(s.slurp(s.claude), rulesText+"\n\n- 刚加的") {
		t.Fatal(s.slurp(s.claude))
	}
}

// 完整说明只在检查页，之后只留一行。
func TestWarningShowsCommands(t *testing.T) {
	s := newSetup(t)
	s.script("codex", solo)
	m := s.open(100, 60)
	for _, page := range []string{"检查结果", "预览改动", "写入完成"} {
		m.see(page)
		full := 0
		if page == "检查结果" {
			full = 1
		}
		text := m.screen()
		for _, part := range []string{"处理：codex --no-daemon", "codex features disable daemon_auto_start", "先确认", "共用一个后台进程"} {
			same(t, []any{page, part, strings.Count(text, part)}, []any{page, part, full})
		}
		same(t, []any{page, strings.Count(text, "手动启动 Codex 时请用 codex --no-daemon")}, []any{page, 1 - full})
		switch page {
		case "检查结果":
			m.Send(enter)
			m.pick("看看会改哪些文件")
		case "预览改动":
			m.pick("确认写入")
		}
	}
	contains(t, m.done(ctrlC), "手动启动 Codex 时请用 codex --no-daemon")
	// 没有这个参数的旧版，以及检测不出来时，提醒各不相同。
	s.undo()
	for body, want := range map[string]string{shared: "先处理：codex features", "exit 1": "请核对"} {
		s.script("codex", body)
		m := s.open(100, 60)
		m.see("检查结果")
		m.Send(enter)
		m.pick("触发规则")
		m.pick("看看会改哪些文件")
		m.see(want)
		m.done(ctrlC)
	}
}

func TestUnfinishedWriteIsHandledFirst(t *testing.T) {
	s := newSetup(t)
	s.put(s.claude, rulesText)
	before := s.tree()
	s.halt("prompt")
	m := s.open(100, 40)
	m.see("上次写入没有完成")
	m.done(esc)
	same(t, s.setup("check").val["unfinished"], true)
	m = s.open(100, 40)
	m.see("上次写入没有完成")
	m.resize(15, 5)
	m.Send(enter)
	m.see("窗口太小")
	if s.slurp(s.claude) == rulesText {
		t.Fatal("没有确认就还原了")
	}
	m.resize(100, 40)
	m.see("上次写入没有完成")
	m.Send(enter)
	m.see("以下文件已还原")
	m.shows("~/.claude/CLAUDE.md")
	same(t, s.tree(), before)
	m.Send(enter)
	m.see("检查结果")
	contains(t, m.done(ctrlC), "以下文件已还原")
}

// 中断在收尾时，改动已经生效，不能说成已还原。
func TestInterruptedAfterCommitIsReportedAsEffective(t *testing.T) {
	s := newSetup(t)
	s.finished("prompt")
	written := s.tree()
	m := s.open(100, 40)
	m.see("上次写入没有完成")
	m.Send(enter)
	m.see("已经全部生效")
	lacks(t, m.screen(), "已还原")
	contains(t, m.done(ctrlC), "已经全部生效")
	same(t, s.tree(), written)
}

func TestMenuRecoverKeepsLaterChanges(t *testing.T) {
	s := newSetup(t)
	s.put(s.claude, rulesText)
	s.halt("prompt")
	s.put(s.claude, "中断后我又改了")
	m := s.open(100, 40)
	m.see("上次写入没有完成")
	m.Send(enter)
	m.see("保留这些文件现在的样子")
	contains(t, strings.ReplaceAll(m.screen(), "\n", ""), s.claude)
	m.Send(enter)
	m.see("保留了现在的样子")
	contains(t, m.done(ctrlC), "保留了现在的样子")
	same(t, []any{s.slurp(s.claude), s.setup("check").val["unfinished"]}, []any{"中断后我又改了", false})
}

// 写入期间收到信号：还原已经写入的部分，复原终端后退出。
func TestSignalDuringMenuWrite(t *testing.T) {
	s := newSetup(t)
	before := s.tree()
	program, err := buildPausing()
	check(t, err)
	paused := s.root + "/paused"
	m := s.openProgram(program, 100, 40, "OUTRIDER_PAUSE_AT="+s.codex, "OUTRIDER_PAUSED="+paused)
	m.see("检查结果")
	m.Send(enter)
	m.pick("看看会改哪些文件")
	m.see("预览改动")
	m.pick("确认写入")
	m.Until("停在写入中途", func() bool { return exists(paused) })
	same(t, []any{exists(s.skill), exists(s.codex)}, []any{true, false})
	m.Signal(syscall.SIGTERM)
	m.Finish(128 + 15)
	same(t, s.setup("check").val["unfinished"], false)
	same(t, s.tree(), before)
}

// 先给角色指定客户端，再取消勾选它，也不会写入。全部取消时只配置角色，可用全部已安装的。
func TestUntickedClientIsNotGivenToRoles(t *testing.T) {
	s := newSetup(t)
	m := s.open(100, 40)
	m.see("检查结果")
	m.Send(enter)
	m.see("dev：写代码，自己测好再交，用 claude")
	m.pick("更换角色使用的客户端")
	m.see("回车换成下一个")
	m.pick("dev：")
	m.see("dev：codex")
	m.Send(esc)
	m.see("dev：写代码，自己测好再交，用 codex")
	m.pick("[x] codex")
	m.see("dev：写代码，自己测好再交，用 claude")
	m.shows("reviewer：独立挑错，不帮着改，用 claude")
	lacks(t, m.screen(), "更换角色使用的客户端")
	m.pick("[x] claude")
	m.see("[ ] claude")
	m.shows("reviewer：独立挑错，不帮着改，用 codex")
	m.pick("[ ] claude")
	m.see("[x] claude")
	m.pick("看看会改哪些文件")
	m.see("预览改动")
	m.pick("确认写入")
	m.see("写入完成")
	m.done(ctrlC)
	same(t, s.registry(s.roles).argv(), map[string]string{"dev": "claude", "reviewer": "claude"})
	s.gone(s.codex)
}

// 撤销详情显示实际要删除的内容。缩窗后按回车不算确认。
func TestUndoPage(t *testing.T) {
	s := newSetup(t)
	s.apply("card:dev")
	before := s.tree()
	m := s.open(100, 40)
	m.see("检查结果")
	m.pick("撤销写入过的内容")
	m.see("全部撤销")
	m.Send(enter)
	m.see("预览撤销")
	m.pick("cards/dev.md")
	m.see("整份删除，现在的内容如下")
	lacks(t, m.screen(), "新建")
	m.Send(esc)
	m.see("预览撤销")
	m.move("确认撤销")
	m.resize(15, 5)
	m.Send(enter)
	m.see("窗口太小")
	m.press(enter)
	same(t, s.tree(), before)
	m.done(ctrlC)
}

func TestMenuWithoutClients(t *testing.T) {
	s := newSetup(t)
	remove(t, s.bin+"/claude", s.bin+"/codex")
	m := s.open(100, 40)
	m.see("请先安装其中一个")
	m.Send(enter)
	m.see("配置什么")
	for _, role := range []string{"dev：", "reviewer："} {
		m.pick(role)
		m.see("[ ] " + role)
	}
	m.pick("看看会改哪些文件")
	m.see("还没有勾选")
	m.done(ctrlC)
}
