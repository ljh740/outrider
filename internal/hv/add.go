package hv

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const maxConfig = 256 << 10 // 与读取时的上限一致

type addOptions struct {
	name, digest      string
	named, hasDigest  bool
	dryRun, printJSON bool
}

// addResult 是 --json 的输出。
type addResult struct {
	Schema    int         `json:"schema"`
	Name      string      `json:"name"`
	SSHHost   string      `json:"ssh_host"`
	CoreID    string      `json:"core_id"`
	Kind      string      `json:"kind"`
	Config    string      `json:"config"`
	Requested string      `json:"requested_host,omitempty"`
	Note      string      `json:"note,omitempty"`
	Status    string      `json:"status"`
	Digest    string      `json:"digest,omitempty"`
	Test      *testResult `json:"test,omitempty"`
}

type testResult struct {
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// add 读取一台设备的 Core 身份，登记到 hv.json，再测试连通。只连接用户指定的那一台。
func (a *app) add(host string, o addOptions) error {
	err := a.register(host, o)
	if err == nil || final(err) || !o.printJSON {
		return err
	}
	printJSON(struct {
		Schema int    `json:"schema"`
		Status string `json:"status"`
		Error  string `json:"error"`
	}{1, "error", clean(err.Error())})
	return exit(1)
}

// probe 读取设备的 Core 身份和类型。
func (a *app) probe(host string) (core, kind, note string, err error) {
	out, err := a.sshOutput(30*time.Second, host, coreScript+addScript)
	if err != nil {
		if final(err) {
			return "", "", "", err
		}
		return "", "", "", fmt.Errorf(textAddUnreachable, host, err)
	}
	var lines []string
	for line := range strings.Lines(string(out)) {
		if rest, ok := strings.CutPrefix(line, "HV-ADD/1 "); ok {
			lines = append(lines, strings.TrimSpace(rest))
		}
	}
	if len(lines) != 1 {
		return "", "", "", fmt.Errorf(textAddUnreachable, host, textUnrecognized)
	}
	word, rest, _ := strings.Cut(lines[0], " ")
	if word != "ok" {
		reason := addRefusals[word]
		if reason == "" {
			reason = textUnrecognized
		}
		return "", "", "", fmt.Errorf("%s：%s", host, reason)
	}
	kind, info, _ := strings.Cut(rest, " ")
	var status struct{ Core struct{ ID string } }
	if json.Unmarshal([]byte(info), &status) != nil || !coreRE.MatchString(status.Core.ID) {
		return "", "", "", fmt.Errorf("%s：%s", host, textNoCoreID)
	}
	switch kind {
	case "app-closed":
		return status.Core.ID, "app", textAppClosed, nil
	case "app", "core":
		return status.Core.ID, kind, "", nil
	}
	return "", "", "", fmt.Errorf("%s：%s", host, textUnrecognized)
}

// ownCore 是本机 Core 的身份。只读状态文件，避免启动没有运行的 Core。
func (a *app) ownCore() string {
	var v struct{ ID string }
	data, err := os.ReadFile(filepath.Join(a.coreState(), "core.json"))
	if err != nil || json.Unmarshal(data, &v) != nil {
		return ""
	}
	return v.ID
}

// existing 返回已登记的名称，没有时为空。同名但身份不同，或身份相同但要求另起名称时拒绝。
func (a *app) existing(name, host, core string, named bool) (string, targets, error) {
	all, err := a.targets()
	if err != nil {
		return "", all, err
	}
	if t, ok := all.by[name]; ok {
		if t.SSHHost != host {
			return "", all, fmt.Errorf(textNameTaken, name, t.SSHHost)
		}
		if core != "" && t.CoreID != core {
			return "", all, fmt.Errorf(textCoreDiffers, name, t.CoreID, core, a.config())
		}
		return name, all, nil
	}
	for _, other := range all.names {
		if core != "" && all.by[other].CoreID == core {
			if named {
				return "", all, fmt.Errorf(textAlreadyAdded, other)
			}
			return other, all, nil
		}
	}
	return "", all, nil
}

// realConfig 是登记文件的实际路径，上级目录可能是软链接。文件和末级目录可以还不存在。
func (a *app) realConfig() string {
	path, rest := a.config(), ""
	for {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			return filepath.Join(real, rest)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return a.config()
		}
		path, rest = parent, filepath.Join(filepath.Base(path), rest)
	}
}

