package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

var (
	demoSpace = "sp" + strings.Repeat("d", 32)
	demoTabs  = []string{"tb" + strings.Repeat("0", 32), "tb" + strings.Repeat("1", 32), "tb" + strings.Repeat("2", 32), "tb" + strings.Repeat("3", 32)}
)

// demo 让 lab 只有一个 Space，names 是各 Tab 的名称，依次容纳 t1、t2……
func demo(names ...string) *device {
	d := &device{Core: farCore, Terms: map[string]facts{}, Spaces: []*space{{ID: demoSpace, Name: "demo"}}}
	for i, n := range names {
		address := fmt.Sprintf("t%d", i+1)
		d.Spaces[0].Tabs = append(d.Spaces[0].Tabs, &tab{ID: demoTabs[i], Name: n, Terminals: []pane{{Terminal: address, Pane: "p" + address}}})
		d.Terms[address] = terminal(address, demoSpace, demoTabs[i], "zsh")
	}
	return d
}

func (w *world) remote(d *device) { w.edit(func(s *state) { s.Devices["lab"] = d }) }

func (w *world) mount(args ...string) string {
	w.t.Helper()
	lines := strings.Split(strings.TrimSpace(w.good(append([]string{"-m", "-s", "demo", "lab"}, args...)...)), "\n")
	return lines[len(lines)-1]
}

// local 返回本机 App 中除当前 Space 以外的布局。
func (w *world) local() (spaces []*space) {
	w.edit(func(s *state) { spaces = s.Devices["local"].Spaces[1:] })
	return
}

func (w *world) layout() string {
	var all []string
	for _, sp := range w.local() {
		for _, t := range sp.Tabs {
			all = append(all, t.Name+"="+t.Terminals[0].Terminal)
		}
	}
	return strings.Join(all, " ")
}

func (w *world) records() (files []string) {
	files, _ = filepath.Glob(w.home + "/.local/state/hv/*.json")
	return
}

// did 是 App 收到的操作次数。
func (w *world) did(command string) int { return len(w.calls("herdr-app do " + command)) }

// each local terminal 的可变状态。
func (w *world) own(address string, change func(facts)) {
	w.edit(func(s *state) { change(s.Devices["local"].Terms[address]) })
}

func TestMountAndUnmount(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("同名", "同名"))
	id := w.mount()
	w.expect(w.mount() == id && w.did("space.new") == 1 && w.did("tab.new") == 1 && w.did("space.select") == 2, w.layout())
	w.expect(w.local()[0].ID == id && w.local()[0].Name == "↗ lab / demo" && w.layout() == "同名=t102 同名=t103", w.layout())
	w.bad(1, "不同模式", "-o", "-m", "-s", "demo", "lab")
	list := w.good("list")
	w.expect(strings.Contains(list, "lab/demo  交互  "+id) && strings.Count(list, "同名 · 待连接") == 2, list)
	w.bad(1, "不存在或重名", "unmount", "lab/other")
	w.expect(strings.Contains(w.good("unmount", "lab/demo"), "已断开"))
	w.expect(len(w.local()) == 0 && w.records() == nil && strings.Contains(w.good("list"), "暂无映射"))
	// 用户自行关闭 Space 后，清除对应的记录。
	w.mount("-o")
	w.expect(strings.Contains(w.good("list"), "旁观"))
	w.edit(func(s *state) { s.Devices["local"].Spaces = s.Devices["local"].Spaces[:1] })
	w.expect(strings.Contains(w.good("list"), "暂无映射") && w.records() == nil)
}

func TestMountNeedsAnUnambiguousSpace(t *testing.T) {
	w := newWorld(t)
	w.bad(1, "重名", "-m", "-s", "同名", "lab")
	w.bad(1, "不存在", "-m", "-s", "none", "lab")
	w.good("-m", "-s", "sp2", "lab")
	w.expect(w.layout() == "1=t102", w.layout())
	// 只在本机 App 的终端中管理映射。
	w.edit(func(s *state) { s.Devices["local"].Terms["t10"] = terminal("t10", "", "", "zsh") })
	for _, id := range []string{"", "t10", "t404"} {
		if r := w.feed("", []string{"HC_TERMINAL_ID=" + id}, "list"); r.code != 1 || r.err == "" {
			t.Error(id, r)
		}
	}
}

func TestMountRefusesChangedTarget(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	w.mount()
	w.edit(lab(func(d *device) { d.Terms["t1"]["foreground"].(facts)["pid"] = 26 }))
	w.bad(1, "身份变化", "-m", "-s", "demo", "lab")
}

