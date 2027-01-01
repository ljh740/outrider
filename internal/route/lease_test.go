package route

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/hcrun"
)

var home = Target{CoreID: "bbbbbbbbbbbbbbbb", SSHHost: "work-laptop"}

type fakeHC struct {
	mu                         sync.Mutex
	machines                   []Machine
	adds, removes              int
	uncertain, rmFail, replace bool
	state                      string
	failure                    *hcrun.Result // add 返回它，且不创建连接
	onList                     func()        // 每次列出连接之前执行，持有 mu
}

func (f *fakeHC) Run(_ context.Context, name string, args []string, stdin []byte) (hcrun.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name != "hc" || len(args) < 3 || args[0] != "machine" || len(stdin) != 0 {
		return hcrun.Result{}, errors.New("unexpected command")
	}
	switch args[1] {
	case "ls":
		if f.onList != nil {
			f.onList()
		}
		data, _ := json.Marshal(map[string]any{"machines": f.machines})
		return hcrun.Result{Stdout: data}, nil
	case "add":
		if len(args) != 7 || args[2] != "--temp" || args[3] != "--name" || !ownedRE.MatchString(args[4]) || args[5] != "--json" || args[6] != home.SSHHost {
			return hcrun.Result{}, errors.New("unexpected add")
		}
		f.adds++
		if f.failure != nil {
			return *f.failure, nil
		}
		f.machines = append(f.machines, Machine{Name: args[4], ID: home.CoreID, Temporary: true, Target: home.SSHHost, State: "connected"})
		if f.state != "" {
			f.machines[0].State = f.state
		}
		if f.replace {
			f.machines[0].ID = "otheridentity"
		}
		if f.uncertain {
			return hcrun.Result{}, context.DeadlineExceeded
		}
		return hcrun.Result{}, nil
	case "rm":
		if len(args) != 4 || args[3] != "--json" || len(f.machines) != 1 || args[2] != f.machines[0].Name {
			return hcrun.Result{}, errors.New("unexpected rm")
		}
		f.removes++
		if !f.rmFail {
			f.machines = []Machine{}
		}
		return hcrun.Result{}, nil
	default:
		return hcrun.Result{}, errors.New("unexpected operation")
	}
}