func (a *app) register(host string, o addOptions) error {
	name := o.name
	if !o.named {
		name = host
	}
	if !nameRE.MatchString(host) {
		return errors.New(textBadHost)
	}
	if !nameRE.MatchString(name) {
		return errors.New(textBadName)
	}
	if _, _, err := a.existing(name, host, "", false); err != nil { // 明显冲突时不必连接
		return err
	}
	real := a.realConfig()
	core, kind, note, err := a.probe(host)
	if err != nil {
		return err
	}
	if core == a.ownCore() {
		return errors.New(textThisMachine)
	}
	seal := digest([]string{host, name, core, kind, real})
	if o.hasDigest && o.digest != seal {
		return fmt.Errorf(textDigestDiffers, host, core, kind, real)
	}
	found, all, err := a.existing(name, host, core, o.named)
	if err != nil {
		return err
	}
	r := addResult{Schema: 1, Name: name, SSHHost: host, CoreID: core, Kind: kind, Config: a.config()}
	if found != "" {
		old := all.by[found]
		r.Name = found
		if old.SSHHost != host {
			// 同一台设备的另一个入口。不改登记，也不替用户连接旧入口。
			r.SSHHost, r.Requested = old.SSHHost, host
			note = fmt.Sprintf(textSameDevice, host, found, old.SSHHost)
		} else if old.Kind != kind {
			note = fmt.Sprintf(textKindDiffers, old.Kind, kind)
		}
	}
	r.Note = note
	say := func(format string, args ...any) {
		if !o.printJSON {
			fmt.Printf(format+"\n", args...)
		}
	}
	say("%s  SSH %s  Core %s  %s", r.Name, r.SSHHost, core, fmt.Sprintf(textKind, kind))
	if note != "" {
		say("%s", note)
	}
	if o.dryRun {
		if r.Status = "exists"; found == "" {
			r.Status, r.Digest = "preview", seal
			say(textPreview, a.config(), seal)
		} else {
			say(textAlreadyListed)
		}
	} else {
		added := false
		if r.Name, added, err = a.write(real, name, target{kind, host, core}, o.named); err != nil {
			return err
		}
		if r.Status = "exists"; added {
			r.Status = "added"
			say(textAdded, a.config())
		} else {
			say(textAddedBefore, r.Name)
		}
		if r.Requested != "" || !added && r.Name != name {
			r.Test = &testResult{"skipped", fmt.Sprintf(textTestOther, r.Name, r.Name)}
		} else if r.Test, err = a.test(r.Name); err != nil {
			return err
		}
		say(map[string]string{"ok": textTestOK, "skipped": textTestSkipped, "failed": textTestFailed}[r.Test.Status], r.Test.Detail)
	}
	if o.printJSON {
		printJSON(r)
	}
	if r.Test != nil && r.Test.Status == "failed" {
		return exit(1)
	}
	return nil
}

// write 在锁内重新核对后写入。real 是预览时登记文件的实际路径。返回实际登记的名称，以及是否有改动。
func (a *app) write(real, name string, t target, named bool) (string, bool, error) {
	folder := filepath.Dir(real)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", false, err
	}
	// 锁住目录本身，避免两个 hv add 互相覆盖，也不留下锁文件。
	dir, err := os.Open(folder)
	if err != nil {
		return "", false, err
	}
	defer dir.Close()
	for syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		if err := a.sleep(20 * time.Millisecond); err != nil {
			return "", false, err
		}
	}
	if a.realConfig() != real {
		return "", false, fmt.Errorf(textMoved, a.config())
	}
	found, _, err := a.existing(name, t.SSHHost, t.CoreID, named)
	if err != nil || found != "" {
		return found, false, err
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(real); err == nil {
		mode = info.Mode().Perm()
	}
	raw, err := a.document()
	if err != nil {
		return "", false, err
	}
	data, err := insert(raw, name, t)
	if err != nil {
		return "", false, err
	}
	if len(data) > maxConfig {
		return "", false, fmt.Errorf(textTooBig, a.config(), maxConfig)
	}
	f, err := os.CreateTemp(folder, ".hv.json.")
	if err != nil {
		return "", false, err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	for _, step := range []func() error{func() error { return f.Chmod(mode) }, f.Sync, f.Close, func() error { return os.Rename(f.Name(), real) }} {
		if err == nil {
			err = step()
		}
	}
	if err != nil {
		return "", false, err
	}
	dir.Sync()
	return name, true, nil
}

// insert 在登记文件中加入一项，其余内容包括不认识的字段和顺序都保持原样。
func insert(raw json.RawMessage, name string, t target) ([]byte, error) {
	entry, err := json.Marshal(map[string]target{name: t})
	if err != nil {
		return nil, err
	}
	if raw == nil {
		raw = []byte(`{"schema":1,"routes":{}}`)
	}
	// 已核对 routes 是对象。找到它的结尾，在那里插入。
	d := json.NewDecoder(bytes.NewReader(raw))
	d.Token()
	end, empty := -1, false
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, err
		}
		if key == "routes" {
			end, empty = int(d.InputOffset())-1, len(bytes.TrimSpace(v[1:len(v)-1])) == 0
		}
	}
	if end < 0 {
		return nil, errors.New("routes not found")
	}
	entry = entry[1 : len(entry)-1]
	if !empty {
		entry = append([]byte(","), entry...)
	}
	full := append(append(append([]byte(nil), raw[:end]...), entry...), raw[end:]...)
	var b bytes.Buffer
	if err := json.Indent(&b, full, "", "  "); err != nil {
		return nil, err
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}

// test 经正式的连接执行一次 true，用完即释放。
func (a *app) test(name string) (*testResult, error) {
	switch {
	case owner() == "":
		return &testResult{"skipped", textTestOutside}, nil
	case !a.running():
		return &testResult{"skipped", textTestNoCore}, nil
	}
	t, err := a.check(name)
	if err != nil {
		return &testResult{"failed", clean(err.Error())}, nil
	}
	err = a.with(name, t, "", nil, func(l link) error {
		_, err := a.capture(45*time.Second, "hc", "exec", "--on", l.Name, "--timeout", "30", "--", "true")
		return err
	})
	if err != nil && final(err) {
		return nil, err
	}
	if err != nil {
		return &testResult{"failed", clean(err.Error())}, nil
	}
	return &testResult{Status: "ok"}, nil
}