// 只关闭自己创建并核验过的代理。
func TestUnmountRefusesForeignContent(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a"))
	id := w.mount()
	edit := func(change func(*space)) {
		w.edit(func(s *state) { change(s.Devices["local"].Spaces[1]) })
	}
	edit(func(sp *space) { sp.Tabs[0].Terminals = append(sp.Tabs[0].Terminals, pane{Terminal: "t9", Pane: "x"}) })
	w.bad(1, "拒绝关闭", "unmount", id)
	edit(func(sp *space) { sp.Tabs[0].Terminals = sp.Tabs[0].Terminals[:1] })
	address := w.local()[0].Tabs[0].Terminals[0].Terminal
	// 代理已经运行过。
	w.write(w.home+"/.local/state/hv/"+strings.TrimSuffix(filepath.Base(w.records()[0]), ".json")+"-0.state", `{"state":"待连接","pid":25}`)
	var before facts
	for name, change := range map[string]func(facts){
		"argv":    func(f facts) { f["foreground"].(facts)["argv"] = []string{"zsh"} },
		"created": func(f facts) { f["created_ms"] = 101 },
		"moved":   func(f facts) { f["labels"].(facts)["herdr.tab"] = "x" },
	} {
		w.edit(func(s *state) { before = s.Devices["local"].Terms[address] })
		w.own(address, change)
		w.bad(1, "拒绝关闭", "unmount", id)
		w.edit(func(s *state) { s.Devices["local"].Terms[address] = before })
		w.expect(w.did("space.close") == 0, name)
	}
	w.good("unmount", id)
}

func TestMountRollsBack(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	w.fault(appFault{Command: "tab.new"})
	w.bad(1, "创建失败", "-m", "-s", "demo", "lab")
	w.expect(len(w.local()) == 0 && w.records() == nil)
	w.mount()
	w.expect(w.layout() != "")
}

func TestSync(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	w.mount()
	d := demo("new", "renamed")
	d.Terms["t1"]["created_ms"] = 200
	d.Spaces[0].Name = "demo2"
	w.remote(d)
	w.expect(strings.Contains(w.good("sync", "lab/demo"), "新增 1 · 移除 1 · 改名 1"))
	w.expect(w.layout() == "new=t104 renamed=t103" && w.did("tab.close") == 1 && w.did("tab.new") == 2, w.layout())
	w.expect(w.local()[0].Name == "↗ lab / demo2")
	w.good("-m", "-s", "demo2", "lab") // 已经一致，不再改动
	w.expect(w.did("tab.new") == 2 && w.did("space.new") == 1)
	w.expect(strings.Contains(w.good("sync", "lab/demo2"), "新增 0 · 移除 0 · 改名 0"))
	w.edit(lab(func(d *device) { d.Spaces = []*space{} }))
	w.bad(1, "请指定一个可同步的远端 Space", "sync", "lab/demo2")
	w.bad(1, "未找到唯一的待恢复映射", "recover", "lab/demo2")
}

func TestSyncRollsBack(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	w.mount()
	before := w.layout()
	w.remote(demo("a", "b", "c", "d"))
	w.fault(appFault{Command: "tab.new", Skip: 1})
	w.bad(1, "创建失败", "sync", "lab/demo")
	w.expect(w.layout() == before && w.did("tab.close") == 1, w.layout())
	w.good("sync", "lab/demo")
	w.expect(len(w.local()[0].Tabs) == 4)
}

func TestSyncLostReceiptResumesWithoutReplay(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	w.mount()
	d := demo("a", "b")
	d.Spaces[0].Tabs = d.Spaces[0].Tabs[1:]
	w.remote(d)
	w.fault(appFault{Command: "tab.close", After: true})
	w.bad(1, "hv recover", "sync", "lab/demo")
	w.bad(1, "recover", "sync", "lab/demo")
	w.bad(1, "recover", "-m", "-s", "demo", "lab")
	w.expect(strings.Contains(w.good("recover", "lab/demo"), "映射已恢复"))
	w.expect(w.did("tab.close") == 1 && w.layout() == "b=t103", w.layout())
	w.mount()
}

