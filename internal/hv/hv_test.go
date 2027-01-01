package hv

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/hcrun"
)

// 主要行为由 cmd/hv 运行真实程序的用例覆盖。这里只测需要精确控制先后或超时的部分。

type runner func(ctx context.Context, name string, args []string) (hcrun.Result, error)

func (r runner) Run(ctx context.Context, name string, args []string, _ []byte) (hcrun.Result, error) {
	return r(ctx, name, args)
}

func testApp(t *testing.T, run runner) *app {
	t.Helper()
	s := &stopper{wake: [2]int{-1, -1}}
	s.ctx, s.cancel = context.WithCancel(t.Context())
	return &app{stopper: s, home: t.TempDir(), self: "/bin/false", runner: run}
}

// 画面和尺寸各走一路，先后不定。两种次序都要得到重画后的完整画面。
func TestPictureResizeInEitherOrder(t *testing.T) {
	old, redrawn := "\x1b[H\x1b[2Jold 20x4", "\x1b[H\x1b[2J\x1b[6;25Hcorner"
	for name, run := range map[string]func(*picture){
		"尺寸先到":    func(v *picture) { v.resize(30, 6); v.write([]byte(redrawn)) },
		"画面先到":    func(v *picture) { v.write([]byte(redrawn)); v.resize(30, 6) },
		"画面分两次到":  func(v *picture) { v.write([]byte(redrawn[:9])); v.resize(30, 6); v.write([]byte(redrawn[9:])) },
		"清屏之后有增量": func(v *picture) { v.write([]byte(redrawn)); v.write([]byte("\x1b[1;1Hx\x1b[1;1H ")); v.resize(30, 6) },
	} {
		v := &picture{}
		if err := v.resize(20, 4); err != nil {
			t.Fatal(err)
		}
		v.write([]byte(old))
		run(v)
		if got := v.canvas.Line(5, 0, 30, false); got != strings.Repeat(" ", 24)+"corner" || strings.TrimSpace(v.canvas.Line(0, 0, 30, false)) != "" {
			t.Errorf("%s 得到 %q", name, got)
		}
	}
	v := &picture{}
	v.resize(20, 4)
	for range 40 {
		v.write([]byte(strings.Repeat("x", 64<<10)))
	}
	if len(v.replay) > maxReplay {
		t.Error("重放内容没有上限")
	}
	if v.resize(0, 4) == nil || v.resize(1001, 4) == nil {
		t.Error("接受了异常尺寸")
	}
}

// 只释放自己看到的那个持有者，期间已更换时保留新的。
func TestReleaseOnlyTheExpectedHolder(t *testing.T) {
	t.Setenv("HC_TERMINAL_ID", "t1")
	a := testApp(t, func(context.Context, string, []string) (hcrun.Result, error) {
		return hcrun.Result{Stdout: []byte(`{"address":"t1","state":"live","created_ms":7}`)}, nil
	})
	key := filepath.Join(a.home, "key")
	if err := replace(key, holdRecord{Name: "new", PID: 2, CreatedMS: 7}); err != nil {
		t.Fatal(err)
	}
	if err := a.releaseHold(key, &holdRecord{Name: "old", PID: 1}); err == nil || err.Error() != textHoldReplaced {
		t.Fatal(err)
	}
	if _, err := os.Stat(key); err != nil {
		t.Fatal(err)
	}
	// 持有进程已经不在时清除记录并说明。
	if err := a.releaseHold(key, nil); err == nil || err.Error() != textHoldDead {
		t.Fatal(err)
	}
}

func TestOutputLimitsAndTimeouts(t *testing.T) {
	a := testApp(t, func(ctx context.Context, _ string, args []string) (hcrun.Result, error) {
		switch args[0] {
		case "slow":
			<-ctx.Done()
			return hcrun.Result{}, ctx.Err()
		case "list":
			return hcrun.Result{Stdout: []byte("[]")}, nil
		}
		return hcrun.Result{Code: 3, Stderr: []byte(`{"error":{"kind":"x","message":"没有\u001b[2J权限"}}`)}, nil
	})
	if _, err := a.capture(10*time.Millisecond, "hc", "slow"); err == nil || !strings.Contains(err.Error(), "hc slow 超时") {
		t.Error(err)
	}
	if err := a.ask(time.Second, &struct{}{}, "hc", "list"); err == nil || !strings.Contains(err.Error(), "有效回执") {
		t.Error(err)
	}
	if _, err := a.capture(time.Second, "hc", "fail"); err == nil || err.Error() != "没有 [2J权限" {
		t.Error(err)
	}
	a.stopper.err = exit(143)
	a.stopper.cancel()
	if _, err := a.capture(time.Second, "hc", "slow"); !errors.Is(err, exit(143)) {
		t.Error("中断应优先于超时", err)
	}
}

