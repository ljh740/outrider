package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ljh740/outrider/internal/testkit"
)

// 测试程序以 hc、herdr-app 或 ssh 为名启动时充当替身。状态都在 FAKE 目录，不连接任何真实主机或 Core。
func TestMain(m *testing.M) {
	name := filepath.Base(os.Args[0])
	if dir := os.Getenv("FAKE_HC"); dir != "" && name == "hc" {
		os.Exit(leaseHC(dir, os.Args[1:]))
	}
	if run, ok := map[string]func(*fake, []string) int{"hc": fakeHC, "herdr-app": fakeApp, "ssh": fakeSSH}[name]; ok {
		f := &fake{dir: os.Getenv("FAKE"), side: os.Getenv("FAKE_SIDE")}
		f.log(name, os.Args[1:])
		os.Exit(run(f, os.Args[1:]))
	}
	os.Exit(testkit.Main(m, "hv"))
}

const (
	localCore = "aaaaaaaaaaaaaaaa"
	farCore   = "bbbbbbbbbbbbbbbb"
)

type machine struct {
	Name      string  `json:"name"`
	ID        string  `json:"id"`
	State     string  `json:"state"`
	Temporary bool    `json:"temporary"`
	Target    string  `json:"target"`
	Via       bool    `json:"via"`
	Session   *string `json:"session"`
}

type pane struct {
	Terminal string  `json:"terminal"`
	Pane     string  `json:"pane"`
	Name     *string `json:"name"`
}

type tab struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Active    bool   `json:"active"`
	Terminals []pane `json:"terminals"`
}

type space struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Machine *string `json:"machine"`
	Active  bool    `json:"active"`
	Tabs    []*tab  `json:"tabs"`
}

type facts = map[string]any

// device 是一台机器上的 Core 和 App。
type device struct {
	Core   string
	Spaces []*space
	Terms  map[string]facts
}

