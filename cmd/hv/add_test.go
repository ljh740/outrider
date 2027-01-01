package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const otherCore = "cccccccccccccccc"

// 探测脚本由替身 ssh 交给 shell 真实执行，HOME 是该设备自己的目录。

// plain 是一台没有 App 的设备。
func (w *world) plain(name, core string, running bool) string {
	w.t.Helper()
	if name != "lab" {
		w.device(name, &device{Core: core})
	}
	far := w.probeable(name, running)
	ok(w.t, os.Remove(far+"/.local/bin/herdr-app"))
	return far
}

type added struct {
	Status, Name, Kind, Note, Digest, Error, Config string
	CoreID                                          string `json:"core_id"`
	SSHHost                                         string `json:"ssh_host"`
	Requested                                       string `json:"requested_host"`
	Test                                            struct{ Status, Detail string }
}

func (w *world) add(code int, env []string, args ...string) (row added) {
	w.t.Helper()
	r := w.feed("", env, append(append([]string{"add"}, args...), "--json")...)
	if json.Unmarshal([]byte(r.out), &row); r.code != code || row.Status == "" {
		w.t.Fatal(args, r)
	}
	return
}

func (w *world) setCore(name, core string) { w.edit(func(s *state) { s.Devices[name].Core = core }) }

func (w *world) file() string { return w.home + "/.config/outrider/hv.json" }

func (w *world) registered() (routes map[string]map[string]any) {
	var doc struct{ Routes map[string]map[string]any }
	data, _ := os.ReadFile(w.file())
	json.Unmarshal(data, &doc)
	return doc.Routes
}

func missing(file string) bool { _, err := os.Lstat(file); return os.IsNotExist(err) }

func names(dir string) string {
	all, _ := os.ReadDir(dir)
	var out []string
	for _, e := range all {
		out = append(out, e.Name())
	}
	return strings.Join(out, " ")
}

var outside = []string{"HC_TERMINAL_ID="} // 不在 Herdr 终端中

func TestAddPreviewThenRegisterThenRepeat(t *testing.T) {
	w := newWorld(t)
	w.plain("lab", farCore, true)
	ok(t, os.RemoveAll(w.home+"/.config"))
	w.expect(strings.Contains(w.good("add", "lab", "--dry-run"), farCore) && missing(w.home+"/.config"))
	row := w.add(0, outside, "lab")
	w.expect(row.Status == "added" && row.Name == "lab" && row.Kind == "core" && row.CoreID == farCore && row.Config == w.file() && row.Test.Status == "skipped", row)
	got := w.registered()
	w.expect(len(got) == 1 && len(got["lab"]) == 3 && got["lab"]["kind"] == "core" && got["lab"]["ssh_host"] == "lab" && got["lab"]["core_id"] == farCore, got)
	before, err := os.Stat(w.file())
	ok(t, err)
	w.expect(before.Mode().Perm() == 0o600)
	w.expect(w.add(0, outside, "lab").Status == "exists")
	after, err := os.Stat(w.file())
	ok(t, err)
	w.expect(os.SameFile(before, after) && before.ModTime().Equal(after.ModTime()) && names(filepath.Dir(w.file())) == "hv.json")
	for _, e := range w.events() {
		w.expect(e.Prog != "ssh" || e.Args[len(e.Args)-2] == "lab")
	}
}

func TestAddKind(t *testing.T) {
	w := newWorld(t)
	w.device("open", &device{Core: otherCore})
	w.device("closed", &device{Core: "dddddddddddddddd"})
	w.flag("app-closed-closed")
	w.expect(w.add(0, outside, "open").Kind == "app")
	row := w.add(0, outside, "closed")
	w.expect(row.Kind == "app" && strings.Contains(row.Note, "没有打开"), row)
}

func TestAddKeepsOtherEntriesAndPermissions(t *testing.T) {
	w := newWorld(t)
	w.plain("lab", farCore, true)
	old := `{"schema":1,"note":"保留 <&>","routes":{"edge":{"kind":"app","ssh_host":"e","core_id":"` + otherCore + `","extra":[1,1.50,12345678901234567890]}}}`
	w.config(old)
	ok(t, os.Chmod(w.file(), 0o640))
	w.expect(strings.Contains(w.good("add", "lab", "--name", "my-lab"), "已登记到"))
	routes := w.registered()
	w.expect(len(routes) == 2 && routes["my-lab"]["ssh_host"] == "lab", routes)
	data, err := os.ReadFile(w.file())
	ok(t, err)
	for _, part := range []string{"保留 <&>", "1.5", "12345678901234567890", `"extra"`} {
		w.expect(strings.Contains(string(data), part), string(data))
	}
	info, err := os.Stat(w.file())
	ok(t, err)
	w.expect(info.Mode().Perm() == 0o640)
}