func TestIdleClock(t *testing.T) {
	hidden, fail := false, false
	act := &activity{idle: 30 * time.Millisecond, hidden: func() (bool, error) {
		if fail {
			return true, errors.New("App 没有答复")
		}
		return hidden, nil
	}}
	tick := func(typed bool) error { act.next = time.Time{}; return act.tick(typed) }
	wait := func() { time.Sleep(40 * time.Millisecond) }
	for _, c := range []struct {
		name         string
		hidden, fail bool
		typed        bool
		want         error
	}{{"在前台", false, false, false, nil}, {"刚到后台", true, false, false, nil}, {"到期但有输入", true, false, true, nil},
		{"无法确认", true, true, false, nil}, {"重新计时", true, false, false, nil}, {"到期", true, false, false, errIdle}} {
		hidden, fail = c.hidden, c.fail
		if err := tick(c.typed); err != c.want {
			t.Errorf("%s %v", c.name, err)
		}
		wait()
	}
}

func TestMirrorLabel(t *testing.T) {
	sp, tb := "sp"+strings.Repeat("a", 32), "tb"+strings.Repeat("b", 32)
	r := row{SpaceID: sp, TabID: tb, Address: "t8"}
	with := func(change func(*row)) row { c := r; change(&c); return c }
	for _, c := range []struct {
		rows []row
		want string
	}{
		{[]row{r, with(func(r *row) { r.Address = "t9" })}, "v1/" + sp + "/" + tb + "/t8,t9"},
		{[]row{with(func(r *row) { r.SpaceID, r.TabID, r.SourceSpace, r.SourceTab = "visits-observe", "x", sp, tb })}, "v1/" + sp + "/" + tb + "/t8"},
		{nil, ""}, {[]row{with(func(r *row) { r.SpaceID = "group-x" })}, ""}, {[]row{with(func(r *row) { r.Address = "remote/t8" })}, ""},
		{[]row{r, with(func(r *row) { r.TabID = "tb" + strings.Repeat("c", 32) })}, ""},
	} {
		if got := mirrorLabel(c.rows); got != c.want {
			t.Errorf("得到 %q，应为 %q", got, c.want)
		}
	}
}

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"ok\x1b[2J\nend\u202e": "ok [2J end", "  a \t b ": "a b", "e\u0301": "é", strings.Repeat("长", 300): strings.Repeat("长", 200), "\xff": "\ufffd",
	} {
		if got := clean(in); got != want {
			t.Errorf("%q 得到 %q", in, got)
		}
	}
	for _, c := range []struct {
		from, width int
		want        string
	}{{0, 4, "a长b"}, {0, 2, "a"}, {2, 2, " b"}, {1, 2, "长"}} {
		if got := clip("a长b", c.from, c.width); got != c.want {
			t.Errorf("%v 得到 %q", c, got)
		}
	}
	if fit("很长的名称", 7) != "很长的…" || fit("短", 7) != "短" || !matches("Space 同名", "SP名") || matches("ab", "ba") {
		t.Error("裁剪或搜索不符")
	}
	// 引用后交给真实的 sh，逐字节取回。
	all := make([]byte, 0, 255)
	for c := 1; c < 256; c++ {
		all = append(all, byte(c))
	}
	out, err := hcrun.Exec{}.Run(t.Context(), "/bin/sh", []string{"-c", remoteCommand(`printf '%s|' "$@"`, string(all), "-n", "", "a\n")}, nil)
	if err != nil || string(out.Stdout) != string(all)+"|-n||a\n|" {
		t.Errorf("%v %q %s", err, out.Stdout, out.Stderr)
	}
}

