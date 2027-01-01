package main

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// keys 是远端终端实际收到的按键。
func (w *world) keys() string {
	var all []byte
	for _, e := range w.events() {
		if e.Prog == "KEY" {
			if n := number(e.Args[0]); n > 0 {
				all = append(all, byte(n))
			} else {
				all = append(all, e.Args[0]...)
			}
		}
	}
	return string(all)
}

func (w *world) attached() int {
	n := 0
	for _, e := range w.events() {
		if e.Prog == "hc" && e.Args[0] == "attach" {
			n++
		}
	}
	return n
}

// dropped 在内容后面给出脱离键，脱离后回到菜单。
func (p *tty) leave() string { p.t.Helper(); p.Send("~."); return p.see(dumb) }

func TestPeekOnPhone(t *testing.T) {
	w := newWorld(t)
	p := w.tty(42, 30)
	p.start("dumb", "-o", "-p", "lab")
	p.see(dumb)
	p.Send("1\r")
	w.expect(strings.Contains(p.see("回车返回"), "SNAPSHOT t1"))
	p.pick("i") // 锁定旁观时不提供交互
	w.expect(w.attached() == 0)
	p.Send("1\r")
	p.see("回车返回")
	p.Send("o\r")
	p.see("PICTURE")
	p.Send("q")
	p.see(dumb)
	p.quit()
	p = w.tty(42, 30)
	p.start("dumb", "-p", "lab")
	p.see(dumb)
	p.Send("1\r")
	p.see("i 交互")
	p.Send("i\r")
	p.see("ATTACHED t1")
	p.leave()
	p.quit()
}

func TestMissingSizeAndResize(t *testing.T) {
	w := newWorld(t)
	p := w.tty(0, 0)
	p.start("dumb")
	menu := p.see(dumb)
	w.expect(strings.Contains(menu, "lab") && strings.Contains(menu, "never-contact") && w.calls("ssh") == nil, menu)
	p.pick("1")
	p.Send("3\r")
	p.see("ATTACHED t1")
	w.expect(slices.Equal(w.calls("SIZE"), []string{"SIZE 80 24"}), w.calls("SIZE"))
	p.Resize(38, 16)
	p.see("SIZE 38 16")
	// 窗口暂时隐藏时保留最后一次有效尺寸。
	p.Resize(0, 0)
	p.Send("x")
	p.see("x")
	p.Resize(40, 17)
	w.expect(!strings.Contains(p.see("SIZE 40 17"), "SIZE"))
	p.leave()
	p.quit()
}

func TestBrowseInteractAndDetach(t *testing.T) {
	w := newWorld(t)
	p := w.tty(90, 25)
	p.start("dumb")
	w.expect(strings.Contains(p.see(dumb), "never-contact") && w.calls("ssh") == nil)
	listing := p.pick("1")
	w.expect(strings.Contains(listing, "t1") && !strings.Contains(listing, "t2") && !strings.Contains(listing, "home/") && !strings.Contains(listing, "t7"), listing)
	w.expect(strings.Contains(listing, "[sp1] 同名") && strings.Contains(listing, "[sp2] 同名"), listing) // 同名 Space 可以区分
	group := p.pick("1")
	w.expect(strings.Contains(group, "连接整个 Space") && strings.Contains(group, "2 个窗格") && !strings.Contains(group, "t3"), group)
	w.expect(strings.Contains(p.pick("2"), "t2"))
	p.Send("2\r")
	p.see("ATTACHED t2")
	p.Resize(42, 18)
	p.see("SIZE 42 18")
	p.Send("hello")
	p.see("hello")
	p.leave()
	w.expect(w.keys() == "hello\x1c" && slices.Equal(w.calls("DETACHED"), []string{"DETACHED t2"}), w.keys())
	w.expect(strings.Contains(p.pick("0"), "Space") && strings.Contains(p.pick("0"), "SSH"))
	p.quit()
	var modes []string
	for _, e := range w.events() {
		if e.Prog == "ssh" {
			modes = append(modes, e.Args[0])
		}
	}
	w.expect(slices.Equal(modes, []string{"-T", "-tt"}), modes)
}