// 在同步的每一步强制结束 hv。之后要么能恢复并再次同步到目标布局，要么拒绝改动，由用户核对。
func TestSyncSurvivesKillAtEveryStep(t *testing.T) {
	for _, after := range []bool{false, true} {
		for step := range 7 {
			t.Run(fmt.Sprint(step, after), func(t *testing.T) {
				w := newWorld(t)
				w.remote(demo("a", "b"))
				w.mount()
				d := demo("new", "renamed", "third")
				d.Terms["t1"]["created_ms"] = 200
				d.Spaces[0].Name = "demo2"
				w.remote(d)
				w.fault(appFault{Skip: step, After: after, Kill: true})
				r := w.hv("sync", "lab/demo")
				if w.has("app-fault") {
					w.expect(r.code == 0, r) // 步骤比预想的少，已经全部完成
					return
				}
				w.expect(r.code == -1, r)
				closed := w.did("tab.close")
				if r := w.hv("recover", "lab/demo"); r.code != 0 {
					w.expect(strings.Contains(r.err, "拒绝关闭") && w.did("tab.close") == closed, r)
					w.expect(after && step < 2, "只有回执丢失的新 Tab 需要用户核对", r)
					return
				}
				name := strings.TrimPrefix(w.local()[0].Name, "↗ ")
				w.good("sync", strings.ReplaceAll(name, " ", ""))
				if got := regexp.MustCompile(`=t\d+`).ReplaceAllString(w.layout(), ""); got != "new renamed third" || w.local()[0].Name != "↗ lab / demo2" {
					t.Fatal(got, w.calls("herdr-app do"))
				}
				w.expect(strings.Contains(w.layout(), "renamed=t103"), "没有变化的 Tab 不应重建", w.layout())
			})
		}
	}
}

// bridge 在代理终端中运行创建映射时给出的命令。
func (w *world) bridge(n int) *tty {
	w.t.Helper()
	tb := w.local()[0].Tabs[n]
	address := tb.Terminals[0].Terminal
	var argv []string
	w.own(address, func(f facts) {
		for _, a := range f["foreground"].(facts)["argv"].([]any) {
			argv = append(argv, a.(string))
		}
	})
	p := w.tty(90, 25)
	p.launch([]string{"TERM=dumb", "HC_TERMINAL_ID=" + address}, argv...)
	w.own(address, func(f facts) { f["foreground"].(facts)["pid"] = p.PID })
	return p
}

// focus 切换本机 App 的当前 Tab，n 小于零时回到原来的 Space。
func (w *world) focus(n int) {
	w.edit(func(s *state) {
		d := s.Devices["local"]
		d.Spaces[0].Active, d.Spaces[1].Active = n < 0, n >= 0
		for i, t := range d.Spaces[1].Tabs {
			t.Active = i == n
		}
	})
}

// foreground 改变本机全部代理终端的前台程序，argv 为空时换成代理本身。
func (w *world) foreground(name string, argv ...string) {
	w.edit(func(s *state) {
		d := s.Devices["local"]
		for _, sp := range d.Spaces[1:] {
			for _, tb := range sp.Tabs {
				t := d.Terms[tb.Terminals[0].Terminal]
				if now := argv; len(now) > 0 {
					t["foreground"] = facts{"argv": now, "name": name, "pid": 24}
				} else {
					t["foreground"] = facts{"argv": t["argv"].([]any)[4:], "name": "hv", "pid": 25}
				}
			}
		}
	})
}

// untilStarting 运行 hv，直到它开始等代理启动。此时还不能关闭任何 Tab。
func (w *world) untilStarting(args ...string) (c *exec.Cmd, output func() string) {
	w.t.Helper()
	closed := w.did("tab.close") + w.did("space.close")
	file, err := os.Create(filepath.Join(w.dir, "output"))
	ok(w.t, err)
	c = w.command(nil, args...)
	c.Stdout, c.Stderr = file, file
	ok(w.t, c.Start())
	file.Close()
	output = func() string { data, _ := os.ReadFile(file.Name()); return string(data) }
	w.until("等待代理", func() bool { return strings.Contains(output(), "代理仍在启动") })
	n := len(w.calls("hc get"))
	w.until("继续核对", func() bool { return len(w.calls("hc get")) > n+5 })
	w.expect(w.did("tab.close")+w.did("space.close") == closed)
	return c, output
}

// 登录 shell 启动很慢，期间前台不断变化。接入、同步和列出都不等它，也不误报。
// 关闭之前等代理运行起来，因为在那之前无法排除用户正在使用这个 shell。
func TestSlowLoginShell(t *testing.T) {
	w := newWorld(t)
	w.flag("slow-shell")
	w.remote(demo("a", "b"))
	id := w.mount()
	w.expect(w.mount() == id)
	w.expect(strings.Count(w.good("list"), "待连接") == 2, w.good("list"))
	w.foreground("rbenv", "/bin/bash", "rbenv", "init")
	w.remote(demo("a", "b", "c"))
	w.expect(strings.Contains(w.good("sync", "lab/demo"), "新增 1 · 移除 0"))
	w.expect(strings.Count(w.good("list"), "待连接") == 3)

	d := demo("a", "b", "c")
	d.Spaces[0].Tabs = d.Spaces[0].Tabs[1:]
	w.remote(d)
	c, done := w.untilStarting("sync", "lab/demo")
	w.foreground("zsh", "/bin/zsh", "-lic")
	w.foreground("hv")
	c.Wait()
	w.expect(c.ProcessState.Success() && strings.Contains(done(), "移除 1"), done())
	w.expect(w.layout() == "b=t103 c=t104", w.layout())
	w.foreground("zsh", "/bin/zsh", "-lic")
	c, done = w.untilStarting("unmount", "lab/demo")
	w.foreground("hv")
	c.Wait()
	w.expect(c.ProcessState.Success() && strings.Contains(done(), "已断开") && len(w.local()) == 0)
}

