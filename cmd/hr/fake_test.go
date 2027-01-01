package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/testkit"
)

// 测试程序以 hc、herdr-app 或客户端的名称启动时充当替身。状态都在 FAKE 目录，不连接真实的 Core、App 或客户端。
func TestMain(m *testing.M) {
	name, f := filepath.Base(os.Args[0]), fake{os.Getenv("FAKE")}
	switch name {
	case "hc":
		os.Exit(f.hc(os.Args[1:]))
	case "herdr-app":
		os.Exit(f.app(os.Args[1:]))
	case "handoff": // 只作为进程名出现在进程表中
		f.log("slept", strings.Join(os.Args[1:], " "))
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "root":
		os.Exit(root(os.Args[1:]))
	case "claude", "codex", "devin":
		os.Exit(f.client(name, os.Args[1:]))
	}
	os.Exit(testkit.Main(m, "hr"))
}

type obj = map[string]any

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func encode(v any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	must(e.Encode(v))
	return b.Bytes()
}

type fake struct{ dir string }

func (f fake) has(name string) bool {
	_, err := os.Stat(filepath.Join(f.dir, name))
	return err == nil
}

func (f fake) read(name string) (v obj) {
	data, err := os.ReadFile(filepath.Join(f.dir, name+".json"))
	must(err)
	must(json.Unmarshal(data, &v))
	return v
}

func (f fake) write(name string, v any) {
	must(os.WriteFile(filepath.Join(f.dir, name+".json"), encode(v), 0o600))
}

func (f fake) text(name string) string {
	data, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(data)
}