func TestAddRefusesDifferentIdentity(t *testing.T) {
	w := newWorld(t)
	w.plain("lab", farCore, true)
	w.good("add", "lab")
	before, _ := os.ReadFile(w.file())
	w.setCore("lab", otherCore)
	w.bad(1, "Core ID 不同.*"+otherCore, "add", "lab")
	w.setCore("lab", farCore)
	w.plain("new", farCore, true)
	w.expect(strings.Contains(w.good("add", "new"), "已登记为 lab"))
	w.bad(1, "已登记为 lab", "add", "new", "--name", "second")
	count := len(w.calls("ssh"))
	w.bad(1, "另一个 SSH 名称", "add", "new", "--name", "lab")
	w.expect(len(w.calls("ssh")) == count) // 明显冲突时不连接
	after, _ := os.ReadFile(w.file())
	w.expect(string(before) == string(after))
}

// 说明原因，不安装也不启动任何东西。
func TestAddReasons(t *testing.T) {
	w := newWorld(t)
	ok(t, os.Remove(w.plain("bare", otherCore, true)+"/.local/bin/hc"))
	w.plain("stopped", otherCore, false)
	ok(t, os.Remove(w.plain("never", otherCore, true)+"/.local/state/herdr-core/default/core.lock"))
	w.plain("broken", otherCore, true)
	w.flag("no-core-broken")
	for host, text := range map[string]string{"bare": "没有找到 hc", "stopped": "没有运行", "never": "没有运行", "broken": "执行失败", "gone": "Could not resolve"} {
		w.expect(strings.Contains(w.add(1, outside, host).Error, text), host)
	}
	// 目标只有基本命令、socket 已失效时，无法确认就停止。
	only := w.plain("tiny", otherCore, false) + "/only"
	ok(t, os.Mkdir(only, 0o700))
	for _, name := range []string{"cat", "uname", "sh"} {
		path, err := exec.LookPath(name)
		ok(t, err)
		ok(t, os.Symlink(path, only+"/"+name))
	}
	w.expect(regexp.MustCompile("无法确认|没有运行").MatchString(w.add(1, outside, "tiny").Error))
	// hc 的任何命令都可能启动 Core，没有运行时一次也不能调用。
	for _, e := range w.events() {
		w.expect(e.Prog != "hc" || e.Side == "broken", e)
	}
	w.expect(missing(w.file()))
}

func TestAddRejectsUnsafeInputAndConfig(t *testing.T) {
	w := newWorld(t)
	for _, args := range [][]string{{"user@lab"}, {"-oProxyCommand=x"}, {"lab", "--name", "a/b"}, {"lab; id"}, {}, {"lab", "extra"}} {
		r := w.hv(append([]string{"add"}, args...)...)
		w.expect(r.code != 0 && r.err != "", args, r)
	}
	w.config(`{"schema": 1, "routes": {}}`)
	ok(t, os.Chmod(w.file(), 0o666))
	w.bad(1, "不安全", "add", "lab")
	ok(t, os.Chmod(w.file(), 0o600))
	ok(t, os.Rename(w.file(), w.home+"/real.json"))
	ok(t, os.Symlink(w.home+"/real.json", w.file()))
	w.bad(1, "不安全", "add", "lab")
	w.expect(w.calls("ssh") == nil)
}

func TestAddRefusesThisMachine(t *testing.T) {
	w := newWorld(t)
	w.plain("lab", farCore, true)
	w.setCore("lab", localCore)
	w.core()
	w.bad(1, "这是本机", "add", "lab")
	w.expect(missing(w.file()))
}

func TestAddSecondNameNeverUsesTheOldEntry(t *testing.T) {
	w := newWorld(t)
	w.plain("lab", farCore, true)
	w.add(0, outside, "lab")
	w.core()
	w.plain("new", farCore, true)
	row := w.add(0, nil, "new")
	w.expect(row.Status == "exists" && row.Name == "lab" && row.SSHHost == "lab" && row.Requested == "new" && row.Test.Status == "skipped", row)
	w.expect(w.trail() == "")
}