// hc 报告的前台程序有滞后。代理先确认自己已是前台，再留下运行过的标记。
func TestBridgeAnnouncesAfterForeground(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a"))
	id := w.mount()
	tb := w.local()[0].Tabs[0]
	var run []string
	w.own(tb.Terminals[0].Terminal, func(f facts) {
		for _, a := range f["argv"].([]any)[4:] {
			run = append(run, a.(string))
		}
		delete(f, "foreground")
	})
	marks := func() int { files, _ := filepath.Glob(w.home + "/.local/state/hv/*.state"); return len(files) }
	p := w.tty(90, 25)
	p.launch([]string{"TERM=dumb", "HC_TERMINAL_ID=" + tb.Terminals[0].Terminal}, run...)
	n := len(w.calls("hc get"))
	w.until("代理核对前台", func() bool { return len(w.calls("hc get")) > n+3 })
	w.expect(marks() == 0)
	w.expect(w.mount() == id)
	w.own(tb.Terminals[0].Terminal, func(f facts) { f["foreground"] = facts{"argv": run, "name": "hv", "pid": p.PID} })
	p.see("切换到此 Tab 自动连接")
	w.expect(marks() == 1)
	p.Send("\x03")
	p.see("回车重新连接")
	p.Send("\x04")
	p.finish(0)
}

// 等旧代理启动时中断同步，新代理已经在运行。它一直等到恢复完成，恢复也不受它影响。
func TestBridgeOutlastsInterruptedSync(t *testing.T) {
	w := newWorld(t)
	w.flag("slow-shell")
	w.remote(demo("a", "b"))
	w.mount()
	d := demo("a", "b", "c")
	d.Spaces[0].Tabs = d.Spaces[0].Tabs[1:]
	w.remote(d)
	c, _ := w.untilStarting("sync", "lab/demo")
	ok(t, c.Process.Signal(syscall.SIGINT))
	c.Wait()
	w.expect(c.ProcessState.ExitCode() == 130 && w.did("tab.close") == 0 && strings.Count(w.layout(), "=") == 3, w.layout())
	w.foreground("hv")
	p := w.bridge(1)
	p.see("请在别的终端运行 hv recover " + w.local()[0].ID)
	w.expect(strings.Contains(w.good("recover", w.local()[0].ID), "已恢复"))
	p.see("切换到此 Tab 自动连接")
	w.expect(w.layout() == "b=t103 c=t104" && w.did("tab.close") == 1, w.layout())
	w.good("sync", "lab/demo")
	p.Send("\x03")
	p.see("回车重新连接")
	p.Send("\x04")
	p.finish(0)
}

// 首次创建中途被强制结束时没有可以恢复的同步，代理提示断开，照做即可清理。
func TestBridgeAfterInterruptedMount(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	w.fault(appFault{Command: "tab.new", Kill: true})
	w.expect(w.hv("-m", "-s", "demo", "lab").code == -1 && w.layout() == "a=t102", w.layout())
	p := w.bridge(0)
	id := w.local()[0].ID
	p.see("请在别的终端运行 hv unmount " + id)
	w.expect(!strings.Contains(p.Output(), "hv recover"))
	w.bad(1, "未找到", "recover", id)
	w.good("unmount", id)
	w.expect(len(w.local()) == 0 && w.records() == nil)
}