// 脱离键在本机识别，其余按键原样送达远端。
func TestKeys(t *testing.T) {
	w := newWorld(t)
	p := w.tty(90, 25)
	p.start("dumb", "lab")
	p.see(dumb)
	sent := ""
	for _, c := range []struct{ in, out string }{
		{"~/test ~~. \x03\x04\x1b[5~ok~", "~/test ~. \x03\x04\x1b[5~ok"}, {".ignored", ""},
		{"before\x1cafter", "before"},
		{"\x1b[200~hello~.~~?~?\x1b[201~中文", "\x1b[200~hello~.~~?~?\x1b[201~中文"}, {"~.", ""},
		{"~x~~\x1bOA~", "~x~\x1bOA"}, {".", ""},
	} {
		if sent == "" || strings.HasSuffix(sent, "\x1c") {
			p.Send("3\r")
			p.see("ATTACHED t1")
		}
		p.Send(c.in)
		sent += c.out
		if strings.HasPrefix(c.in, ".") || strings.Contains(c.in, "\x1c") || c.in == "~." {
			p.see(dumb)
			sent += "\x1c"
		}
		w.until(fmt.Sprintf("按键 %q", sent), func() bool { return w.keys() == sent })
	}
	p.quit()
}

// ~? 打开本机菜单，可以恢复交互、转为旁观或返回。
func TestSessionMenu(t *testing.T) {
	w := newWorld(t)
	p := w.tty(90, 25)
	p.start("dumb", "lab")
	p.see(dumb)
	p.Send("3\r")
	p.see("ATTACHED t1")
	p.Send("~?junk")
	p.see(screen)
	w.until("脱离", func() bool { return w.keys() == "\x1c" })
	p.Send("2\r")
	p.see("ATTACHED t1")
	p.Send("~?")
	p.see(screen)
	p.Send("3\r")
	p.see("PICTURE")
	p.Send("typed") // 旁观时不发送
	p.Send("q")
	p.see(dumb)
	w.expect(w.keys() == "\x1c\x1c", w.keys())
	p.Send("3\r")
	p.see("ATTACHED t1")
	p.Send("~?")
	p.see(screen)
	p.Send("1\r")
	p.see(dumb)
	p.quit()
}

func TestLiveMenu(t *testing.T) {
	w := newWorld(t)
	p := w.tty(42, 30)
	p.start("xterm-256color")
	p.see(screen)
	p.Send("\x1b[B\x1b[Ala\r") // 方向键，再按 la 搜索
	p.see("Space 与 agent")
	p.see(screen)
	p.Send("\x1b[<65;3;4M\x1b[<64;3;4M\x1b[<0;3;4M") // 滚轮两次，点击第一项
	p.see("连接整个 Space")
	p.Send("\x1b")
	p.see("Space 与 agent")
	p.Send("\x12")
	p.see("正在读取")
	p.see("Space 与 agent")
	p.Send("\x03")
	p.finish(0)
	w.expect(len(w.calls("ssh")) == 2)
	w.expect(strings.HasSuffix(strings.TrimRight(p.Output(), "\r\n"), "\x1b[?1049l"), "没有离开备用屏幕")
	// 手输别名，再按编号选择。
	p = w.tty(60, 20)
	p.start("xterm-256color")
	p.see(screen)
	p.Send("\x01")
	p.see("SSH 别名")
	p.Send("a b\r")
	p.see("请输入有效的 SSH Host 别名")
	p.Send("\x01")
	p.see("SSH 别名")
	p.Send("lab\r")
	p.see("Space 与 agent")
	p.Send("9")
	p.see("9▏")
	p.Send("\r\x7f3\r") // 超出范围时不动作
	p.see("ATTACHED t1")
	p.Send("\x1c")
	p.see(screen)
	p.Send("\x1b")
	p.see("HC · SSH 设备")
	p.Send("\x1b")
	p.finish(0)
}

func TestMenuPagesAndEnd(t *testing.T) {
	w := newWorld(t)
	p := w.tty(30, 9)
	p.start("dumb")
	p.see("1/2")
	p.see(dumb)
	w.expect(strings.Contains(p.pick("n"), "never-contact"))
	w.expect(strings.Contains(p.pick("9"), "请输入当前页的编号"))
	w.expect(strings.Contains(p.pick("p"), "lab"))
	p.Send("\x04")
	p.finish(130)
	p = w.tty(80, 24)
	p.start("dumb")
	p.see(dumb)
	p.Send("\x03")
	p.finish(130)
}