func testManager(t *testing.T, f *fakeHC) Manager {
	t.Helper()
	dir := t.TempDir()
	m, err := New(f, func(k string) string {
		if k == "HOME" {
			return dir
		}
		return ""
	}, "aaaaaaaaaaaaaaaa", home.CoreID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestConcurrentCallsOnlyReleaseLast(t *testing.T) {
	f := &fakeHC{machines: []Machine{}}
	m := testManager(t, f)
	ctx := t.Context()
	const n = 10
	leases := make([]*Lease, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			l, err := m.Acquire(ctx, home)
			if err != nil {
				t.Error(err)
				return
			}
			leases[i] = l
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	for _, l := range leases {
		if l.Name != leases[0].Name {
			t.Fatal(l.Name)
		}
	}
	if v, err := m.Recover(ctx); err != nil || v != "in_use" {
		t.Fatal(v, err)
	}
	for _, l := range leases[1:] {
		wg.Go(func() {
			if err := l.Release(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if f.adds != 1 || f.removes != 0 {
		t.Fatal(f)
	}
	if err := leases[0].Release(ctx); err != nil {
		t.Fatal(err)
	}
	if f.removes != 1 || len(f.machines) != 0 {
		t.Fatal(f)
	}
	if _, err := os.Lstat(m.path()); !os.IsNotExist(err) {
		t.Fatalf("unexpected journal %v", err)
	}
}

func TestNeverTakeOverExistingConnections(t *testing.T) {
	for _, temp := range []bool{false, true} {
		f := &fakeHC{machines: []Machine{{ID: home.CoreID, Name: "saved", Target: "another-alias", Temporary: temp, State: "connected"}}}
		m := testManager(t, f)
		lease, err := m.Acquire(t.Context(), home)
		if err != nil || lease.Name != "saved" {
			t.Fatal(lease, err)
		}
		if err = lease.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
		if status, err := m.Recover(t.Context()); err != nil || status != "unmanaged" {
			t.Fatal(status, err)
		}
		f.machines[0].State = "offline"
		if _, err = m.Acquire(t.Context(), home); err == nil {
			t.Fatal("borrowed offline route")
		}
		if f.adds != 0 || f.removes != 0 {
			t.Fatal(f)
		}
	}
}

func TestOwnershipRecheckedAfterInterruption(t *testing.T) {
	ctx := t.Context()
	f := &fakeHC{machines: []Machine{}, uncertain: true}
	m := testManager(t, f)
	if _, err := m.Acquire(ctx, home); err == nil {
		t.Fatal("uncertain route accepted")
	}
	if f.adds != 1 || f.removes != 0 {
		t.Fatal(f)
	}
	actual := f.machines[0]
	for _, edit := range []func(*Machine){
		func(v *Machine) { v.Temporary = false }, func(v *Machine) { v.Target = "different" },
		func(v *Machine) { v.ID = "different" }, func(v *Machine) { v.Via = true }, func(v *Machine) { s := "other"; v.Session = &s },
	} {
		changed := actual
		edit(&changed)
		f.machines[0] = changed
		if _, err := m.Recover(ctx); err == nil || f.removes != 0 {
			t.Fatal("modified route must be preserved")
		}
	}
	f.machines[0] = actual
	f.rmFail = true
	if _, err := m.Recover(ctx); err == nil {
		t.Fatal("did not verify removal")
	}
	f.rmFail = false
	if status, err := m.Recover(ctx); err != nil || status != "removed" {
		t.Fatal(status, err)
	}
	if status, err := m.Recover(ctx); err != nil || status != "unmanaged" {
		t.Fatal(status, err)
	}
}

// hv 与 --via 使用同一把锁和同一条受管连接。
func TestVisitAndLedgerShareOneConnection(t *testing.T) {
	f := &fakeHC{machines: []Machine{}}
	m := testManager(t, f)
	a, err := m.AcquireVisit(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Acquire(t.Context(), home)
	if err != nil || a.Name != b.Name || f.adds != 1 {
		t.Fatal(b, err, f.adds)
	}
	if err = a.Release(t.Context()); err != nil || f.removes != 0 {
		t.Fatal("提前移除", err)
	}
	if err = a.Release(t.Context()); err != nil || f.removes != 0 {
		t.Fatal("重复释放影响了其他使用者", err)
	}
	if err = b.Release(t.Context()); err != nil || f.removes != 1 {
		t.Fatal(err)
	}
}

// 等待其他进程时可以中断，释放也受时限约束。未能回收时记录保留。
func TestLockWaitHonoursContext(t *testing.T) {
	f := &fakeHC{machines: []Machine{}}
	m := testManager(t, f)
	lease, err := m.Acquire(t.Context(), home)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := m.lock(t.Context(), "gate", syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := m.Acquire(short, home); err == nil {
		t.Fatal("没有等待门锁")
	}
	if err := lease.Release(short); err == nil || f.removes != 0 {
		t.Fatal(err)
	}
	gate.Close()
	if state, err := m.Recover(t.Context()); err != nil || state != "removed" {
		t.Fatal(state, err)
	}
}

// hc 超时后请求可能仍会生效。宽限期内保留记录，过后才当作没有创建。
func TestUncertainCreationHasGracePeriod(t *testing.T) {
	old := createGrace
	t.Cleanup(func() { createGrace = old })
	createGrace = time.Hour
	f := &fakeHC{machines: []Machine{}, uncertain: true}
	m := testManager(t, f)
	if _, err := m.Acquire(t.Context(), home); err == nil {
		t.Fatal("接受了不确定的结果")
	}
	late := f.machines
	f.machines = []Machine{}
	if state, err := m.Recover(t.Context()); err != nil || state != "creating" {
		t.Fatal(state, err)
	}
	if _, err := m.Acquire(t.Context(), home); err == nil || f.adds != 1 {
		t.Fatal("重复创建", err)
	}
	f.machines = late
	if state, err := m.Recover(t.Context()); err != nil || state != "removed" || f.removes != 1 {
		t.Fatal(state, err)
	}
	if _, err := m.Acquire(t.Context(), home); err == nil {
		t.Fatal("接受了不确定的结果")
	}
	f.machines = []Machine{}
	createGrace = 0
	if state, err := m.Recover(t.Context()); err != nil || state != "absent" {
		t.Fatal(state, err)
	}
}

func TestMissingRouteNamesTheCore(t *testing.T) {
	f := &fakeHC{machines: []Machine{}}
	m := testManager(t, f)
	if _, err := m.Acquire(t.Context(), home); err != nil {
		t.Fatal(err)
	}
	f.machines = []Machine{}
	// 连接已不在，但仍有使用者，不能自行清理。提示的命令须能直接执行。
	if _, err := m.Acquire(t.Context(), home); err == nil || !strings.Contains(err.Error(), "run handoff routes recover "+home.CoreID+" before retry") {
		t.Fatal(err)
	}
}

func setGrace(t *testing.T, d time.Duration) {
	old := createGrace
	t.Cleanup(func() { createGrace = old })
	createGrace = d
}

func TestCreationFailureExplainsWhy(t *testing.T) {
	const tail = "; check hc machine ls and run handoff routes recover bbbbbbbbbbbbbbbb"
	reply := func(message string) string {
		b, _ := json.Marshal(map[string]any{"error": map[string]string{"kind": "unreachable", "message": message}})
		return string(b)
	}
	long := strings.Repeat("网", 300)
	for name, c := range map[string]struct {
		res  hcrun.Result
		want string
	}{
		"标准错误": {hcrun.Result{Stderr: []byte(reply("cannot reach lab-host: timed out"))}, ": cannot reach lab-host: timed out"},
		"标准输出": {hcrun.Result{Stdout: []byte(reply("hc is not installed on lab-host"))}, ": hc is not installed on lab-host"},
		"控制字符": {hcrun.Result{Stderr: []byte(reply("a\r\n\x1b[31mb\t\u202ec\x00 "))}, ": a [31mb c"},
		"过长":   {hcrun.Result{Stderr: []byte(reply(long))}, ": " + long[:200*len("网")] + "…"},
		"不是对象": {hcrun.Result{Stderr: []byte("panic: /private/path")}, ""},
		"没有说明": {hcrun.Result{Stderr: []byte(`{"error":{"kind":"x"}}`)}, ""},
		"只有空白": {hcrun.Result{Stderr: []byte(reply("\n \t"))}, ""},
		"类型不符": {hcrun.Result{Stderr: []byte(`{"error":"x"}`)}, ""},
		"没有输出": {hcrun.Result{}, ""},
	} {
		c.res.Code = 1
		m := testManager(t, &fakeHC{machines: []Machine{}, failure: &c.res})
		_, err := m.Acquire(t.Context(), home)
		if e := apperr.From(err); err == nil || e.Code != "route_uncertain" || e.Message != "temporary route creation uncertain"+c.want+tail {
			t.Errorf("%s：%v", name, err)
		}
	}
}

// 创建失败后，宽限期内拒绝并说明还要等多久，过后自动清除记录并重新创建。
func TestExpiredFailureIsClearedAutomatically(t *testing.T) {
	setGrace(t, time.Hour)
	for _, visit := range []bool{false, true} {
		f := &fakeHC{machines: []Machine{}, failure: &hcrun.Result{Code: 1}}
		m := testManager(t, f)
		if _, err := m.acquire(t.Context(), home, visit); err == nil {
			t.Fatal("接受了失败的创建")
		}
		old := time.Now().Add(-time.Hour + 30*time.Second)
		if err := os.Chtimes(filepath.Join(m.dir, creatingFile), old, old); err != nil {
			t.Fatal(err)
		}
		_, err := m.acquire(t.Context(), home, visit)
		if e := apperr.From(err); err == nil || e.Code != "route_creating" || !regexp.MustCompile(`retry in about (29|30) seconds`).MatchString(e.Message) || f.adds != 1 {
			t.Fatal(err, f.adds)
		}
		// 仍然连不上：再次说明原因，并重新计时，不会连续创建。
		old = old.Add(-time.Minute)
		if err := os.Chtimes(filepath.Join(m.dir, creatingFile), old, old); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if _, err := m.acquire(t.Context(), home, visit); err == nil || f.adds != 2 {
				t.Fatal(err, f.adds)
			}
		}
		if err := os.Chtimes(filepath.Join(m.dir, creatingFile), old, old); err != nil {
			t.Fatal(err)
		}
		f.failure = nil
		var wg sync.WaitGroup
		leases := make([]*Lease, 2)
		for i := range leases {
			wg.Go(func() {
				l, err := m.acquire(t.Context(), home, visit)
				if err != nil {
					t.Error(err)
				}
				leases[i] = l
			})
		}
		wg.Wait()
		if t.Failed() || f.adds != 3 || f.removes != 0 || len(f.machines) != 1 || leases[0].Name != leases[1].Name {
			t.Fatal("并发申请应只新建一次", f.adds, f.removes, f.machines)
		}
		for _, l := range leases {
			if err := l.Release(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if f.removes != 1 || len(f.machines) != 0 {
			t.Fatal(f.removes, f.machines)
		}
	}
}

// 不能确认安全时保持拒绝：不清除记录，不移除连接，也不新建。
func TestExpiredRecordIsKeptWhenUnsafe(t *testing.T) {
	setGrace(t, 0)
	start := func() (*fakeHC, Manager, *Lease) {
		f := &fakeHC{machines: []Machine{}}
		m := testManager(t, f)
		l, err := m.Acquire(t.Context(), home)
		if err != nil {
			t.Fatal(err)
		}
		return f, m, l
	}
	refused := func(f *fakeHC, m Manager) {
		t.Helper()
		if _, err := m.Acquire(t.Context(), home); err == nil {
			t.Fatal("应当拒绝")
		}
		if _, err := os.Lstat(m.path()); err != nil || f.adds != 1 || f.removes != 0 {
			t.Fatal(err, f.adds, f.removes)
		}
	}
	// 连接已消失，但仍有使用者。使用者离开后才恢复。
	f, m, l := start()
	f.machines = []Machine{}
	refused(f, m)
	l.use.Close()
	if l, err := m.Acquire(t.Context(), home); err != nil || f.adds != 2 || f.removes != 0 {
		t.Fatal(err, f.adds, f.removes)
	} else if err := l.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	// 连接仍在，只是离线，或身份已经改变。
	for _, change := range []func(*Machine){func(v *Machine) { v.State = "offline" }, func(v *Machine) { v.Temporary = false }, func(v *Machine) { v.Target = "other" }} {
		f, m, l = start()
		l.use.Close()
		change(&f.machines[0])
		refused(f, m)
		if len(f.machines) != 1 {
			t.Fatal("移除了仍存在的连接")
		}
	}
	// 第一次没有看到，清理前又出现：保留连接。
	f, m, l = start()
	l.use.Close()
	own := f.machines
	f.machines = []Machine{}
	lists := 0
	f.onList = func() {
		if lists++; lists == 2 {
			f.machines = own
		}
	}
	refused(f, m)
	if lists != 2 || len(f.machines) != 1 {
		t.Fatal(lists, f.machines)
	}
	// 清除后发现他人的连接指向同一目标：不移除，也不另建。
	f, m, l = start()
	l.use.Close()
	f.machines = []Machine{{Name: "mine", ID: "cccccccccccccccc", Target: home.SSHHost, State: "connected"}}
	if _, err := m.Acquire(t.Context(), home); err == nil || f.adds != 1 || f.removes != 0 || len(f.machines) != 1 {
		t.Fatal(err, f.adds, f.removes)
	}
}

func TestNeverConnectedRouteIsRemoved(t *testing.T) {
	old := connectWait
	connectWait = 150 * time.Millisecond
	t.Cleanup(func() { connectWait = old })
	f := &fakeHC{machines: []Machine{}, state: "connecting"}
	m := testManager(t, f)
	if _, err := m.Acquire(t.Context(), home); err == nil {
		t.Fatal("接受了未连上的路由")
	}
	if f.adds != 1 || f.removes != 1 || len(f.machines) != 0 {
		t.Fatal(f.adds, f.removes, f.machines)
	}
	if _, err := os.Lstat(m.path()); !os.IsNotExist(err) {
		t.Fatal("记录没有清除", err)
	}
}

func TestRejectWrongCoreAndBadJournal(t *testing.T) {
	f := &fakeHC{machines: []Machine{}, replace: true}
	m := testManager(t, f)
	if _, err := m.Acquire(t.Context(), home); err == nil || f.removes != 0 {
		t.Fatal("wrong core")
	}
	if err := os.WriteFile(m.path(), []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Recover(t.Context()); err == nil || f.removes != 0 {
		t.Fatal("invalid journal")
	}
}