// 等待期间可以中断，什么也不关闭。代理运行过之后，前台换成别的程序就不再是自己的。
func TestStartingIsNotReplaced(t *testing.T) {
	w := newWorld(t)
	w.flag("slow-shell")
	w.remote(demo("a"))
	id := w.mount()
	c, _ := w.untilStarting("unmount", id)
	ok(t, c.Process.Signal(syscall.SIGINT))
	c.Wait()
	w.expect(c.ProcessState.ExitCode() == 130 && w.did("space.close") == 0, c.ProcessState)
	// 代理一启动就留下标记，不等连接。
	w.foreground("hv")
	p := w.bridge(0)
	p.see("切换到此 Tab 自动连接")
	p.Send("\x03")
	p.see("回车重新连接")
	p.Send("\x04")
	p.finish(0)
	w.foreground("zsh", "/bin/zsh", "-li")
	w.bad(1, "拒绝关闭", "unmount", id)
	// 参数结尾与代理相同的 shell 也不是代理。
	w.own(w.local()[0].Tabs[0].Terminals[0].Terminal, func(f facts) { f["foreground"].(facts)["argv"] = f["argv"] })
	w.bad(1, "拒绝关闭", "unmount", id)
	w.remote(demo("a", "b"))
	w.bad(1, "拒绝关闭", "sync", "lab/demo")
	w.expect(w.did("space.close") == 0 && w.did("tab.close") == 0)
	// 启动参数不是这个代理的终端，从来不算启动中。
	files, _ := filepath.Glob(w.home + "/.local/state/hv/*.state")
	w.expect(len(files) == 1, files)
	ok(t, os.Remove(files[0]))
	w.own(w.local()[0].Tabs[0].Terminals[0].Terminal, func(f facts) { f["argv"] = []string{"/bin/zsh", "-lic"} })
	w.bad(1, "拒绝关闭", "unmount", id)
}

func TestBridge(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	w.mount("--idle", "1")
	w.focus(0)
	sshs := len(w.calls("ssh"))
	p := w.bridge(1)
	p.see("lab / demo / b · 切换到此 Tab 自动连接")
	w.until("核对焦点", func() bool { return len(w.calls("herdr-app ls")) > 8 })
	w.expect(len(w.calls("ssh")) == sshs && strings.Contains(w.good("list"), "b · 待连接"))
	w.focus(1)
	p.see("ATTACHED t2")
	w.until("已连接", func() bool { return strings.Contains(w.good("list"), "b · 已连接 t2") })
	// 在代理终端上标记来源，侧栏据此去重。
	tb := w.local()[0].Tabs[1]
	w.own(tb.Terminals[0].Terminal, func(f facts) {
		w.expect(f["labels"].(facts)["hv.mirror"] == "v1/"+demoSpace+"/"+demoTabs[1]+"/t2", f)
	})
	p.Send("~.")
	p.see("已脱离 · 回车重新连接")
	w.expect(strings.Contains(w.good("list"), "b · 已脱离"))
	p.Send("\r")
	p.see("ATTACHED t2")
	// 后台空闲后脱离，回到此 Tab 时自动重连。
	w.focus(0)
	p.see("后台空闲，已脱离")
	p.see("切换到此 Tab 自动连接")
	w.focus(1)
	p.see("ATTACHED t2")
	// 连接失败后留在原处，可以重试。
	p.Send("~.")
	p.see("回车重新连接")
	w.flag("hosts/lab/fail")
	p.Send("\r")
	p.see("connection refused")
	p.see("回车重新连接")
	w.expect(strings.Contains(w.good("list"), "b · 连接失败"))
	w.unflag("hosts/lab/fail")
	p.Send("\x03")
	p.see("已取消连接")
	p.see("回车重新连接")
	p.Send("\x04")
	p.finish(0)
	w.expect(strings.Contains(w.good("list"), "b · 状态待核实") || strings.Contains(w.good("list"), "b · 已脱离"))
	// 换了进程后，旧的状态不再可信。
	w.own(tb.Terminals[0].Terminal, func(f facts) { f["foreground"].(facts)["pid"] = 1 })
	w.expect(strings.Contains(w.good("list"), "b · 状态待核实"))
}

func TestBridgeObserves(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a"))
	w.mount("-o")
	w.focus(0)
	p := w.bridge(0)
	p.see("旁观 · q 脱离")
	p.see("PICTURE")
	p.Send("q")
	p.see("回车重新连接")
	p.Send("\x04")
	p.finish(0)
}

func TestBridgeChecksItsPlace(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a"))
	w.mount()
	argv := []string{}
	address := w.local()[0].Tabs[0].Terminals[0].Terminal
	w.own(address, func(f facts) {
		for _, a := range f["foreground"].(facts)["argv"].([]any) {
			argv = append(argv, a.(string))
		}
	})
	p := w.tty(90, 25)
	p.launch([]string{"TERM=dumb"}, argv...) // 不在登记的终端中
	p.see("本机映射已变化")
	p.finish(1)
	files, _ := filepath.Glob(w.home + "/.local/state/hv/*.state")
	w.expect(files == nil, files)
	// 已有不同来源的标记时保留原样，不妨碍连接。
	w.own(address, func(f facts) { f["labels"].(facts)["hv.mirror"] = "other" })
	w.focus(0)
	p = w.bridge(0)
	p.see("侧栏去重未启用")
	p.see("ATTACHED t1")
	w.expect(w.calls("hc label") == nil)
	p.Send("~.")
	p.see("回车重新连接")
	p.Send("\x04")
	p.finish(0)
	for _, key := range []string{"../x", strings.Repeat("0", 31), strings.Repeat("g", 32)} {
		if r := w.hv("--bridge", key, "0"); r.code != 1 || !strings.Contains(r.err, "无效映射 ID") {
			t.Error(key, r)
		}
	}
}