// 静态读取 SSH 配置：不运行 Match exec，不连接任何主机。
func TestAliases(t *testing.T) {
	w := newWorld(t)
	dir := w.home + "/.ssh"
	ok(t, os.Mkdir(dir+"/config.d", 0o700))
	w.write(dir+"/config", "Host alpha ALPHA bravo # comment\nHost * !blocked local? -bad\nHost=LAB_1\n"+
		"Match exec \"touch "+w.dir+"/executed\"\nInclude config.d/*.conf\nInclude known_hosts ../outside.conf /etc/ssh/ssh_config\nHost \"two words\"\nHost \"unclosed\n")
	w.write(dir+"/config.d/test.conf", "host=third\nInclude config\nHost alpha\n  Include \"~/.ssh/config.d/more.conf\"\n")
	w.write(dir+"/config.d/more.conf", "HOST 'fourth' fifth\\ x\n")
	w.write(dir+"/known_hosts", "Host leaked1\n")
	w.write(w.home+"/outside.conf", "Host leaked2\n")
	ok(t, os.Symlink(w.home+"/outside.conf", dir+"/config.d/link.conf"))
	p := w.tty(80, 40)
	p.start("dumb")
	menu := p.see(dumb)
	var got []string
	for _, m := range regexp.MustCompile(`(?m)^ *\d+  (\S.*?)\r?$`).FindAllStringSubmatch(menu, -1) {
		got = append(got, m[1])
	}
	w.expect(slices.Equal(got, []string{"alpha", "bravo", "LAB_1", "fourth", "third"}), got)
	p.quit()
	w.expect(!w.has("executed") && w.calls("") == nil)
}

// 旁观画面来自本地解析，远端的控制序列和按键都不直通。
func TestObserve(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ string) {
		p := w.tty(42, 30)
		p.start("dumb", "--observe", "lab")
		p.see(dumb)
		p.Send("3\r")
		p.see("\x1b[0;31mPICTURE")
		p.see("中文")
		p.Send("\x1b[C\x1b[C\x1b[C")
		p.see("END")
		p.Send("\x1b[Dhh")
		p.see("PICTURE")
		p.Send("never-sendq")
		p.see(dumb)
		out := p.Output()
		w.expect(w.keys() == "" && !strings.Contains(out, "标题不应显示") && !strings.Contains(out, "\x1b]"), out)
		p.quit()
		w.expect(w.holders() == 0)
	})
}

func TestObserveFollowsRemoteSize(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ string) {
		p := w.tty(100, 30)
		p.start("dumb", "-o", "lab/sp2/t3")
		p.see("t3 80x24")
		w.edit(lab(func(d *device) { d.Terms["t3"]["cols"], d.Terms["t3"]["rows"] = 60, 20 }))
		p.see("行 1/20")
		p.see("t3 60x20")
		w.edit(lab(func(d *device) { d.Terms["t3"]["cols"], d.Terms["t3"]["rows"] = 120, 33 }))
		p.see("t3 120x33")
		w.edit(lab(func(d *device) { d.Terms["t3"]["state"] = "finished" }))
		p.see("hv: ")
		p.finish(1)
	})
}

// 终端中断、退出和被终止后都恢复原状，远端连接随之结束。
func TestTerminationRestoresTerminal(t *testing.T) {
	for sig, code := range map[syscall.Signal]int{syscall.SIGTERM: 143, syscall.SIGHUP: 129} {
		for _, args := range [][]string{{"lab/sp2/t3"}, {"-o", "lab/sp2/t3"}, {"lab"}} {
			t.Run(fmt.Sprint(sig, args), func(t *testing.T) {
				w := newWorld(t)
				p := w.tty(90, 25)
				p.start("xterm", args...)
				p.see(map[int]string{2: "PICTURE"}[len(args)] + map[string]string{"lab/sp2/t3": "ATTACHED t3", "lab": screen, "-o": ""}[args[0]])
				ok(t, syscall.Kill(p.PID, sig))
				p.finish(code)
			})
		}
	}
	// 来不及恢复终端时，至少不留下连接。
	t.Run("killed", func(t *testing.T) {
		w := newWorld(t)
		for _, args := range [][]string{{"lab/sp2/t3"}, {"-o", "lab/sp2/t3"}} {
			p := w.tty(90, 25)
			p.start("xterm", args...)
			p.see("t3")
			w.until("接入", func() bool { return w.attached() > 0 })
			ok(t, syscall.Kill(p.PID, syscall.SIGKILL))
			p.gone()
		}
	})
}

