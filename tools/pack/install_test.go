package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// releases 按 GitHub Release 的下载路径提供已打好的包：/download/v<版本>/<文件>，latest/download 指向最新版。
type releases struct {
	t         *testing.T
	root, url string
	mu        sync.Mutex
	cut       string        // 下载这个文件时传到一半就断开
	stall     chan struct{} // 非空时，开始传 cut 后停住，直到它关闭
	stalled   chan struct{}
	serving   func(name string) // 提供每个文件之前调用
}

func serve(t *testing.T, out string) *releases {
	t.Helper()
	r := &releases{t: t, root: t.TempDir(), stalled: make(chan struct{}, 1)}
	must(t, os.MkdirAll(r.root+"/download", 0o755))
	must(t, os.Mkdir(r.root+"/latest", 0o755))
	dirs, err := os.ReadDir(out)
	must(t, err)
	for _, d := range dirs {
		v := "v" + strings.TrimPrefix(d.Name(), bundle+"-")
		must(t, os.CopyFS(r.root+"/download/"+v, os.DirFS(out+"/"+d.Name())))
		r.latest(v)
	}
	files := http.FileServer(http.Dir(r.root))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		if r.serving != nil {
			r.serving(filepath.Base(q.URL.Path))
		}
		cut, stall := r.cut != "" && strings.HasPrefix(filepath.Base(q.URL.Path), r.cut), r.stall
		r.mu.Unlock()
		if !cut {
			files.ServeHTTP(w, q)
			return
		}
		b, _ := os.ReadFile(r.root + q.URL.Path)
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		w.Write(b[:len(b)/2])
		if stall != nil {
			w.(http.Flusher).Flush()
			select {
			case r.stalled <- struct{}{}:
			default:
			}
			<-stall
		}
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(s.Close)
	r.url = s.URL
	return r
}

func (r *releases) latest(tag string) {
	r.t.Helper()
	os.Remove(r.root + "/latest/download")
	must(r.t, os.Symlink("../download/"+tag, r.root+"/latest/download"))
}

// edit 临时改动一个文件，返回还原的函数。
func (r *releases) edit(name string, f func([]byte) []byte) func() {
	r.t.Helper()
	b, err := os.ReadFile(r.root + "/" + name)
	must(r.t, err)
	must(r.t, os.WriteFile(r.root+"/"+name, f(bytes.Clone(b)), 0o644))
	return func() { must(r.t, os.WriteFile(r.root+"/"+name, b, 0o644)) }
}

// user 是一个虚构用户。脚本经标准输入交给 shell，与 curl … | sh 相同。
type user struct {
	t                      *testing.T
	shell, home, bin, path string
	from                   string // 下载地址
	script                 []byte
}

func (u *user) command(args ...string) *exec.Cmd {
	c := exec.Command(u.shell, append([]string{"-s", "--"}, args...)...)
	c.Dir, c.Stdin = u.home, bytes.NewReader(u.script)
	c.Env = []string{"HOME=" + u.home, "TMPDIR=" + u.home + "/tmp", "PATH=" + u.path, "OUTRIDER_RELEASES=" + u.from, "LANG=en_US.UTF-8"}
	return c
}

// run 执行脚本，核对退出码和说明。不论成败都不留下临时文件。
func (u *user) run(code int, want string, args ...string) string {
	u.t.Helper()
	c := u.command(args...)
	out, _ := c.CombinedOutput()
	if c.ProcessState.ExitCode() != code || !strings.Contains(string(out), want) {
		u.t.Fatalf("%v 退出码 %d，应为 %d，并说明 %q：\n%s", args, c.ProcessState.ExitCode(), code, want, out)
	}
	u.clean()
	return string(out)
}

func (u *user) clean() {
	u.t.Helper()
	left, _ := filepath.Glob(u.bin + "/.*")
	temp, _ := os.ReadDir(u.home + "/tmp")
	if len(left)+len(temp) != 0 {
		u.t.Fatal("留下了临时文件", left, temp)
	}
}