func (f fake) log(name, text string) {
	file, err := os.OpenFile(filepath.Join(f.dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	must(err)
	defer file.Close()
	_, err = file.WriteString(text + "\n")
	must(err)
}

// pause 停住，直到测试放行。测试中途失败时不无限期留下进程。
func (f fake) pause() {
	must(os.WriteFile(f.dir+"/paused", nil, 0o600))
	for end := time.Now().Add(30 * time.Second); !f.has("release"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			os.Exit(75)
		}
	}
}

func (f fake) hc(args []string) int {
	args = slices.DeleteFunc(args, func(a string) bool { return a == "--json" })
	f.log("hc", strings.Join(args, " "))
	show := func(name string) int {
		if !f.has(name + ".json") {
			io.WriteString(os.Stderr, `{"error":{"kind":"not_found","message":"private-details"}}`)
			return 3
		}
		v := f.read(name)
		if v["error"] != nil {
			os.Stderr.Write(encode(v))
			return 1
		}
		if v["pid"] == "shell" { // 终端的根进程是用例中的 zsh，启动之后才知道进程号
			v["pid"] = json.Number(os.Getenv("SHELL_PID"))
		}
		if name == "server" {
			return f.reply("hc server status", v)
		}
		return f.reply("hc get", v)
	}
	switch args[0] {
	case "get":
		if os.Getenv("PAUSE") != "" {
			f.pause()
		}
		return show(args[1])
	case "server":
		return show("server")
	case "ls":
		all := []any{}
		names, _ := filepath.Glob(f.dir + "/t*.json")
		for _, n := range names {
			all = append(all, testkit.HCList(f.read(strings.TrimSuffix(filepath.Base(n), ".json"))))
		}
		return f.reply("hc ls", obj{"terminals": all, "hidden_finished": 0})
	case "wait":
		time.Sleep(30 * time.Second)
		return 0
	case "connect":
		var q struct {
			ID     int
			Method string
			Params obj
		}
		d := json.NewDecoder(os.Stdin)
		d.UseNumber() // 与 Core 一样保留不认识的数字
		must(d.Decode(&q))
		f.log("doc", string(encode(q)))
		doc := f.read("doc")
		switch reply := f.text("doc-reply"); {
		case q.Method == "doc.set" && reply != "":
			io.WriteString(os.Stdout, reply)
		case q.Method == "doc.set":
			f.write("doc", obj{"version": doc["version"].(float64) + 1, "value": q.Params["value"]})
			os.Stdout.Write(encode(obj{"id": q.ID, "result": obj{"version": doc["version"].(float64) + 1}}))
			// App 收到 core 的通知后更新自己的列表。
			folder := q.Params["value"].(obj)["spaces"].([]any)[0].(obj)["folder"]
			f.app1(func(s obj) { s["folder"] = folder })
		default:
			os.Stdout.Write(encode(obj{"id": q.ID, "result": json.RawMessage(f.text("doc.json"))}))
			if f.has("swap") { // 读取期间终端换代
				v := f.read("t1")
				v["created_ms"] = 99
				f.write("t1", v)
			}
		}
		return 0
	}
	f.log("unexpected", "hc "+strings.Join(args, " "))
	return 1
}

// reply 输出与真实程序类型相同的结果。用例要给出错误的类型时，先写入 odd。
func (f fake) reply(kind string, v any) int {
	if err := testkit.Herdr(kind, v); err != nil && !f.has("odd") {
		f.log("unexpected", err.Error())
	}
	os.Stdout.Write(encode(v))
	return 0
}

// app1 修改第一个 Space。
func (f fake) app1(change func(s obj)) {
	v := f.read("app")
	change(v["spaces"].([]any)[0].(obj))
	f.write("app", v)
}

func (f fake) tabs(change func(tabs []any) []any) {
	f.app1(func(s obj) { s["tabs"] = change(s["tabs"].([]any)) })
}

func (f fake) change(name string, fields obj) {
	v := f.read(name)
	for k, new := range fields {
		old, ok := v[k].(obj)
		if more, isObj := new.(obj); ok && isObj {
			for a, b := range more {
				old[a] = b
			}
		} else {
			v[k] = new
		}
	}
	f.write(name, v)
}

func (f fake) app(args []string) int {
	if args[0] == "ls" {
		var v any
		if text := f.text("app.json"); json.Unmarshal([]byte(text), &v) != nil { // 用例故意写坏的内容
			io.WriteString(os.Stdout, text)
			return 0
		}
		return f.reply("herdr-app ls", v)
	}
	f.log("calls", strings.Join(args, " "))
	opts := map[string]string{}
	for i := 2; i+1 < len(args); i += 2 {
		opts[args[i]] = args[i+1]
	}
	mode := f.text("mode")
	switch {
	case args[1] == "tab.new" && mode == "fail-new":
		return 1
	case args[1] == "tab.new":
		os.Stdout.Write(encode(f.read("new")))
		return 0
	case args[1] != "tab.rename":
		io.WriteString(os.Stdout, "{}")
		return 0
	}
	parent := func() { syscall.Kill(os.Getppid(), syscall.SIGKILL) }
	name := opts["--name"]
	switch mode {
	case "pause":
		f.pause()
	case "fail":
		return 1
	case "ignore":
		return 0
	case "killed": // 改名之前 hr 就被强制结束
		parent()
		return 0
	}
	f.tabs(func(tabs []any) []any {
		for _, t := range tabs {
			if t := t.(obj); t["id"] == opts["--id"] {
				if t["name"] = name; name == "" {
					t["name"] = "7" // 未命名时 App 显示编号
				}
			}
		}
		if mode == "duplicate" && strings.Contains(name, "#") {
			tabs = append(tabs, obj{"id": "dup", "name": name, "terminals": []any{obj{"terminal": "t9"}}})
		}
		return tabs
	})
	switch {
	case mode == "replaced" && strings.Contains(name, "#"):
		f.change("t2", obj{"foreground": obj{"pid": 1}})
	case mode == "reborn":
		f.change("t2", obj{"created_ms": f.read("t2")["created_ms"].(float64) + 1})
	case mode == "crash": // 改名之后、登记完成之前
		parent()
	case mode == "late": // 已经生效，却报告失败
		return 1
	}
	return 0
}

// root 是终端的根进程，由它直接启动恢复命令。参数为命令和依次使用的模式，以 -- 分隔。
func root(args []string) int {
	must(os.Setenv("SHELL_PID", strconv.Itoa(os.Getpid())))
	i := slices.Index(args, "--")
	for _, mode := range args[i+1:] {
		c := exec.Command(args[0], append(slices.Clone(args[1:i]), mode)...)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		if c.Run() != nil {
			return c.ProcessState.ExitCode()
		}
	}
	return 0
}

// order 是交给替身客户端执行的一条命令，answer 是结果。
type order struct {
	Args, Env []string
	Dir, In   string
}

type answer struct {
	Code     int
	Out, Err string
}

// client 是替身客户端。serve 时像真实客户端一样一直运行，由它启动 hook 和其他命令。
func (f fake) client(name string, args []string) int {
	switch {
	case len(args) > 0 && args[0] == "run": // 嵌套在另一个客户端里
		c := exec.Command(args[1], args[2:]...)
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		c.Run()
		return c.ProcessState.ExitCode()
	case slices.Equal(args, []string{"--help"}):
		if f.has("old-codex") {
			io.WriteString(os.Stdout, "Usage: codex\n  -m, --model <MODEL>\n")
		} else {
			io.WriteString(os.Stdout, "      --no-daemon\n")
		}
		return 0
	}
	cwd, _ := os.Getwd()
	f.log("started", string(encode(append([]string{name, cwd}, args...))))
	if os.Getenv("ONCE") != "" {
		return 0
	}
	socket := f.dir + "/" + name + ".s"
	l, err := net.Listen("unix", socket+"~")
	must(err)
	must(os.Rename(socket+"~", socket)) // 出现之后 started 已经写好，并且可以连接
	for {
		conn, err := l.Accept()
		must(err)
		var o order
		if json.NewDecoder(conn).Decode(&o) != nil || len(o.Args) == 0 {
			return 0 // 空命令表示退出
		}
		go serve(conn, o)
	}
}

func serve(conn net.Conn, o order) {
	c := exec.Command(o.Args[0], o.Args[1:]...)
	var out, errs bytes.Buffer
	c.Dir, c.Stdin, c.Stdout, c.Stderr = o.Dir, strings.NewReader(o.In), &out, &errs
	if o.Env != nil {
		c.Env = o.Env
	}
	c.Run()
	conn.Write(encode(answer{c.ProcessState.ExitCode(), out.String(), errs.String()}))
	conn.Close()
}