func TestStaleTarget(t *testing.T) {
	each(t, func(t *testing.T, w *world, kind string) {
		p := w.tty(90, 25)
		p.start("dumb", "lab")
		p.see(dumb)
		var before *device
		w.edit(lab(func(d *device) { before = d }))
		for name, change := range map[string]func(d *device, term facts, fg facts, sp *space){
			"core":        func(d *device, _, _ facts, _ *space) { d.Core = otherCore },
			"created_ms":  func(_ *device, t, _ facts, _ *space) { t["created_ms"] = 101 },
			"pid":         func(_ *device, _, fg facts, _ *space) { fg["pid"] = 26 },
			"program":     func(_ *device, _, fg facts, _ *space) { fg["name"] = "other" },
			"argv":        func(_ *device, _, fg facts, _ *space) { fg["argv"] = []string{"codex", "resume", "replacement"} },
			"argv-joined": func(_ *device, _, fg facts, _ *space) { fg["argv"] = []string{"/bin/codex private-arg"} },
			"argv-split":  func(_ *device, _, fg facts, _ *space) { fg["argv"] = []string{"/bin/codex", "private-arg", ""} },
			"pane":        func(_ *device, _, _ facts, sp *space) { sp.Tabs[0].Terminals[0].Pane = "changed" },
			"tab":         func(_ *device, t, _ facts, sp *space) { sp.Tabs[0].ID = "x"; t["labels"].(facts)["herdr.tab"] = "x" },
			"space":       func(_ *device, t, _ facts, sp *space) { sp.ID = "x"; t["labels"].(facts)["herdr.space"] = "x" },
			"label":       func(_ *device, t, _ facts, _ *space) { t["labels"].(facts)["herdr.tab"] = "x" },
			"no-labels":   func(_ *device, t, _ facts, _ *space) { t["labels"] = facts{} },
			"dead":        func(_ *device, t, _ facts, _ *space) { t["state"] = "finished" },
			"missing":     func(d *device, _, _ facts, _ *space) { delete(d.Terms, "t1") },
			"status":      func(_ *device, t, _ facts, _ *space) { t["status"] = nil },
			"app":         func(_ *device, t, _ facts, _ *space) { t["status"].(facts)["app"] = "other" },
			"no-state":    func(_ *device, t, _ facts, _ *space) { t["status"].(facts)["state"] = nil },
			"proxy":       func(_ *device, _, fg facts, _ *space) { fg["argv"] = []string{"ssh", "host"} },
			"duplicate": func(d *device, _, _ facts, _ *space) {
				d.Spaces[1].Tabs[0].Terminals = append(d.Spaces[1].Tabs[0].Terminals, pane{Terminal: "t1", Pane: "pt1"})
			},
			"unplaced": func(_ *device, _, _ facts, sp *space) { sp.Tabs[0].Terminals = sp.Tabs[0].Terminals[1:] },
			"machine":  func(_ *device, _, _ facts, sp *space) { other := "home"; sp.Machine = &other },
		} {
			if name == "core" && kind != "ssh" {
				continue // 登记的设备由连接本身核对 Core，见 TestForeignConnectionsAreNotUsed
			}
			w.edit(lab(func(d *device) {
				change(d, d.Terms["t1"], d.Terms["t1"]["foreground"].(facts), d.Spaces[0])
			}))
			if out := p.pick("3"); !regexp.MustCompile("重选").MatchString(out) || w.attached() != 0 {
				t.Errorf("%s %q %v", name, out, w.calls(""))
			}
			w.edit(func(s *state) { s.Devices["lab"] = before })
		}
		// 工作状态、标题等变化不影响身份。
		w.edit(lab(func(d *device) {
			d.Terms["t1"]["status"].(facts)["state"] = "working"
			d.Terms["t1"]["title"] = `","created_ms":1,"state":"finished`
			d.Terms["t1"]["foreground"].(facts)["cwd"] = "/other"
		}))
		p.Send("3\r")
		p.see("ATTACHED")
		p.leave()
		p.quit()
	})
}