// 菜单显示本机映射的真实状态，操作的是用户看到的那一次映射。
func TestMenuShowsMappings(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	p := w.tty(90, 30)
	p.start("dumb", "lab")
	p.see(dumb)
	w.expect(strings.Contains(p.pick("1"), "连接整个 Space 到本地"))
	menu := p.pick("1")
	for _, part := range []string{"● 已连接 · 交互模式 · 2 Tabs", "打开本地 Space", "断开整个 Space", "同步远端 Tab", "待连接 · a"} {
		w.expect(strings.Contains(menu, part), menu)
	}
	selects := w.did("space.select")
	p.pick("1")
	w.expect(w.did("space.select") == selects+1)
	// 断开前确认，取消时保留。
	w.expect(strings.Contains(p.pick("2"), "断开 lab / demo？"))
	p.pick("1")
	p.pick("2")
	p.pick("0")
	w.expect(w.did("space.close") == 0)
	// 同步前先预览，取消时不作改动。
	d := demo("a", "b", "c")
	d.Terms["t1"]["created_ms"] = 200
	w.remote(d)
	news := w.did("tab.new")
	preview := p.pick("3")
	w.expect(strings.Contains(preview, "新增 2 · 关闭本地代理 1 a"), preview)
	p.pick("1")
	w.expect(w.did("tab.new") == news && w.did("tab.close") == 0)
	p.pick("3")
	w.expect(strings.Contains(p.pick("2"), "新增 2 · 移除 1 · 改名 0"))
	w.expect(len(w.local()[0].Tabs) == 3)
	// 确认框停留期间映射被断开并重建：不影响新的映射。
	p.pick("2")
	w.good("unmount", "lab/demo")
	w.mount()
	closes := w.did("space.close")
	w.expect(strings.Contains(p.pick("2"), "映射已变化") && w.did("space.close") == closes)
	p.pick("2")
	w.expect(strings.Contains(p.pick("2"), "已断开本地映射") && len(w.local()) == 0)
	p.quit()
	// 全屏菜单会随本机映射的变化自动更新。
	p = w.tty(90, 30)
	p.start("xterm", "lab")
	p.see(screen)
	w.mount()
	p.see("● 已连接")
	w.edit(func(s *state) { sp := s.Devices["local"].Spaces[1]; sp.Tabs = sp.Tabs[1:] })
	p.see("◐ 映射有变")
	p.Send("\x03")
	p.finish(0)
}

// 打开已经映射的终端时，切到对应的本机 Tab。
func TestRedirect(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	w.mount()
	target := w.local()[0].Tabs[1]
	p := w.tty(90, 25)
	p.start("dumb", "lab/demo/t2")
	p.see("已定位本地映射 Tab")
	p.finish(0)
	w.edit(func(s *state) {
		sp := s.Devices["local"].Spaces[1]
		w.expect(sp.Active && sp.Tabs[1].Active && !sp.Tabs[0].Active && sp.Tabs[1].ID == target.ID)
	})
	w.expect(w.attached() == 0)
	p = w.tty(90, 25)
	p.start("dumb", "-o", "lab/demo/t2") // 模式不同，直接连接
	p.see("PICTURE")
	p.Send("q")
	p.finish(0)
}

// 一个 Tab 有多个窗格时，只有当前接入的窗格相同才切过去。
func TestRedirectToTheSamePaneOnly(t *testing.T) {
	w := newWorld(t)
	d := demo("a", "b")
	d.Spaces[0].Tabs[0].Terminals = append(d.Spaces[0].Tabs[0].Terminals, d.Spaces[0].Tabs[1].Terminals...)
	d.Spaces[0].Tabs = d.Spaces[0].Tabs[:1]
	d.Terms["t2"]["labels"].(facts)["herdr.tab"] = demoTabs[0]
	w.remote(d)
	w.mount()
	w.focus(0)
	b := w.bridge(0)
	b.see("选择窗格")
	b.see(dumb)
	b.Send("1\r")
	b.see("ATTACHED t1")
	p := w.tty(90, 25)
	p.start("dumb", "lab/demo/t1")
	p.see("已定位本地映射 Tab")
	p.finish(0)
	p = w.tty(90, 25)
	p.start("dumb", "lab/demo/t2")
	p.see("ATTACHED t2")
	p.Send("~.")
	p.finish(0)
	b.Send("~.")
	b.see("回车重新连接")
	b.Send("\x04")
	b.finish(0)
}

