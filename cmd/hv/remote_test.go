package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

// 选项名称必须完整，不认识的按用法错误处理。
func TestOptionsMustBeComplete(t *testing.T) {
	w := newWorld(t)
	for _, line := range []string{"--ssh lab", "--obs lab", "--pee lab", "exec --time 3 lab -- true", "connect --id 3 lab", "add --dry lab", "-p --json=1 lab", "-s", "add --name"} {
		w.bad(2, "^用法：.*\nhv: ", strings.Fields(line)...)
	}
	w.expect(w.calls("") == nil)
	// 选项可以连写、用等号，也可以放在主机之后。
	w.expect(w.list("lab", "-ssp2") == "t3" && w.list("--space=sp2", "lab") == "t3" && strings.Contains(w.good("-pssp2", "lab"), "t3"))
}

// 目标机没有 hc 或 Core 没有运行时说明原因，不代为启动。目标机不需要 Python。
func TestRemoteRequirements(t *testing.T) {
	w := newWorld(t)
	d := *sample()
	far := w.device("off", &d)
	w.probeable("off", false)
	w.bad(1, "目标机的 Herdr Core 没有运行", "-p", "off")
	w.expect(w.calls("hc connect") == nil)
	w.probeable("off", true)
	w.expect(w.list("off") == "t1 t3 t2")
	// 清单读取之后才停止。
	p := w.tty(90, 25)
	p.start("dumb", "off")
	p.see(dumb)
	w.probeable("off", false)
	w.expect(strings.Contains(p.pick("3"), "没有运行") && w.attached() == 0)
	ok(t, os.Remove(far+"/.local/bin/hc"))
	w.expect(strings.Contains(p.pick("3"), "找不到 hc") && w.attached() == 0)
	p.quit()
}

// 远端的登录 shell 各不相同，参数中的空格、引号、换行和特殊字符都要原样到达。
func TestRemoteLoginShells(t *testing.T) {
	odd := []string{"codex", "--x", "a b", "it's", `"q"`, `back\slash\\n`, "两\n行", "!bang !!", "$HOME `id` $(id)", "-n", "", "*", "~", "%s %d", "#x", "\t", "é🙂", "a;b&c|d<e>f", "{}[]:,"}
	shells := []string{"sh", "bash", "dash", "zsh", "ksh", "csh", "tcsh", "fish"}
	for _, name := range shells {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.env = append(w.env, "FAKE_SHELL="+path)
			w.edit(lab(func(d *device) {
				fg := d.Terms["t1"]["foreground"].(facts)
				fg["argv"], fg["name"] = odd, "-odd 'na\"me\\"
				d.Spaces[0].Name = "-o 空 格'\"\n!x"
				d.Spaces[0].Tabs[0].Terminals[0].Pane = "p '\"\\ 1"
			}))
			w.expect(strings.Contains(w.good("-p", "lab/sp1/t1"), "SNAPSHOT t1"))
			p := w.tty(90, 25)
			p.start("dumb", "lab")
			p.see(dumb)
			p.Send("3\r")
			p.see("ATTACHED t1")
			p.leave()
			// 只差一个字符也要拒绝。
			w.edit(lab(func(d *device) { d.Terms["t1"]["foreground"].(facts)["argv"].([]any)[9] = "-N" }))
			w.expect(strings.Contains(p.pick("3"), "重选") && w.attached() == 1)
			p.quit()
			p = w.tty(90, 25)
			p.start("dumb", "-o", "lab/sp1/t1")
			p.see("PICTURE")
			p.Send("q")
			p.finish(0)
		})
	}
}

// 旁观只用一个 SSH 连接。不再能跟踪尺寸时继续显示并说明，不留下进程。
func TestObserveWithoutSizeTracking(t *testing.T) {
	each(t, func(t *testing.T, w *world, kind string) {
		p := w.tty(90, 25)
		p.start("dumb", "-o", "lab/sp2/t3")
		p.see("PICTURE")
		if kind == "ssh" {
			w.expect(len(w.calls("ssh")) == 2, "清单和旁观各一次")
		}
		w.flag("events-drop")
		p.see("已无法跟踪远端尺寸")
		w.flag("redraw")
		p.see("PICTURE")
		p.Send("q")
		p.finish(0)
	})
}

// 旁观的各个进程逐一被强制结束时，界面都能说明并退出，不留下其他进程。
func TestObserveSurvivesKilledParts(t *testing.T) {
	each(t, func(t *testing.T, w *world, _ string) {
		p := w.tty(90, 25)
		p.start("dumb", "-o", "lab/sp2/t3")
		p.see("PICTURE")
		for _, e := range w.events() {
			if e.Prog == "hc" && e.Args[0] == "attach" {
				ok(t, syscall.Kill(e.PID, syscall.SIGKILL))
			}
		}
		p.see("hv: ")
		p.finish(1)
	})
}