func TestRefreshAfterStaleTarget(t *testing.T) {
	w := newWorld(t)
	p := w.tty(90, 25)
	p.start("dumb", "--observe", "lab")
	p.see(dumb)
	w.edit(lab(func(d *device) { d.Terms["t1"]["foreground"].(facts)["pid"] = 26 }))
	w.expect(strings.Contains(p.pick("3"), "重选"))
	p.pick("r")
	p.Send("3\r")
	p.see("PICTURE")
	p.Send("\x1c")
	p.see(dumb)
	p.quit()
}

// 当前所在的 Tab 不影响列表，离开后回到同一层。
func TestSpaceAlwaysOpensTabList(t *testing.T) {
	w := newWorld(t)
	w.edit(lab(func(d *device) {
		sp := d.Spaces[0]
		sp.Tabs[0].Active = true
		sp.Tabs = append(sp.Tabs, &tab{ID: "tb4", Name: "2", Terminals: []pane{sp.Tabs[0].Terminals[1]}})
		sp.Tabs[0].Terminals = slices.Delete(sp.Tabs[0].Terminals, 1, 2)
		d.Terms["t2"]["labels"].(facts)["herdr.tab"] = "tb4"
	}))
	p := w.tty(90, 25)
	p.start("dumb", "lab")
	p.see(dumb)
	w.expect(strings.Contains(p.pick("1"), "连接整个 Space") && len(w.calls("ssh")) == 1)
	p.Send("2\r")
	p.see("ATTACHED t1")
	w.expect(strings.Contains(p.leave(), "t2"))
	// Space 消失后不会换成同名的另一个。
	w.edit(lab(func(d *device) { d.Spaces = d.Spaces[1:] }))
	w.expect(strings.Contains(p.pick("r"), "原 Space"))
	w.expect(w.attached() == 1)
	p.quit()
}

func TestFailuresReturnToMenu(t *testing.T) {
	w := newWorld(t)
	p := w.tty(90, 25)
	p.start("dumb", "lab")
	p.see(dumb)
	w.flag("auth-failure")
	w.expect(strings.Contains(p.pick("3"), "Permission denied") && len(w.calls("ssh")) == 2) // 认证失败不重试
	w.unflag("auth-failure")
	w.flag("disconnect")
	w.expect(strings.Contains(p.pick("4"), "连接已断开"))
	p.quit()
	w.flag("hosts/lab/fail")
	p = w.tty(90, 25)
	p.start("dumb")
	p.see(dumb)
	w.expect(strings.Contains(p.pick("1"), "connection refused"))
	p.quit()
}

func TestNetworkLoss(t *testing.T) {
	w := newWorld(t)
	p := w.tty(90, 25)
	p.start("dumb", "lab")
	p.see(dumb)
	w.flag("network-loss")
	p.Send("3\r")
	p.see("1 秒后重连")
	p.see("ATTACHED t1")
	w.expect(len(w.calls("ssh")) == 3)
	p.leave()
	// 重连时重新核对身份。
	w.flag("network-loss")
	p.Send("3\r")
	p.see("秒后重连")
	w.edit(lab(func(d *device) { d.Terms["t1"]["foreground"].(facts)["pid"] = 26 }))
	w.expect(strings.Contains(p.see(dumb), "重选") && w.attached() == 1)
	// 回车取消。
	w.flag("network-loss")
	p.Send("4\r")
	p.see("秒后重连")
	p.Send("\r")
	p.see(dumb)
	w.expect(w.attached() == 1)
	p.quit()
}

// 接入后断网：远端进程随之结束，自动重连。
func TestEstablishedNetworkLoss(t *testing.T) {
	for _, args := range [][]string{{"lab/sp2/t3"}, {"-o", "lab/sp2/t3"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			w := newWorld(t)
			p := w.tty(90, 25)
			p.start("dumb", args...)
			for range 2 {
				p.see(map[int]string{1: "ATTACHED t3", 2: "PICTURE"}[len(args)])
				w.flag("drop-all")
				p.see("秒后重连")
				p.gone()
				w.unflag("drop-all")
			}
			p.see(map[int]string{1: "ATTACHED t3", 2: "PICTURE"}[len(args)])
			p.Send("\x1c")
			p.finish(0)
		})
	}
}