func TestVisits(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	w.expect(strings.HasPrefix(w.good("-n", "lab/demo/t1"), "sp"))
	w.good("-n", "lab/demo/t2")
	w.good("-n", "-o", "lab/demo/t2")
	w.expect(w.layout() == "lab / demo / a / t1=t102 lab / demo / b / t2=t103 lab / demo / b / t2=t105", w.layout())
	w.expect(w.local()[0].Name == "↗ visits / 临时访问 · 交互" && w.local()[1].Name == "↗ visits / 临时访问 · 旁观")
	w.expect(strings.Contains(w.good("-n", "lab/demo/t1"), "已定位现有 Tab") && w.did("tab.new") == 1)
	w.bad(1, "不支持整组同步", "sync", w.local()[0].ID)
	// 临时访问同样标记真实来源。
	w.focus(0)
	p := w.bridge(0)
	p.see("ATTACHED t1")
	p.Send("~.")
	p.see("回车重新连接")
	p.Send("\x04")
	p.finish(0)
	w.expect(len(w.calls("hc label t102 hv.mirror=v1/"+demoSpace+"/"+demoTabs[0]+"/t1 --json")) == 1, w.calls("hc label"))
	w.good("unmount", w.local()[0].ID)
	w.expect(len(w.local()) == 1)
}

// 已登记的设备经 HC 连接映射，代理各自持有连接。没有 App 的 Core 不标记来源。
func TestMountRegisteredCore(t *testing.T) {
	w := newWorld(t)
	w.register("core")
	w.good("-m", "-s", "work", "lab")
	w.expect(w.trail() == "LOGIN LOGOUT" && len(w.local()[0].Tabs) == 5, w.trail(), w.layout())
	w.focus(0)
	p := w.bridge(0)
	p.see("ATTACHED")
	p.see("t1")
	w.expect(strings.HasSuffix(w.trail(), "LOGIN"))
	p.Send("~.")
	p.see("回车重新连接")
	w.until("释放", func() bool { return strings.HasSuffix(w.trail(), "LOGOUT") })
	p.Send("\x04")
	p.finish(0)
	w.expect(w.calls("hc label") == nil)
}

// 代理终端被关闭时，连接随之结束。
func TestBridgeHangup(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a"))
	w.mount()
	w.focus(0)
	p := w.bridge(0)
	p.see("ATTACHED t1")
	ok(t, syscall.Kill(p.PID, syscall.SIGHUP))
	p.finish(129)
}

// 记录格式由代理、菜单和恢复共同使用。
// 记录的各部分对不上时，说明是哪个文件，不改动它，也不改动本机的 Tab。
func TestDamagedRecordIsKept(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a", "b"))
	w.mount()
	file := w.records()[0]
	good, err := os.ReadFile(file)
	ok(t, err)
	layout := w.layout()
	for name, damage := range map[string]func(r map[string]any){
		"没有 Tab": func(r map[string]any) { r["tabs"] = []any{} },
		"Tab 为空": func(r map[string]any) { r["tabs"].([]any)[1] = []any{} },
		"下标为负":   func(r map[string]any) { r["created"].([]any)[0].(map[string]any)["index"] = -1 },
		"下标重复":   func(r map[string]any) { r["created"].([]any)[1].(map[string]any)["index"] = 0 },
		"没有代理":   func(r map[string]any) { r["created"] = []any{} },
		"编号不符":   func(r map[string]any) { r["key"] = strings.Repeat("0", 32) },
		"没有恢复数据": func(r map[string]any) { r["pending"] = map[string]any{"phase": "prepare"} },
		"不认识的阶段": func(r map[string]any) { r["pending"] = map[string]any{"phase": "x", "before": clone(r)} },
		"移除项越界": func(r map[string]any) {
			r["pending"] = map[string]any{"phase": "commit", "before": clone(r), "order": []string{"x"}, "obsolete": []any{map[string]any{"index": 9}}}
		},
	} {
		var r map[string]any
		ok(t, json.Unmarshal(good, &r))
		damage(r)
		w.write(file, string(encode(r)))
		for _, args := range [][]string{{"sync", "lab/demo"}, {"recover", "lab/demo"}, {"unmount", "lab/demo"}} {
			got := w.hv(args...)
			now, err := os.ReadFile(file)
			ok(t, err)
			w.expect(got.code == 1 && strings.Contains(got.err, "已损坏") && string(now) == string(encode(r)) && w.layout() == layout, name, args, got)
		}
	}
	w.write(file, string(good))
	w.good("unmount", "lab/demo")
}

