package telegram

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
)

type MenuState struct {
	Nonce     string `json:"nonce"`
	MessageID int64  `json:"message_id"`
	Expires   int64  `json:"expires_at"`
	AgentID   string `json:"agent_id,omitempty"`
	Mode      string `json:"mode,omitempty"`
	Phase     string `json:"phase,omitempty"`
	Text      string `json:"text,omitempty"`
}
type HubNotice struct {
	Text      string `json:"text"`
	Keyboard  any    `json:"keyboard,omitempty"`
	MenuNonce string `json:"menu_nonce,omitempty"`
}

func (s *Server) notice(text string, keyboard any, nonce string) {
	s.state.Hub.Outbox = append(s.state.Hub.Outbox, &HubNotice{Text: text, Keyboard: keyboard, MenuNonce: nonce})
}
func (s *Server) menuButton(text, action string) map[string]string {
	return map[string]string{"text": text, "callback_data": "ui:" + s.state.Hub.Menu.Nonce + ":" + action}
}
func (s *Server) freshMenu() {
	if s.state.Hub.Menu == nil {
		s.state.Hub.Menu = &MenuState{}
	}
	s.state.Hub.Menu.Nonce = random(6)
	s.state.Hub.Menu.MessageID = 0
	s.state.Hub.Menu.Expires = time.Now().Unix() + 600
}
func (s *Server) showMenu(text string, rows [][]any) {
	s.notice(text, map[string]any{"inline_keyboard": rows}, s.state.Hub.Menu.Nonce)
}
func (s *Server) mainMenu(text string) {
	s.state.Hub.Menu = &MenuState{}
	s.freshMenu()
	if text == "" {
		text = "消息与审批\n选择 Agent 后可发送消息；默认等待空闲。"
	}
	s.showMenu(text, [][]any{{s.menuButton("📨 选择 Agent / 发送消息", "agents:0")}, {s.menuButton("📋 投递状态", "queue"), s.menuButton("✅ 待审批", "pending")}, {s.menuButton("ℹ️ 帮助", "help")}})
}
func (s *Server) agentMenu(page int) {
	s.state.Hub.Menu = &MenuState{}
	s.freshMenu()
	agents := s.agents()
	if page < 0 {
		page = 0
	}
	if page*8 >= len(agents) {
		page = 0
	}
	rows := [][]any{}
	start := page * 8
	end := start + 8
	if end > len(agents) {
		end = len(agents)
	}
	for _, a := range agents[start:end] {
		label := fmt.Sprintf("%s · %s/%s · %s", a.Name, a.Workspace, a.Tab, a.State)
		if a.Paused {
			label += " · 已暂停"
		}
		rows = append(rows, []any{s.menuButton(truncate(label, 60), "agent:"+a.ID)})
	}
	nav := []any{}
	if page > 0 {
		nav = append(nav, s.menuButton("上一页", "agents:"+strconv.Itoa(page-1)))
	}
	if end < len(agents) {
		nav = append(nav, s.menuButton("下一页", "agents:"+strconv.Itoa(page+1)))
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	rows = append(rows, []any{s.menuButton("返回菜单", "home")})
	text := "选择目标 Agent（离线消息会保留，最长默认 24 小时）："
	if len(agents) == 0 {
		text = "还没有注册的 Agent。请在 Claude / Codex 中连接 ask-human MCP，连接后自动注册。"
	}
	s.showMenu(text, rows)
}
func (s *Server) modesMenu(id string) {
	a := s.state.Hub.Agents[id]
	if a == nil {
		s.mainMenu("目标 Agent 已不存在。")
		return
	}
	s.state.Hub.Menu = &MenuState{AgentID: id}
	s.freshMenu()
	immediate := "立即追加"
	if a.Kind == "claude" {
		immediate = "立即投递（会中断当前操作）"
	}
	text := fmt.Sprintf("目标：%s\n位置：%s / %s\n类型：%s\n选择投递方式：", a.Name, a.Workspace, a.Tab, a.Kind)
	s.showMenu(text, [][]any{{s.menuButton("等待空闲（推荐）", "mode:when_idle")}, {s.menuButton(immediate, "mode:immediate")}, {s.menuButton("重新选择", "agents:0")}})
}
func (s *Server) queueMenu() {
	s.state.Hub.Menu = &MenuState{}
	s.freshMenu()
	messages := s.recentMessages(12)
	text := "最近投递状态："
	if len(messages) == 0 {
		text += "\n无"
	}
	for _, m := range messages {
		name := m.Target
		if a := s.state.Hub.Agents[m.Target]; a != nil {
			name = a.Name
		}
		text += fmt.Sprintf("\n%s → %s\n%s · %s", m.ID, name, m.Mode, m.Status)
		if m.Note != "" {
			text += " · " + truncate(m.Note, 70)
		}
	}
	s.showMenu(text, [][]any{{s.menuButton("刷新", "queue"), s.menuButton("返回菜单", "home")}})
}
func (s *Server) pendingMenu() {
	s.state.Hub.Menu = &MenuState{}
	s.freshMenu()
	text := "待审批请求（请在原审批消息上点击按钮）："
	count := 0
	for _, r := range s.state.Requests {
		if r.Status == "pending" && time.Now().Unix() < r.Expires {
			count++
			if count <= 15 {
				text += "\n" + r.ID + " " + truncate(r.Title, 60)
			}
		}
	}
	if count == 0 {
		text += "\n无"
	}
	s.showMenu(text, [][]any{{s.menuButton("刷新", "pending"), s.menuButton("返回菜单", "home")}})
}
func (s *Server) menuCallback(u Update) string {
	c := u.Callback
	if c.From.ID != s.identity.UserID || c.Message == nil || c.Message.Chat.ID != s.identity.ChatID || c.Message.Chat.Type != "private" {
		return "未获授权的用户或会话"
	}
	parts := strings.SplitN(c.Data, ":", 4)
	menu := s.state.Hub.Menu
	if len(parts) < 3 || menu == nil || parts[1] != menu.Nonce || c.Message.ID != menu.MessageID || time.Now().Unix() >= menu.Expires {
		return "菜单已失效，请发送 /menu"
	}
	action := parts[2]
	value := ""
	if len(parts) == 4 {
		value = parts[3]
	}
	switch action {
	case "home", "cancel":
		s.mainMenu("")
	case "agents":
		page, _ := strconv.Atoi(value)
		s.agentMenu(page)
	case "agent":
		s.modesMenu(value)
	case "queue":
		s.queueMenu()
	case "pending":
		s.pendingMenu()
	case "help":
		s.mainMenu("使用方法：选择 Agent → 选择模式 → 输入正文 → 确认发送。\n空闲模式等待 idle/done；立即模式在 Claude 上可能中断工具。\n状态依次为 queued、delivered、acknowledged、completed；uncertain 不会自动重发。普通消息不是审批凭证。\n/menu 返回菜单，/cancel 放弃当前草稿。")
	case "mode":
		if menu.AgentID == "" || (value != "when_idle" && value != "immediate") {
			return "无效模式"
		}
		menu.Mode = value
		menu.Phase = "compose"
		s.freshMenu()
		a := s.state.Hub.Agents[menu.AgentID]
		text := fmt.Sprintf("目标：%s\n模式：%s\n请发送消息正文，最多 3000 个 UTF-16 单位。发送前还会要求确认。", a.Name, value)
		if value == "immediate" && a.Kind == "claude" {
			text += "\n⚠️ 将可能中断当前操作。"
		}
		s.showMenu(text, [][]any{{s.menuButton("取消", "cancel")}})
	case "send":
		if menu.Phase != "confirm" {
			return "没有待发送草稿"
		}
		in := HubInput{Target: menu.AgentID, Text: menu.Text, Mode: menu.Mode, AllowInterrupt: menu.Mode == "immediate", ClientKey: fmt.Sprintf("tg:%d", u.ID)}
		m, e := s.enqueue(in, "telegram-user", true)
		if e != nil {
			return e.Error()
		}
		s.mainMenu("已入队：" + m.ID + "\n状态：queued\n消息已保存，投递成功不代表 agent 已处理。")
	default:
		return "未知菜单操作"
	}
	return "已更新"
}
func (s *Server) hubMessage(u Update) {
	m := u.Message
	if m == nil || m.From.ID != s.identity.UserID || m.Chat.ID != s.identity.ChatID || m.Chat.Type != "private" {
		return
	}
	text := m.Text
	switch strings.TrimSpace(text) {
	case "/start", "/menu", "/cancel":
		s.mainMenu("")
		return
	case "/agents":
		s.agentMenu(0)
		return
	case "/queue":
		s.queueMenu()
		return
	case "/pending":
		s.pendingMenu()
		return
	}
	menu := s.state.Hub.Menu
	if strings.HasPrefix(text, "/") {
		s.mainMenu("未知命令，请使用菜单。")
		return
	}
	if menu == nil || menu.Phase != "compose" || time.Now().Unix() >= menu.Expires {
		s.mainMenu("请先选择目标 Agent 和投递方式。")
		return
	}
	if !validMessageText(text) {
		s.notice("正文不能为空，且不能超过 3000 个 UTF-16 单位。请重新发送。", nil, "")
		return
	}
	a := s.state.Hub.Agents[menu.AgentID]
	if a == nil {
		s.mainMenu("目标已失效，请重新选择。")
		return
	}
	menu.Text = text
	menu.Phase = "confirm"
	s.freshMenu()
	preview := fmt.Sprintf("确认发送给 %s\n位置：%s / %s\n模式：%s\n\n%s", a.Name, a.Workspace, a.Tab, menu.Mode, text)
	label := "确认发送"
	if a.Kind == "claude" && menu.Mode == "immediate" {
		preview = "⚠️ 立即发送可能中断 Claude 当前操作。\n" + preview
		label = "确认立即发送（允许中断）"
	}
	s.showMenu(preview, [][]any{{s.menuButton(label, "send")}, {s.menuButton("取消", "cancel")}})
}
func (s *Server) flushHubOutbox() {
	for n := 0; n < 5 && len(s.state.Hub.Outbox) > 0; n++ {
		item := s.state.Hub.Outbox[0]
		payload := map[string]any{"chat_id": s.identity.ChatID, "text": item.Text}
		if item.Keyboard != nil {
			payload["reply_markup"] = item.Keyboard
		}
		var sent struct {
			ID int64 `json:"message_id"`
		}
		if e := s.api("sendMessage", payload, &sent); e != nil {
			log.Print(e)
			return
		}
		if menu := s.state.Hub.Menu; menu != nil && item.MenuNonce != "" && menu.Nonce == item.MenuNonce {
			menu.MessageID = sent.ID
		}
		s.state.Hub.Outbox = s.state.Hub.Outbox[1:]
		if e := s.commit(); e != nil {
			log.Print("菜单状态持久化失败")
			return
		}
	}
}
func (s *Server) installMenu() bool {
	ok := true
	commands := []map[string]string{{"command": "menu", "description": "消息与审批菜单"}, {"command": "agents", "description": "选择 Agent 并发送消息"}, {"command": "queue", "description": "查看投递状态"}, {"command": "pending", "description": "查看待审批"}, {"command": "cancel", "description": "取消当前消息草稿"}}
	if e := s.api("setMyCommands", map[string]any{"commands": commands, "scope": map[string]any{"type": "chat", "chat_id": s.identity.ChatID}}, nil); e != nil {
		log.Print("Telegram 命令菜单安装失败，将重试：", e)
		ok = false
	}
	if e := s.api("setChatMenuButton", map[string]any{"chat_id": s.identity.ChatID, "menu_button": map[string]string{"type": "commands"}}, nil); e != nil {
		log.Print("Telegram 菜单按钮安装失败，将重试：", e)
		ok = false
	}
	if ok {
		log.Print("Telegram 命令菜单和按钮已安装")
	}
	return ok
}