// 核验期间可以取消，提前敲入的内容不送给远端。
func TestCancelDuringVerification(t *testing.T) {
	w := newWorld(t)
	p := w.tty(90, 25)
	p.start("dumb", "lab")
	p.see(dumb)
	w.flag("stall")
	p.Send("3\r")
	w.until("等待核验", func() bool { return w.calls("WAITING") != nil })
	p.Send("not-for-target~.")
	w.expect(strings.Contains(p.see(dumb), "已取消连接") && w.attached() == 0)
	p.Send("3\r")
	w.until("等待核验", func() bool { return len(w.calls("WAITING")) == 2 })
	p.Send("\x03")
	w.expect(strings.Contains(p.see(dumb), "已取消连接"))
	w.unflag("stall")
	p.quit()
	w.expect(w.keys() == "")
}

// 同一个远端终端只有一个交互连接，再次打开时切到原来的 Tab。
func TestExclusive(t *testing.T) {
	w := newWorld(t)
	w.edit(func(s *state) {
		d := s.Devices["local"]
		d.Terms["t10"] = terminal("t10", "sp9", "tb10", "zsh")
		d.Spaces[0].Tabs = append(d.Spaces[0].Tabs, &tab{ID: "tb10", Name: "2", Terminals: []pane{{Terminal: "t10", Pane: "p10"}}})
	})
	first := w.tty(90, 25)
	first.env = append(slices.Clone(w.env), "HC_TERMINAL_ID=t10")
	first.start("dumb", "lab/sp2/t3")
	first.see("ATTACHED t3")
	w.env[2] = "HC_TERMINAL_ID=t9"
	p := w.tty(90, 25)
	p.start("dumb", "lab")
	p.see(dumb)
	w.expect(strings.Contains(p.pick("4"), "已切换到现有交互连接"))
	w.expect(len(w.calls(`herdr-app do tab.select {"id":"tb10"}`))+len(w.calls(`herdr-app do tab.select {"id": "tb10"}`)) == 1, w.calls("herdr-app"))
	first.Send("~.")
	first.finish(0)
	p.Send("4\r")
	p.see("ATTACHED t3")
	p.leave()
	p.quit()
}

// 只在后台时计算空闲，到时自动脱离。
func TestIdleOnlyInBackground(t *testing.T) {
	w := newWorld(t)
	front := func(active bool) {
		w.edit(func(s *state) { s.Devices["local"].Spaces[0].Active = active })
	}
	p := w.tty(90, 25)
	p.start("xterm", "--idle", "1", "lab/sp2/t3")
	p.see("ATTACHED t3")
	count := func() int { return len(w.calls("herdr-app ls")) }
	for n := count(); ; {
		w.until("在前台核对三次", func() bool { return count() >= n+3 })
		break
	}
	p.Send("a")
	p.see("a")
	front(false)
	p.see("后台空闲，已脱离")
	p.finish(0)
	w.expect(w.keys() == "a", w.keys())
}

// 已登记的设备经 HC 连接访问，离开后释放。
func TestRegisteredTarget(t *testing.T) {
	w := newWorld(t)
	w.register("app")
	p := w.tty(90, 25)
	p.start("dumb")
	w.expect(strings.Contains(p.see(dumb), "lab · HC app"))
	p.pick("1")
	p.Send("4\r")
	p.see("ATTACHED")
	p.see("t3")
	p.Send("hi")
	p.see("hi")
	p.leave()
	p.quit()
	w.expect(w.keys() == "hi\x1c" && w.calls("ssh") == nil && w.holders() == 0)
	w.expect(strings.Count(w.trail(), "LOGIN") == strings.Count(w.trail(), "LOGOUT"), w.trail())
}

func TestPrompts(t *testing.T) {
	w := newWorld(t)
	p := w.tty(90, 25)
	p.env = append(p.env, "NO_COLOR=1")
	p.start("dumb", "lab/sp1/1") // 一个 Tab 有多个窗格时选择
	w.expect(strings.Contains(p.see(dumb), "选择窗格"))
	p.Send("0\r")
	p.finish(0)
	p = w.tty(90, 25)
	p.env = append(p.env, "NO_COLOR=1")
	p.start("xterm", "-o", "lab/sp2/t3")
	p.see("PICTURE")
	w.expect(!strings.Contains(p.Output(), "31mPICTURE"))
	p.Send("q")
	p.finish(0)
	p = w.tty(90, 25)
	p.start("dumb", "lab/sp2/none")
	p.see("Tab 不存在或同名")
	p.finish(1)
}