// 恢复数据被改动后，在关闭或调整任何 Tab 之前停止。
func TestDamagedRecoveryTouchesNothing(t *testing.T) {
	type object = map[string]any
	item := func(v any, n int) object { return v.([]any)[n].(object) }
	for phase, cases := range map[string]map[string]func(r, j object){
		"commit": {
			"移除项指向保留的 Tab": func(_, j object) { item(j["obsolete"], 0)["tab"] = j["order"].([]any)[0] },
			"移除项的终端不符":     func(_, j object) { item(j["obsolete"], 0)["terminal"] = "t999" },
			"移除项的下标不符":     func(_, j object) { item(j["obsolete"], 0)["index"] = 1 },
			"移除项重复":        func(_, j object) { j["obsolete"] = []any{item(j["obsolete"], 0), item(j["obsolete"], 0)} },
			"移除项丢失":        func(_, j object) { j["obsolete"] = []any{} },
			"顺序缺少":         func(_, j object) { j["order"] = []any{} },
			"顺序含移除项":       func(_, j object) { j["order"] = []any{item(j["obsolete"], 0)["tab"]} },
			"顺序含未知 Tab":    func(_, j object) { j["order"] = append(j["order"].([]any), "x") },
			"代理共用 Tab":     func(r, _ object) { item(r["created"], 0)["tab"] = item(r["created"], 1)["tab"] },
			"代理共用终端":       func(r, _ object) { item(r["created"], 0)["terminal"] = item(r["created"], 1)["terminal"] },
		},
		"prepare": {
			"原有代理不符":     func(_, j object) { item(j["before"].(object)["created"], 0)["tab"] = "x" },
			"原布局含未知 Tab": func(_, j object) { item(j["original"], 0)["id"] = "x" },
			"原布局重复":      func(_, j object) { item(j["original"], 0)["id"] = item(j["original"], 1)["id"] },
		},
	} {
		t.Run(phase, func(t *testing.T) {
			w := newWorld(t)
			w.remote(demo("a", "b"))
			w.mount()
			file := w.records()[0]
			if phase == "commit" {
				d := demo("a", "b")
				d.Spaces[0].Tabs = d.Spaces[0].Tabs[1:]
				w.remote(d)
				w.fault(appFault{Command: "tab.close"})
				w.bad(1, "hv recover", "sync", "lab/demo")
			} else {
				w.remote(demo("a", "b", "c"))
				w.fault(appFault{Command: "tab.new", Kill: true})
				w.expect(w.hv("sync", "lab/demo").code == -1)
			}
			good, err := os.ReadFile(file)
			ok(t, err)
			layout, writes := w.layout(), len(w.calls("herdr-app do"))
			for name, damage := range cases {
				var r object
				ok(t, json.Unmarshal(good, &r))
				w.expect(r["pending"].(object)["phase"] == phase, string(good))
				damage(r, r["pending"].(object))
				w.write(file, string(encode(r)))
				got := w.hv("recover", "lab/demo")
				now, err := os.ReadFile(file)
				ok(t, err)
				w.expect(got.code == 1 && strings.Contains(got.err, "已损坏") && string(now) == string(encode(r)), name, got)
				w.expect(w.layout() == layout && len(w.calls("herdr-app do")) == writes, name, w.layout())
			}
			w.write(file, string(good))
			w.good("recover", "lab/demo")
		})
	}
}

func clone(r map[string]any) (c map[string]any) { must(json.Unmarshal(encode(r), &c)); return }

func TestRecordFormat(t *testing.T) {
	w := newWorld(t)
	w.remote(demo("a"))
	id := w.mount("--idle", "60")
	w.expect(len(w.records()) == 1)
	data, err := os.ReadFile(w.records()[0])
	ok(t, err)
	var r map[string]any
	ok(t, json.Unmarshal(data, &r))
	key := strings.TrimSuffix(filepath.Base(w.records()[0]), ".json")
	w.expect(r["key"] == key && r["local"] == id && r["host"] == "lab" && r["origin"] == localCore && r["sid"] == demoSpace && r["name"] == "demo" &&
		r["observe"] == false && r["ready"] == true && number(r["idle"]) == 60 && r["visits"] == false, string(data))
	item := r["created"].([]any)[0].(map[string]any)
	w.expect(item["tab"] == w.local()[0].Tabs[0].ID && number(item["index"]) == 0 && number(item["created_ms"]) == 100, item)
	row := r["tabs"].([]any)[0].([]any)[0].(map[string]any)
	w.expect(row["address"] == "t1" && len(row["token"].(string)) == 64 && row["tab_id"] == demoTabs[0] && !strings.Contains(string(data), "private-arg"), row)
	info, err := os.Stat(w.home + "/.local/state/hv")
	ok(t, err)
	w.expect(info.Mode().Perm() == 0o700, info.Mode())
	w.expect(!strings.Contains(names(w.home+"/.local/state/hv"), "tmp"))
}