func TestAddDigestBindsThePreview(t *testing.T) {
	w := newWorld(t)
	w.plain("lab", farCore, true)
	w.core()
	digest := w.add(0, nil, "lab", "--dry-run").Digest
	w.expect(strings.Contains(w.good("add", "lab", "--dry-run"), "--digest "+digest))
	w.setCore("lab", otherCore)
	w.bad(1, "与预览不一致", "add", "lab", "--digest", digest)
	w.setCore("lab", farCore)
	w.bad(1, "与预览不一致", "add", "lab", "--name", "x", "--digest", digest)
	for _, args := range [][]string{{"--digest", ""}, {"--digest="}, {"--digest", digest, "--digest", ""}} {
		w.bad(1, "与预览不一致", append([]string{"add", "lab"}, args...)...)
	}
	w.expect(missing(w.file()) && w.trail() == "")
	w.expect(w.add(0, outside, "lab", "--digest", digest).Status == "added")
}

func TestAddDigestBindsTheRealLocation(t *testing.T) {
	w := newWorld(t)
	w.plain("lab", farCore, true)
	ok(t, os.RemoveAll(w.home+"/.config"))
	ok(t, os.Mkdir(w.home+"/A", 0o700))
	ok(t, os.Mkdir(w.home+"/B", 0o700))
	swap := func(to string) { os.Remove(w.home + "/.config"); ok(t, os.Symlink(to, w.home+"/.config")) }
	swap("A")
	digest := w.add(0, outside, "lab", "--dry-run").Digest
	swap("B")
	w.bad(1, "与预览不一致", "add", "lab", "--digest", digest)
	w.expect(names(w.home+"/B") == "")
	// 探测期间、写入之前换掉链接。
	swap("A")
	w.write(w.dir+"/on-ssh", "rm '"+w.home+"/.config'; ln -s B '"+w.home+"/.config'")
	w.bad(1, "实际位置已变化", "add", "lab", "--digest", digest)
	w.expect(names(w.home+"/B") == "" && missing(w.home+"/A/outrider/hv.json"))
}

func TestAddFailures(t *testing.T) {
	w := newWorld(t)
	far := w.plain("lab", farCore, true)
	w.core()
	w.write(far+"/drop", "")
	w.add(1, nil, "lab") // 连接以失败结束时，不采信已经收到的内容
	w.expect(missing(w.file()) && w.trail() == "")
	ok(t, os.Remove(far+"/drop"))
	// 写入后会超过可读取的上限时不写。
	pad := `{"schema":1,"routes":{},"pad":"` + strings.Repeat("x", 262100-34) + `"}`
	w.config(pad)
	w.bad(1, "未改动", "add", "lab")
	data, _ := os.ReadFile(w.file())
	w.expect(string(data) == pad && names(filepath.Dir(w.file())) == "hv.json")
}

// 本机 Core 没有运行时不代为启动。
func TestAddNeverStartsTheLocalCore(t *testing.T) {
	w := newWorld(t)
	w.plain("lab", farCore, true)
	w.expect(w.add(0, nil, "lab", "--dry-run").Status == "preview")
	row := w.add(0, nil, "lab")
	w.expect(row.Status == "added" && row.Test.Status == "skipped" && strings.Contains(row.Test.Detail, "没有运行"), row)
	for _, e := range w.events() {
		w.expect(e.Side != "local" || e.Prog == "ssh", e)
	}
}

func TestAddConnectionTest(t *testing.T) {
	w := newWorld(t)
	w.plain("lab", farCore, true)
	w.core()
	w.flag("banner") // 登录脚本的输出不影响识别
	w.expect(w.add(0, nil, "lab").Test.Status == "ok")
	w.expect(w.trail() == "LOGIN EXEC LOGOUT" && w.hold() == nil && len(w.calls("EXEC true")) == 1, w.trail())
	w.flag("exec-fails")
	w.expect(w.add(1, nil, "lab").Test.Status == "failed")
	w.expect(len(w.registered()) == 1) // 测试失败不撤回登记
	w.expect(strings.Contains(w.hv("add", "lab").out, "连通测试失败"))
}