func TestLockGivesUpOnSignal(t *testing.T) {
	a := testApp(t, nil)
	file := filepath.Join(a.home, "lock")
	f, err := tryLock(file, syscall.LOCK_EX)
	if err != nil || f == nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := a.lock(file, 30*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	a.stopper.err = errInterrupt
	if _, err := a.lock(file, 0); err != errInterrupt {
		t.Error(err)
	}
}

// internal/route 中能传到用户面前的错误都有中文说明，也不要求用户运行 handoff。
func TestRouteErrorsAreTranslated(t *testing.T) {
	n := 0
	for _, file := range []string{"lease.go", "machine.go"} {
		src, err := os.ReadFile("../route/" + file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`apperr\.(?:New\(apperr\.\w+, "\w+", |\w+\()"([^"]+)"`).FindAllStringSubmatch(string(src), -1) {
			// 身份和登记在进入 route 之前已由 hv 核对，alias 和 project 只用于 --via。
			if regexp.MustCompile(`^(invalid (local|remote) core identity|invalid route target|absolute HOME|unknown or invalid alias|project is not|routes\.json)`).MatchString(m[1]) {
				continue
			}
			text := strings.NewReplacer("uncertain%s", "uncertain: cannot reach lab-host\nline two", "%d", "7", "%s", "bbbbbbbbbbbbbbbb").Replace(m[1])
			n++
			if got := message(apperr.InvalidState("%s", text+"; cleanup pending, run handoff routes recover bbbbbbbbbbbbbbbb")); regexp.MustCompile(`[a-z]{3,} [a-z]{3,}`).MatchString(strings.NewReplacer("cannot reach lab-host\nline two", "", "hc machine ls", "", "hc machine bbbbbbbbbbbbbbbb", "").Replace(got)) || strings.Contains(got, "handoff") {
				t.Errorf("%s → %s", text, got)
			}
		}
	}
	if n < 15 {
		t.Error("没有找到足够的错误", n)
	}
}

// 代理始终没有启动时不关闭它的 Tab，用户可能正在使用留下的 shell。
func TestBridgeThatNeverStarts(t *testing.T) {
	defer func(d time.Duration) { startWait = d }(startWait)
	startWait = 50 * time.Millisecond
	key := strings.Repeat("a", 32)
	a := testApp(t, func(_ context.Context, name string, _ []string) (hcrun.Result, error) {
		if name == "herdr-app" {
			return hcrun.Result{Stdout: []byte(`{"spaces":[{"id":"sp1","tabs":[{"id":"tb1","terminals":[{"terminal":"t1"}]}]}]}`)}, nil
		}
		return hcrun.Result{Stdout: []byte(`{"address":"t1","state":"live","created_ms":7,"labels":{"herdr.space":"sp1","herdr.tab":"tb1"},
			"argv":["/bin/zsh","-lic","x","/bin/zsh","/opt/hv","--bridge","` + key + `","0"],"foreground":{"pid":9,"argv":["/bin/zsh","-li"]}}`)}, nil
	})
	item := bridgeItem{Tab: "tb1", Terminal: "t1", CreatedMS: 7}
	r := &record{Key: key, Local: "sp1", Created: []bridgeItem{item}}
	if err := a.awaitBridges(r, item); err == nil || err.Error() != textNotStarted {
		t.Fatal(err)
	}
	// 代理运行过之后立即拒绝，不再等待。
	os.MkdirAll(a.state(), 0o700)
	(&activity{file: a.stateFile(key, 0)}).notify(stateWaiting, "")
	if err := a.awaitBridges(r, item); err == nil || err.Error() != textNotOurs {
		t.Fatal(err)
	}
}

// 已经登记的代理不受时限影响，映射可用后才继续。没有登记的到时退出，不留状态文件。
func TestRegisteredBridgeKeepsWaiting(t *testing.T) {
	defer func(d time.Duration) { registerWait = d }(registerWait)
	registerWait = 50 * time.Millisecond
	t.Setenv("HC_TERMINAL_ID", "t1")
	key := strings.Repeat("a", 32)
	a := testApp(t, func(context.Context, string, []string) (hcrun.Result, error) {
		return hcrun.Result{Stdout: fmt.Appendf(nil, `{"address":"t1","state":"live","created_ms":7,"foreground":{"pid":%d}}`, os.Getpid())}, nil
	})
	os.MkdirAll(a.state(), 0o700)
	if _, _, err := a.awaitRecord(key, 0, "core"); err == nil || err.Error() != textNotReady {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.stateFile(key, 0)); err == nil {
		t.Fatal("没有登记就留下了状态文件")
	}
	r := &record{Key: key, Origin: "core", Local: "sp1", Ready: true, Tabs: [][]row{{{TabID: "x"}}}, Created: []bridgeItem{{Tab: "tb1", Terminal: "t1"}}}
	before := *r
	r.Pending = &journal{Phase: "prepare", Before: &before, Original: []tabName{{ID: "tb1"}}}
	if err := a.save(r); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, _, err := a.awaitRecord(key, 0, "core"); done <- err }()
	select {
	case err := <-done:
		t.Fatal("同步未完成时代理就结束了", err)
	case <-time.After(400 * time.Millisecond):
	}
	if _, err := os.Stat(a.stateFile(key, 0)); err != nil {
		t.Fatal(err)
	}
	if err := a.save(&before); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