func (d *device) addresses() []string {
	all := []string{}
	for a := range d.Terms {
		all = append(all, a)
	}
	slices.SortFunc(all, func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	return all
}

type state struct {
	Machines []machine
	Devices  map[string]*device // 键为 SSH 名称，本机为 local
	Serial   int
}

type fake struct{ dir, side string }

func (f *fake) has(name string) bool {
	_, err := os.Stat(filepath.Join(f.dir, name))
	return err == nil
}

// edit 在锁内读取并更新状态。测试和各替身进程都经过这里。
func (f *fake) edit(change func(*state)) {
	lock, err := os.OpenFile(filepath.Join(f.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	must(err)
	defer lock.Close()
	must(syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	file := filepath.Join(f.dir, "state.json")
	data, err := os.ReadFile(file)
	must(err)
	var s state
	must(json.Unmarshal(data, &s))
	change(&s)
	after := encode(s)
	if string(after) != string(data) {
		must(os.WriteFile(file, after, 0o600))
	}
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

// encode 与 hc 一致：键按字母排序，不转义 < > &。
func encode(v any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	must(e.Encode(v))
	return bytes.TrimSpace(b.Bytes())
}

type event struct {
	Prog string
	Side string
	Args []string
	PID  int
}

func (f *fake) log(prog string, args []string) {
	file, err := os.OpenFile(filepath.Join(f.dir, "events"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	must(err)
	defer file.Close()
	_, err = file.Write(append(encode(event{prog, f.side, args, os.Getpid()}), '\n'))
	must(err)
}

func put(v any) int { os.Stdout.Write(append(encode(v), '\n')); return 0 }

func refuse(kind, message string) int {
	os.Stderr.Write(append(encode(facts{"error": facts{"kind": kind, "message": message}}), '\n'))
	return 1
}

// wait 停到测试删除 name。测试中途失败时不无限期留下进程。
func (f *fake) wait(name string) {
	for end := time.Now().Add(25 * time.Second); f.has(name); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			os.Exit(75)
		}
	}
}

// pausing 让第 n 次同名调用停住，n 由测试写在 pause-<名称> 中。停住期间存在 held-<名称>。
func (f *fake) pausing(name string) {
	held := false
	f.edit(func(*state) {
		file := filepath.Join(f.dir, "pause-"+name)
		data, err := os.ReadFile(file)
		if err != nil {
			return
		}
		n, _ := strconv.Atoi(string(data))
		if held = n <= 1; held {
			must(os.Rename(file, filepath.Join(f.dir, "held-"+name)))
		} else {
			must(os.WriteFile(file, []byte(strconv.Itoa(n-1)), 0o600))
		}
	})
	if held {
		f.wait("held-" + name)
	}
}

// find 返回 address 指向的机器和终端。name/t1 指向已连接的另一台机器。
func (f *fake) find(s *state, address string) (*device, string, string) {
	name, bare, remote := strings.Cut(address, "/")
	if !remote {
		return s.Devices[f.side], address, ""
	}
	for _, m := range s.Machines {
		if m.Name == name && m.State == "connected" {
			return s.Devices[m.Target], bare, name + "/"
		}
	}
	return nil, "", ""
}

func (f *fake) get(address string) (t facts) {
	f.edit(func(s *state) {
		if d, bare, prefix := f.find(s, address); d != nil && d.Terms[bare] != nil {
			t = maps.Clone(d.Terms[bare])
			t["address"] = prefix + t["address"].(string)
		}
	})
	return t
}

func (f *fake) list(all bool) (terms []facts, machines []machine) {
	terms, machines = []facts{}, []machine{}
	f.edit(func(s *state) {
		add := func(d *device, prefix string) {
			for _, a := range d.addresses() {
				if t := maps.Clone(d.Terms[a]); all || t["state"] == "live" {
					t["address"] = prefix + a
					terms = append(terms, t)
				}
			}
		}
		add(s.Devices[f.side], "")
		if f.side != "local" {
			return
		}
		machines = append(machines, s.Machines...)
		for _, m := range s.Machines {
			if d := s.Devices[m.Target]; d != nil && m.State == "connected" {
				add(d, m.Name+"/")
			}
		}
	})
	return
}

func fakeHC(f *fake, args []string) int {
	call := strings.Join(args, " ")
	tail := args[len(args)-1]
	switch {
	case call == "server status --json":
		if f.has("no-core-" + f.side) {
			return refuse("unavailable", "core is not running")
		}
		return f.put("hc server status", facts{"core": facts{"id": f.core(), "name": "x * y"}})
	case call == "machine ls --json":
		f.pausing("ls")
		_, ms := f.list(false)
		return f.put("hc machine ls", facts{"machines": ms})
	case strings.HasPrefix(call, "machine add --temp --name ") && len(args) == 7 && args[5] == "--json":
		if f.has("add-fail") {
			return refuse("unreachable", "cannot reach "+args[6]+": timed out")
		}
		f.edit(func(s *state) {
			id := ""
			if d := s.Devices[args[6]]; d != nil {
				id = d.Core
			}
			s.Machines = append(s.Machines, machine{Name: args[4], ID: id, State: "connected", Temporary: true, Target: args[6]})
		})
		return put(facts{})
	case strings.HasPrefix(call, "machine rm ") && len(args) == 4:
		if f.has("rm-fail") {
			return 1
		}
		f.edit(func(s *state) {
			s.Machines = slices.DeleteFunc(s.Machines, func(m machine) bool { return m.Name == args[2] })
		})
		return put(facts{})
	case call == "ls --json":
		terms, _ := f.list(false)
		for i, t := range terms {
			terms[i] = testkit.HCList(t)
		}
		return f.put("hc ls", facts{"terminals": terms, "hidden_finished": 0})
	case call == "connect":
		if f.has("no-core-" + f.side) {
			return refuse("unavailable", "core is not running")
		}
		in := bufio.NewScanner(os.Stdin)
		for in.Scan() {
			var q struct {
				ID     int
				Method string
			}
			must(json.Unmarshal(in.Bytes(), &q))
			var result any
			switch q.Method {
			case "server.status":
				result = facts{"core": facts{"id": f.core()}}
			case "terminal.list":
				terms, ms := f.list(false)
				result = facts{"terminals": terms, "machines": ms, "hidden_finished": 0}
				f.check("terminal.list", result)
			}
			put(facts{"id": q.ID, "jsonrpc": "2.0", "result": result})
		}
		return 0
	case args[0] == "get" && len(args) == 3 && args[2] == "--json":
		f.pausing("get")
		if t := f.get(args[1]); t != nil {
			return f.put("hc get", t)
		}
		return refuse("not_found", "no such terminal")
	case args[0] == "label" && len(args) == 4:
		k, v, _ := strings.Cut(args[2], "=")
		f.edit(func(s *state) {
			d, bare, _ := f.find(s, args[1])
			d.Terms[bare]["labels"].(map[string]any)[k] = v
		})
		return put(facts{})
	case args[0] == "read":
		if args[1] == "--lines" {
			fmt.Println("OUTPUT of " + tail)
			return 0
		}
		return put(facts{"text": "SNAPSHOT " + args[1] + " " + strings.Repeat("宽", 70) + "END", "complete": true, "how": "screen", "why": nil})
	case args[0] == "wait":
		t := f.get(args[1])
		return put(facts{"address": args[1], "state": t["state"], "waited": true})
	case args[0] == "file":
		fmt.Println("FILE " + tail)
		return 0
	case args[0] == "run":
		machine := args[2]
		var address string
		f.edit(func(s *state) {
			d, _, prefix := f.find(s, machine+"/t1")
			s.Serial++
			bare := "t" + strconv.Itoa(50+s.Serial)
			d.Terms[bare] = facts{"address": bare, "state": "live", "created_ms": 7000 + s.Serial, "exit_code": nil, "signal": nil, "cols": 80, "rows": 24}
			address = prefix + bare
		})
		if f.has("run-lost") {
			address = "elsewhere/t1"
		}
		return put(facts{"address": address})
	case args[0] == "exec":
		return f.exec(args[1:])
	case args[0] == "attach":
		return f.attach(args[1:])
	case args[0] == "events":
		return f.events(args[2])
	}
	return f.unexpected()
}

// check 要求输出与真实程序的类型相同。
func (f *fake) check(kind string, v any) {
	if err := testkit.Herdr(kind, v); err != nil {
		f.log("unexpected", []string{err.Error()})
	}
}

func (f *fake) put(kind string, v any) int { f.check(kind, v); return put(v) }

func (f *fake) unexpected() int { f.log("unexpected", os.Args); return 64 }

func (f *fake) core() (id string) {
	f.edit(func(s *state) { id = s.Devices[f.side].Core })
	return
}

// run 在目标机的环境中执行程序，shell 为空时直接执行。
func (f *fake) run(host, shell string, argv []string, in io.Reader) int {
	far := filepath.Join(f.dir, "hosts", host)
	if shell != "" {
		argv = []string{shell, "-c", argv[0]}
	} else if p := far + "/.local/bin/" + argv[0]; !strings.Contains(argv[0], "/") {
		if _, err := os.Stat(p); err == nil {
			argv = append([]string{p}, argv[1:]...)
		}
	}
	c := exec.Command(argv[0], argv[1:]...)
	path := "/usr/bin:/bin"
	if _, err := os.Stat(far + "/only"); err == nil {
		path = far + "/only"
	}
	c.Env = append([]string{"HOME=" + far, "PATH=" + path, "FAKE=" + f.dir, "FAKE_SIDE=" + host, "TERM=" + os.Getenv("TERM"), testkit.MarkEnv + "=" + os.Getenv(testkit.MarkEnv)}, quiet...)
	c.Dir, c.Stdout, c.Stderr = far, os.Stdout, os.Stderr
	relay := func() {}
	if shell != "" { // 由 ssh 启动：转告窗口变化，连接断开时挂断
		winch := make(chan os.Signal, 1)
		signal.Notify(winch, syscall.SIGWINCH)
		tty := false
		if _, err := unix.IoctlGetTermios(0, getTermios); err != nil {
			pipe, err := c.StdinPipe()
			must(err)
			go func() { io.Copy(pipe, in); pipe.Close() }()
			c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // 与 sshd 一样独立成组
		} else {
			c.Stdin, tty = in, true
		}
		relay = func() { f.relay(c, winch, tty) }
	} else {
		c.Stdin = in
	}
	if err := c.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 127
	}
	testkit.Note(filepath.Dir(f.dir), c.Process.Pid)
	go relay()
	c.Wait()
	if s := c.ProcessState.Sys().(syscall.WaitStatus); s.Signaled() {
		return 128 + int(s.Signal())
	}
	return c.ProcessState.ExitCode()
}

func (f *fake) relay(c *exec.Cmd, winch chan os.Signal, tty bool) {
	for {
		select {
		case <-winch:
			c.Process.Signal(syscall.SIGWINCH)
		case <-time.After(10 * time.Millisecond):
			if f.has("drop-all") {
				if tty { // 没有伪终端时远端只会发现标准输入结束
					c.Process.Signal(syscall.SIGHUP)
				}
				os.Exit(255)
			}
		}
	}
}

func (f *fake) exec(args []string) int {
	n := slices.Index(args, "--")
	flags, argv := args[:n], args[n+1:]
	var in io.Reader
	if slices.Contains(flags, "-i") {
		in = os.Stdin
	}
	host := ""
	f.edit(func(s *state) {
		for _, m := range s.Machines {
			if m.Name == flags[1] && m.State == "connected" {
				host = m.Target
			}
		}
	})
	if host == "" {
		return refuse("unreachable", "machine is not connected")
	}
	f.pausing("exec")
	f.log("EXEC", argv)
	if f.has("exec-fails") {
		return 7
	}
	if slices.Contains(flags, "--json") {
		return put(facts{"code": 0, "flags": flags})
	}
	return f.run(host, "", argv, in)
}

// attach 模拟终端接入：交互时回显按键并报告尺寸，旁观时绘制一屏彩色内容。
func (f *fake) attach(args []string) int {
	observe := args[0] == "--observe"
	target := args[len(args)-1]
	if observe {
		return f.observe(target) // 与 hc 一致，不要求终端
	}
	saved, err := unix.IoctlGetTermios(0, getTermios)
	if err != nil {
		return f.unexpected()
	}
	raw := *saved
	raw.Lflag &^= unix.ICANON | unix.ECHO | unix.ISIG
	raw.Oflag &^= unix.OPOST
	raw.Iflag &^= unix.ICRNL
	must(unix.IoctlSetTermios(0, setTermios, &raw))
	cols, rows := termSize()
	f.log("SIZE", []string{strconv.Itoa(cols), strconv.Itoa(rows)})
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	go func() {
		for range winch {
			if c, r := termSize(); c != cols || r != rows {
				cols, rows = c, r
				fmt.Printf("SIZE %d %d\r\n", cols, rows)
			}
		}
	}()
	fmt.Printf("ATTACHED %s\r\n", target)
	if f.has("disconnect") {
		return 23
	}
	for b := make([]byte, 1); ; {
		if n, _ := os.Stdin.Read(b); n == 0 {
			return 1
		}
		f.log("KEY", []string{strconv.Itoa(int(b[0]))})
		if b[0] == 28 {
			f.log("DETACHED", []string{target})
			return 0
		}
		os.Stdout.Write(b)
	}
}

// observe 与 hc 一致：画面大小只取决于远端，尺寸变化后清屏重画，与旁观端的窗口无关。
func (f *fake) observe(target string) int {
	size := func() (int, int) {
		t := f.get(target)
		if t == nil || t["state"] != "live" {
			fmt.Printf("\r\n[%s finished]\r\n", target)
			os.Exit(0)
		}
		return number(t["cols"]), number(t["rows"])
	}
	draw := func(cols, rows int) {
		text := fmt.Sprintf("\x1b[2J\x1b[H\x1b]0;标题不应显示\x07\x1b[31mPICTURE\x1b[0m %s %dx%d\x1b[2;1H\x1b[1;44m中文\x1b[0m", target, cols, rows)
		if cols > 40 {
			text += fmt.Sprintf("\x1b[3;%dHEND", cols-2)
		}
		if _, err := os.Stdout.WriteString(text); err != nil {
			os.Exit(1)
		}
	}
	cols, rows := size()
	draw(cols, rows)
	go func() { // 旁观端不应收到任何按键
		for b := make([]byte, 64); ; {
			n, err := os.Stdin.Read(b)
			if n > 0 {
				f.log("KEY", []string{string(b[:n])})
			}
			if err != nil && err != io.EOF {
				os.Exit(1) // 终端已经挂断
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		time.Sleep(10 * time.Millisecond)
		if c, r := size(); c != cols || r != rows {
			cols, rows = c, r
			draw(cols, rows)
		}
		if f.has("redraw") {
			os.Remove(filepath.Join(f.dir, "redraw"))
			draw(cols, rows)
		}
	}
}

// events 先给出现状，再在尺寸变化时逐条报告。
func (f *fake) events(target string) int {
	now := f.get(target)
	if now == nil {
		return refuse("not_found", "no such terminal")
	}
	put(facts{"terminals": []facts{now}})
	for {
		time.Sleep(10 * time.Millisecond)
		if f.has("events-drop") {
			return 1
		}
		t := f.get(target)
		if t == nil || t["state"] != "live" {
			return put(facts{"method": "event", "params": facts{"type": "finished", "terminal": target}})
		}
		if t["cols"] != now["cols"] || t["rows"] != now["rows"] {
			now = t
			if _, err := os.Stdout.Write(append(encode(facts{"method": "event", "params": facts{"type": "size", "terminal": target, "data": facts{"cols": t["cols"], "rows": t["rows"]}}}), '\n')); err != nil {
				return 1
			}
		}
	}
}

func termSize() (int, int) {
	w, err := unix.IoctlGetWinsize(0, unix.TIOCGWINSZ)
	must(err)
	return int(w.Col), int(w.Row)
}

type appFault struct {
	Command string
	Skip    int  // 放行的次数
	After   bool // 操作已生效，只丢失回执
	Kill    bool // 强制结束调用者，模拟中途断电或被杀
}

func fakeApp(f *fake, args []string) int {
	if len(args) == 1 && args[0] == "ls" {
		if f.has("app-closed-" + f.side) {
			return refuse("unavailable", "the app is not running")
		}
		var out []byte
		f.edit(func(s *state) {
			out, _ = json.MarshalIndent(facts{"spaces": s.Devices[f.side].Spaces, "recent": []any{}}, "", "  ")
		})
		f.check("herdr-app ls", json.RawMessage(out))
		fmt.Println(string(out))
		return 0
	}
	if len(args) != 3 || args[0] != "do" {
		return f.unexpected()
	}
	var o struct {
		ID, Space, Name, Tab, Folder, Machine string
		Argv                                  []string
		Focus, Confirmed                      bool
		Index                                 int
	}
	must(json.Unmarshal([]byte(args[2]), &o))
	lost, kill := false, false
	if data, err := os.ReadFile(filepath.Join(f.dir, "app-fault")); err == nil {
		var fault appFault
		must(json.Unmarshal(data, &fault))
		if fault.Command == args[1] || fault.Command == "" {
			if fault.Skip--; fault.Skip < 0 {
				os.Remove(filepath.Join(f.dir, "app-fault"))
				lost, kill = fault.After, fault.Kill
				if kill && !lost {
					syscall.Kill(os.Getppid(), syscall.SIGKILL)
				}
				if !lost {
					return refuse("failed", "创建失败")
				}
			} else {
				must(os.WriteFile(filepath.Join(f.dir, "app-fault"), encode(fault), 0o600))
			}
		}
	}
	result := any(facts{"ok": true})
	code := 0
	f.edit(func(s *state) {
		d := s.Devices[f.side]
		at := func(id string) (*space, int) {
			for _, sp := range d.Spaces {
				if n := slices.IndexFunc(sp.Tabs, func(t *tab) bool { return t.ID == id }); n >= 0 {
					return sp, n
				}
			}
			return nil, 0
		}
		create := func(sp *space, title string) {
			s.Serial++
			address, id := "t"+strconv.Itoa(100+s.Serial), fmt.Sprintf("tb%032x", s.Serial)
			sp.Tabs = append(sp.Tabs, &tab{ID: id, Name: title, Terminals: []pane{{Terminal: address, Pane: "p" + address}}})
			d.Terms[address] = terminal(address, sp.ID, id, "hv", o.Argv...)
			// App 经登录 shell 启动程序。启动脚本运行期间，前台是它或脚本中的其他程序。
			d.Terms[address]["argv"] = append([]string{"/bin/zsh", "-lic", `"$@"; exec "$0" -li`, "/bin/zsh"}, o.Argv...)
			if f.has("slow-shell") {
				d.Terms[address]["foreground"] = facts{"argv": d.Terms[address]["argv"], "cwd": "/", "name": "zsh", "pid": 24}
			}
			result = facts{"space": sp.ID, "tab": id, "terminal": address}
		}
		switch sp, n := at(o.ID); args[1] {
		case "space.new":
			s.Serial++
			made := &space{ID: fmt.Sprintf("sp%032x", s.Serial), Name: o.Name}
			d.Spaces = append(d.Spaces, made)
			create(made, o.Tab)
		case "tab.new":
			create(d.Spaces[slices.IndexFunc(d.Spaces, func(x *space) bool { return x.ID == o.Space })], o.Name)
		case "space.select":
			for _, x := range d.Spaces {
				x.Active = x.ID == o.ID
			}
		case "tab.select":
			for _, x := range sp.Tabs {
				x.Active = x.ID == o.ID
			}
		case "space.rename":
			d.Spaces[slices.IndexFunc(d.Spaces, func(x *space) bool { return x.ID == o.ID })].Name = o.Name
		case "tab.rename":
			sp.Tabs[n].Name = o.Name
		case "tab.move":
			moved := sp.Tabs[n]
			sp.Tabs = slices.Insert(slices.Delete(sp.Tabs, n, n+1), o.Index-1, moved)
		case "tab.close":
			for _, p := range sp.Tabs[n].Terminals {
				delete(d.Terms, p.Terminal)
			}
			sp.Tabs = slices.Delete(sp.Tabs, n, n+1)
		case "space.close":
			i := slices.IndexFunc(d.Spaces, func(x *space) bool { return x.ID == o.ID })
			for _, t := range d.Spaces[i].Tabs {
				for _, p := range t.Terminals {
					delete(d.Terms, p.Terminal)
				}
			}
			d.Spaces = slices.Delete(d.Spaces, i, i+1)
		default:
			code = 64
		}
	})
	if code != 0 {
		return f.unexpected()
	}
	if kill {
		syscall.Kill(os.Getppid(), syscall.SIGKILL)
	}
	if lost {
		return refuse("timeout", "回执丢失")
	}
	return put(result)
}

var octal = regexp.MustCompile(`\\0[0-7]{3}`)

func fakeSSH(f *fake, args []string) int {
	host, command := args[len(args)-2], args[len(args)-1]
	// 本机的其他用户能看到 ssh 的参数，其中不能有远端程序的参数，编码后也不行。
	plain := octal.ReplaceAllStringFunc(command, func(s string) string {
		c, _ := strconv.ParseUint(s[2:], 8, 8)
		return string([]byte{byte(c)})
	})
	if strings.Contains(plain, "private-arg") {
		return f.unexpected()
	}
	tty := args[0] == "-tt"
	_, err := unix.IoctlGetTermios(0, getTermios)
	if args[len(args)-3] != "--" || tty != (err == nil) {
		return f.unexpected()
	}
	// 测试借此在连接期间改动现场。
	if data, err := os.ReadFile(filepath.Join(f.dir, "on-ssh")); err == nil {
		must(exec.Command("/bin/sh", "-c", string(data)).Run())
	}
	fail := func(text string) int { fmt.Fprintln(os.Stderr, text); return 255 }
	if f.has("hosts/" + host + "/fail") {
		return fail("fake \x1b[2Jconnection\u202e refused")
	}
	if tty && f.has("network-loss") {
		os.Remove(filepath.Join(f.dir, "network-loss"))
		return fail("Connection reset by peer")
	}
	if tty && f.has("auth-failure") {
		return fail("Permission denied")
	}
	if tty && f.has("stall") {
		f.log("WAITING", nil)
		f.wait("stall")
	}
	if !f.has("hosts/" + host) {
		return fail("ssh: Could not resolve hostname " + host)
	}
	// 与 sshd 一样交给登录 shell 执行。连接断开时挂断会话，标准输入随之结束。
	shell := os.Getenv("FAKE_SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	if f.has("banner") {
		fmt.Println("欢迎登录")
	}
	code := f.run(host, shell, []string{command}, os.Stdin)
	if f.has("hosts/" + host + "/drop") {
		return 255
	}
	return code
}

// terminal 是 hc 报告的一个终端。
func terminal(address, sp, tb, name string, argv ...string) facts {
	if len(argv) == 0 {
		argv = []string{"/bin/" + name, "private-arg"}
	}
	var status any
	if name != "zsh" && name != "hv" {
		status = facts{"app": name, "state": "idle", "msg": nil}
	}
	return facts{
		"address": address, "state": "live", "created_ms": 100, "cols": 80, "rows": 24, "cwd": "/work", "name": nil,
		"labels": facts{"herdr.space": sp, "herdr.tab": tb, "where": "同名 / 1"}, "exit_code": nil, "signal": nil,
		"foreground": facts{"argv": argv, "cwd": "/work", "name": name, "pid": 25}, "status": status,
	}
}