// fails 要求失败，并且已有的程序没有任何变化。
func (u *user) fails(want string, args ...string) {
	u.t.Helper()
	before := snapshot(u.t, u.bin)
	u.run(1, want, args...)
	if !equal(before, snapshot(u.t, u.bin)) {
		u.t.Fatal("失败时改动了程序", want)
	}
}

// has 核对安装目录中的程序和版本，写作 "hr=1.0.0"。
func (u *user) has(want ...string) {
	u.t.Helper()
	var got []string
	entries, _ := os.ReadDir(u.bin)
	for _, e := range entries {
		c := exec.Command(u.bin+"/"+e.Name(), "version")
		c.Env = []string{"HOME=" + u.home, "PATH=" + u.path}
		out, err := c.Output()
		_, v, _ := strings.Cut(string(out), `"version":`)
		v, _, _ = strings.Cut(strings.TrimLeft(v, ` "`), `"`)
		if err != nil {
			v = "?"
		}
		got = append(got, e.Name()+"="+v)
	}
	if !slices.Equal(got, want) {
		u.t.Fatal("安装目录中是", got, "应为", want)
	}
}

func everything(version string) (out []string) {
	for _, name := range programs(bundle) {
		out = append(out, name+"="+version)
	}
	return out
}

// 用打好的两个版本完整演练 install.sh，在本机有的每种 shell 下各走一遍。
func TestInstallScript(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.git("tag", "v1.0.0")
	w.mustPack("-platforms", host)
	w.git("tag", "-d", "v1.0.0")
	w.git("tag", "v1.1.0")
	w.mustPack("-platforms", host)
	web := serve(t, w.out)
	script, err := os.ReadFile("../../install.sh")
	must(t, err)

	link := func(dir string, names ...string) string {
		must(t, os.MkdirAll(dir, 0o755))
		for _, name := range names {
			full, err := exec.LookPath(name)
			must(t, err)
			must(t, os.Symlink(full, dir+"/"+name))
		}
		return dir
	}
	uname := w.root + "/uname"
	must(t, os.Mkdir(uname, 0o755))
	must(t, os.WriteFile(uname+"/uname", []byte("#!/bin/sh\n[ \"$1\" = -s ] && echo \"$(cat \"$HOME/os\")\" || echo \"$(cat \"$HOME/arch\")\"\n"), 0o755))
	// 没有 sha256sum，对应旧版 macOS。
	plain := link(w.root+"/plain", "uname", "awk", "sed", "tr", "grep", "cat", "shasum", "tar", "gzip", "curl", "mktemp", "mkdir", "cp", "chmod", "mv", "rm", "od", "ls")
	platform := strings.ReplaceAll(host, "/", "-") + ".tar.gz"

	for _, shell := range []string{"/bin/sh", "/bin/bash", "/bin/dash"} {
		if _, err := os.Stat(shell); err != nil {
			continue
		}
		t.Run(filepath.Base(shell), func(t *testing.T) {
			n := 0
			fresh := func() *user {
				n++
				home := fmt.Sprintf("%s/user-%s-%d", w.root, filepath.Base(shell), n)
				must(t, os.MkdirAll(home+"/tmp", 0o755))
				return &user{t: t, shell: shell, home: home, bin: home + "/.local/bin", path: "/usr/bin:/bin", from: web.url, script: script}
			}

			u := fresh()
			u.fails("404", "--version", "9.9.9")
			if _, err := os.Stat(u.bin); err == nil {
				t.Fatal("没有安装却建立了目录")
			}
			out := u.run(0, "hr setup")
			if !strings.Contains(out, `export PATH="`+u.bin+`:$PATH"`) {
				t.Fatal("没有说明怎样加入 PATH", out)
			}
			u.has(everything("1.1.0")...)
			// 重复安装，再回退到指定版本，再更新其中一个。
			before := snapshot(t, u.bin)
			u.path = u.bin + ":/usr/bin:/bin"
			if out := u.run(0, "1.1.0"); strings.Contains(out, "PATH") || strings.Contains(out, "直接输入") || !equal(before, snapshot(t, u.bin)) {
				t.Fatal(out)
			}
			u.run(0, "正在运行的手机审批接收器", "--version", "v1.0.0")
			u.has(everything("1.0.0")...)
			if out := u.run(0, "handoff 还是 1.0.0", "hr", "hr", "hv"); strings.Contains(out, "注意：hv") {
				t.Fatal(out)
			}
			u.has("ask-human=1.0.0", "handoff=1.0.0", "herdr-mods=1.0.0", "herdr-prefs=1.0.0", "hr=1.1.0", "hv=1.1.0")

			// 各种失败都不改动已有的程序，即使只有最后一个包有问题。
			last := "download/v1.1.0/herdr-prefs-1.1.0-" + platform
			for why, c := range map[string]struct {
				file string
				edit func([]byte) []byte
			}{
				"校验失败":         {last, func(b []byte) []byte { b[len(b)/2] ^= 1; return b }},
				"中没有 hr-1.1.0": {"download/v1.1.0/SHA256SUMS", func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("  hr-1.1.0"), []byte("  hr-1x1x0")) }},
				"摘要表中没有版本":     {"download/v1.1.0/SHA256SUMS", func([]byte) []byte { return []byte("<html>\n") }},
				"摘要表却是 1.1.9": {"download/v1.1.0/SHA256SUMS", func(b []byte) []byte {
					return bytes.ReplaceAll(b, []byte("outrider-1.1.0.json"), []byte("outrider-1.1.9.json"))
				}},
			} {
				restore := web.edit(c.file, c.edit)
				u.fails(why, "--version", "1.1.0")
				restore()
			}
			web.set("herdr-prefs", nil)
			u.fails("无法下载", "--version", "1.1.0") // 传到一半断开
			stall := make(chan struct{})
			web.set("hv-", stall)
			c := u.command()
			c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			before = snapshot(t, u.bin)
			must(t, c.Start())
			select {
			case <-web.stalled:
			case <-time.After(30 * time.Second):
				t.Fatal("没有开始下载")
			}
			must(t, syscall.Kill(-c.Process.Pid, syscall.SIGINT)) // 与按 Ctrl+C 相同
			c.Wait()
			close(stall)
			web.set("", nil)
			if c.ProcessState.ExitCode() != 130 || !equal(before, snapshot(t, u.bin)) {
				t.Fatal(c.ProcessState)
			}
			u.clean()
			for _, v := range [][3]string{{"FreeBSD", "amd64", "只支持"}, {"Linux", "riscv64", "不支持的处理器"}} {
				must(t, os.WriteFile(u.home+"/os", []byte(v[0]), 0o600))
				must(t, os.WriteFile(u.home+"/arch", []byte(v[1]), 0o600))
				u.path = uname + ":/usr/bin:/bin"
				u.fails(v[2])
			}
			u.path = "/usr/bin:/bin"
			for _, args := range [][]string{{"none"}, {"--wrong"}, {"--version"}, {"--dir", ""}, {"--version", "1.0"}, {"--uninstall", "--version", "1.0.0"}, {"--uninstall", "--version", "v", "hr"}, {"--version", "v"}} {
				u.run(2, "", args...)
			}

			// 同名文件、链接和目录都不是本项目的程序，一律停下。别处的同名命令只提醒。
			u = fresh()
			u.run(0, "已安装", "handoff")
			must(t, os.Rename(u.bin+"/handoff", u.home+"/other"))
			for _, make := range []func(path string) error{
				func(p string) error { return os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755) },
				func(p string) error { return os.Symlink(w.root+"/nowhere", p) },
				func(p string) error { return os.Mkdir(p, 0o755) },
				func(p string) error { // 提到程序路径的笔记和脚本不是程序
					return os.WriteFile(p, []byte("notes\npath\tgithub.com/ljh740/outrider/cmd/hv\nmod\tgithub.com/ljh740/outrider\t\n"), 0o644)
				},
				func(p string) error { // 别的程序改名而来
					b, err := os.ReadFile(u.home + "/other")
					return errors.Join(err, os.WriteFile(p, b, 0o755))
				},
			} {
				must(t, make(u.bin+"/hv"))
				u.fails("无法确认属于本项目", "handoff", "hv")
				u.run(0, "已安装", "handoff")
				odd := snapshot(t, u.bin)["hv"]
				u.run(0, "保留 "+u.bin+"/hv", "--uninstall")
				if snapshot(t, u.bin)["hv"] != odd {
					t.Fatal("动了不属于本项目的文件")
				}
				must(t, os.Remove(u.bin+"/hv"))
			}
			must(t, os.Mkdir(u.home+"/first", 0o755))
			must(t, os.WriteFile(u.home+"/first/hr", []byte("#!/bin/sh\n"), 0o755))
			u.path = u.home + "/first:" + u.bin + ":/usr/bin:/bin"
			u.run(0, "执行的是 "+u.home+"/first/hr", "hr")

			// 只有 shasum 的环境；本机目录作为下载来源；相对路径的安装目录。
			u = fresh()
			u.path, u.from = plain, "file://"+web.root
			u.bin = u.home + "/my tools"
			u.run(0, "1.1.0", "--dir", "my tools", "herdr-prefs", "hr")
			u.has("herdr-prefs=1.1.0", "hr=1.1.0")
			u.run(0, "已删除", "--uninstall", "--dir", "my tools", "herdr-prefs")
			u.has("hr=1.1.0")

			// 检查之后、替换之前有人放入或换掉文件，都不覆盖。
			for _, name := range []string{"hv", "handoff"} {
				u = fresh()
				u.run(0, "1.0.0", "--version", "1.0.0", "handoff")
				web.on(func(file string) {
					if strings.HasPrefix(file, "hv-") {
						os.Remove(u.bin + "/" + name)
						os.WriteFile(u.bin+"/"+name, []byte("mine"), 0o755)
					}
				})
				u.run(1, "在安装期间被改动", "handoff", "hv")
				web.on(nil)
				if b, _ := os.ReadFile(u.bin + "/" + name); string(b) != "mine" {
					t.Fatal("覆盖了安装期间放入的文件", name)
				}
			}
			// 卸载时在检查之后被换掉的文件也不删。替身 uname 在两步之间执行。
			u = fresh()
			u.run(0, "1.1.0", "handoff", "hr")
			swap := u.home + "/swap"
			must(t, os.Mkdir(swap, 0o755))
			must(t, os.WriteFile(swap+"/uname", []byte("#!/bin/sh\nrm -f \"$HOME/.local/bin/handoff\"\necho mine >\"$HOME/.local/bin/handoff\"\nexec /usr/bin/uname \"$@\"\n"), 0o755))
			u.path = swap + ":/usr/bin:/bin"
			u.run(1, "刚刚被改动", "--uninstall", "handoff", "hr")
			if b, _ := os.ReadFile(u.bin + "/handoff"); string(b) != "mine\n" {
				t.Fatal("删除了刚换上的文件")
			}

			// 原地改写，编号、大小和显示的时间都不变，也要发现。
			u = fresh()
			u.run(0, "1.1.0", "hr", "hv")
			must(t, os.Mkdir(u.home+"/swap", 0o755))
			must(t, os.WriteFile(u.home+"/swap/uname", []byte("#!/bin/sh\ndd if=/dev/zero of=\"$HOME/.local/bin/hv\" bs=1 count=4 conv=notrunc 2>/dev/null\nexec /usr/bin/uname \"$@\"\n"), 0o755))
			u.path = u.home + "/swap:/usr/bin:/bin"
			u.run(1, "hv 刚刚被改动", "--uninstall", "hv", "hr")
			if b, err := os.ReadFile(u.bin + "/hv"); err != nil || !bytes.HasPrefix(b, make([]byte, 4)) {
				t.Fatal("删除了刚改写的文件", err)
			}
			// 下载期间换成管道，不能停在备份上。
			u = fresh()
			u.run(0, "1.0.0", "--version", "1.0.0", "hv")
			web.on(func(file string) {
				if strings.HasPrefix(file, "hv-") {
					os.Remove(u.bin + "/hv")
					syscall.Mkfifo(u.bin+"/hv", 0o600)
				}
			})
			u.run(1, "在安装期间被改动", "hv")
			web.on(nil)

			// 第二个程序没有替换成功时，第一个也还原。连还原也失败时保留备份并说明位置。
			u = fresh()
			u.run(0, "1.0.0", "--version", "1.0.0", "hv")
			fault := u.home + "/fault"
			must(t, os.Mkdir(fault, 0o755))
			must(t, os.WriteFile(fault+"/mv", []byte("#!/bin/sh\nn=$(($(cat \"$HOME/count\" 2>/dev/null || echo 0) + 1))\necho $n >\"$HOME/count\"\ngrep -q \" $n \" \"$HOME/broken\" && exit 1\nexec /bin/mv \"$@\"\n"), 0o755))
			u.path = fault + ":/usr/bin:/bin"
			must(t, os.WriteFile(u.home+"/broken", []byte(" 2 "), 0o600))
			u.fails("已还原", "hv", "handoff")
			u.has("hv=1.0.0")
			must(t, os.Remove(u.home+"/count"))
			must(t, os.WriteFile(u.home+"/broken", []byte(" 2 3 "), 0o600))
			c = u.command("hv", "handoff")
			told, _ := c.CombinedOutput()
			kept, _ := filepath.Glob(u.bin + "/.outrider-install.*/old/hv")
			if c.ProcessState.ExitCode() != 1 || len(kept) != 1 || !strings.Contains(string(told), filepath.Dir(kept[0])) {
				t.Fatal("没有保留备份", string(told), kept)
			}

			// 换上之后又被别人换掉的，还原时保留别人的。
			for _, had := range []bool{true, false} {
				u = fresh()
				if had {
					u.run(0, "1.0.0", "--version", "1.0.0", "hv")
				}
				must(t, os.Mkdir(u.home+"/fault", 0o755))
				must(t, os.WriteFile(u.home+"/fault/mv", []byte("#!/bin/sh\nfor to; do :; done\ncase \"$to\" in */handoff) echo mine >\"$HOME/mine\"; /bin/mv -f \"$HOME/mine\" \"$HOME/.local/bin/hv\"; exit 1 ;; esac\nexec /bin/mv \"$@\"\n"), 0o755))
				u.path = u.home + "/fault:/usr/bin:/bin"
				c = u.command("hv", "handoff")
				told, _ := c.CombinedOutput()
				if b, _ := os.ReadFile(u.bin + "/hv"); string(b) != "mine\n" || c.ProcessState.ExitCode() != 1 || !strings.Contains(string(told), "没有还原： hv") {
					t.Fatal("还原时覆盖或删除了别人的文件", had, string(told))
				}
				if kept, _ := filepath.Glob(u.bin + "/.outrider-install.*/old/hv"); len(kept) != map[bool]int{true: 1}[had] {
					t.Fatal("备份", had, kept)
				}
			}

			// 只清理自己建立的临时文件，即使别的文件恰好使用同样的进程号。
			u = fresh()
			must(t, os.MkdirAll(u.bin, 0o755))
			c = exec.Command("/bin/sh", "-c", `echo mine >"$0/.hv.$$"; exec "$1" -s -- --uninstall handoff`, u.bin, shell)
			c.Stdin, c.Env, c.Dir = bytes.NewReader(script), u.command().Env, u.home
			if out, err := c.CombinedOutput(); err != nil || len(snapshot(t, u.bin)) != 2 {
				t.Fatal(err, string(out), snapshot(t, u.bin))
			}

			// 规则还在时不卸载。撤销后卸载只删除程序，数据保留。
			u = fresh()
			u.run(0, "1.1.0")
			must(t, os.Mkdir(u.home+"/clients", 0o755))
			must(t, os.WriteFile(u.home+"/clients/claude", []byte("#!/bin/sh\n"), 0o755))
			u.path = u.home + "/clients:/usr/bin:/bin"
			hr := func(args ...string) string {
				t.Helper()
				c := exec.Command(u.bin+"/hr", append([]string{"setup"}, args...)...)
				c.Env, c.Dir = []string{"HOME=" + u.home, "PATH=" + u.path}, u.home
				out, err := c.Output()
				if err != nil {
					t.Fatal(args, err, string(out))
				}
				_, d, _ := strings.Cut(string(out), `"digest": "`)
				d, _, _ = strings.Cut(d, `"`)
				return d
			}
			hr("apply", "prompt", "hook", "role:dev", "--digest", hr("plan", "prompt", "hook", "role:dev"))
			u.fails("规则还在", "--uninstall")
			u.run(0, "已删除", "--uninstall", "handoff") // 与 hr 无关的可以卸载
			pending := u.home + "/.local/state/outrider/setup/pending.json"
			must(t, os.WriteFile(pending, []byte("{}"), 0o600)) // 上次写入没有完成
			u.fails("无法确认", "--uninstall")
			must(t, os.Remove(pending))
			// 用户改过的 hook 会保留，仍指向 hr。读不出来的配置也不能当作没有。
			hooks := u.home + "/.claude/settings.json"
			good, err := os.ReadFile(hooks)
			must(t, err)
			edited := bytes.Replace(good, []byte(`"timeout": 10`), []byte(`"timeout": 12`), 1)
			if bytes.Equal(edited, good) {
				t.Fatal(string(good))
			}
			for _, text := range [][]byte{edited, []byte("{")} {
				must(t, os.WriteFile(hooks, text, 0o600))
				u.fails("规则还在", "--uninstall", "hr")
			}
			must(t, os.WriteFile(hooks, good, 0o600))
			hr("undo", "prompt", "hook", "--digest", hr("undo", "prompt", "hook")) // 角色留着，不影响卸载
			data := u.home + "/.local/state/herdr-handoff/keep"
			must(t, os.MkdirAll(filepath.Dir(data), 0o700))
			must(t, os.WriteFile(data, nil, 0o600))
			u.run(0, "都没有删除", "--uninstall")
			u.has()
			if _, err := os.Stat(data); err != nil {
				t.Fatal("删除了用户数据")
			}
			if b, err := os.ReadFile(u.home + "/.agents/herdr-roles/roles.json"); err != nil || !bytes.Contains(b, []byte("dev")) {
				t.Fatal("没有保留角色", err)
			}
			u.run(0, "没有要卸载的程序", "--uninstall")

			// 脚本本身没有下载完整时，什么也不执行。
			u = fresh()
			for _, at := range cuts(len(script)) {
				u.script = script[:at]
				u.command("--version", "1.0.0", "hr").Run()
				if entries, _ := os.ReadDir(u.home); len(entries) != 1 {
					t.Fatal("执行了不完整的脚本", at, entries)
				}
				u.clean()
			}
		})
	}
}

// cuts 是截断脚本的位置：均匀取一些，再取末尾每一处。最后的换行不影响执行，不算。
func cuts(size int) (out []int) {
	for at := 0; at < size-30; at += size / 25 {
		out = append(out, at)
	}
	for at := size - 30; at < size-1; at++ {
		out = append(out, at)
	}
	return out
}

func (r *releases) on(serving func(name string)) {
	r.mu.Lock()
	r.serving = serving
	r.mu.Unlock()
}

func (r *releases) set(cut string, stall chan struct{}) {
	r.mu.Lock()
	r.cut, r.stall = cut, stall
	r.mu.Unlock()
}
