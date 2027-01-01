package route

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/hcrun"
)

// 每个本地 core 与远端 core 对应独立目录。gate 串行化建连、核验及回收，
// in-use 由每次调用持共享锁；异常退出后内核自动释放，无需 PID 超时猜测。
type Manager struct {
	Runner hcrun.Runner
	dir    string
	core   string
}

func stateRoot(getenv func(string) string, local string) (string, error) {
	if !coreRE.MatchString(local) {
		return "", apperr.Invalid("invalid local core identity")
	}
	state := getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(state) {
		if !filepath.IsAbs(getenv("HOME")) {
			return "", apperr.Invalid("absolute HOME required for managed routes")
		}
		state = filepath.Join(getenv("HOME"), ".local", "state")
	}
	return filepath.Join(state, "outrider", "routes", local), nil
}

// Pending 只列当前 core 的临时记录，不扫描项目、不披露 SSH 目标，也不创建目录。
func Pending(getenv func(string) string, local string) ([]string, error) {
	root, err := stateRoot(getenv, local)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ids := []string{}
	for _, entry := range entries {
		if !entry.IsDir() || !coreRE.MatchString(entry.Name()) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, entry.Name(), "owned.json")); err == nil {
			ids = append(ids, entry.Name())
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	return ids, nil
}

func New(r hcrun.Runner, getenv func(string) string, local, remote string) (Manager, error) {
	if !coreRE.MatchString(remote) || local == remote {
		return Manager{}, apperr.Invalid("invalid remote core identity")
	}
	root, err := stateRoot(getenv, local)
	if err != nil {
		return Manager{}, err
	}
	dir := filepath.Join(root, remote)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Manager{}, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		return Manager{}, apperr.Permission("unsafe managed route directory")
	}
	return Manager{Runner: r, dir: dir, core: remote}, nil
}

type journal struct {
	Name string `json:"name"`
	Core string `json:"core_id"`
	Host string `json:"ssh_host"`
}

var ownedRE = regexp.MustCompile(`^hh-[a-z2-7]{26}$`)

// lock 至少尝试一次，被占用时轮询到 ctx 结束，等待期间可以响应中断和清理时限。
// mode 含 LOCK_NB 时不等待。
func (m Manager) lock(ctx context.Context, file string, mode int) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(m.dir, file), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || mode&syscall.LOCK_NB != 0 {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, apperr.New(apperr.ExitRemote, "route_interrupted", "interrupted while another process is changing this route")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (m Manager) path() string { return filepath.Join(m.dir, "owned.json") }

func (m Manager) read() (*journal, error) {
	info, err := os.Lstat(m.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 2048 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		return nil, apperr.Permission("unsafe route journal")
	}
	data, err := os.ReadFile(m.path())
	if err != nil {
		return nil, err
	}
	var j journal
	if json.Unmarshal(data, &j) != nil || j.Core != m.core || !nameRE.MatchString(j.Host) || !ownedRE.MatchString(j.Name) {
		return nil, apperr.InvalidState("invalid route journal; refusing to modify connections")
	}
	return &j, nil
}

func (m Manager) save(j journal) error {
	f, err := os.CreateTemp(m.dir, "new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(j); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), m.path())
}

// 只认工具生成的名字及原有目标。用户改名、改路由、转为常驻时一律保留。
func (j journal) match(ms []Machine) (*Machine, error) {
	for _, v := range ms {
		if v.Name != j.Name {
			continue
		}
		if !v.Temporary || v.Target != j.Host || v.ID != j.Core || v.Via || v.Session != nil {
			return nil, apperr.Permission("temporary route identity changed; check hc machine ls before recovery")
		}
		return &v, nil
	}
	return nil, nil
}

type Lease struct {
	Name string
	// Temporary 是取得时的类型：受管临时连接为 true，借用的连接为 false。
	Temporary bool
	manager   Manager
	use       *os.File
}

// 新建的临时连接首次快照可能仍是 connecting，在此期限内等待原记录，不重发 add。
var connectWait = 8 * time.Second

// 中断后仍要核验并回收自己创建的连接，不沿用已取消的 ctx。
const cleanupWait = 45 * time.Second

func (m Manager) Acquire(ctx context.Context, t Target) (*Lease, error) {
	return m.acquire(ctx, t, false)
}

// AcquireVisit 供 hv 使用。已有连接必须是同一 SSH 目标的常驻直连入口才能借用，
// 其他工具创建的临时连接随时可能被移除，因此拒绝。
func (m Manager) AcquireVisit(ctx context.Context, t Target) (*Lease, error) {
	return m.acquire(ctx, t, true)
}

func (m Manager) acquire(ctx context.Context, t Target, visit bool) (*Lease, error) {
	if t.CoreID != m.core || !nameRE.MatchString(t.SSHHost) {
		return nil, apperr.Invalid("invalid route target")
	}
	gate, err := m.lock(ctx, "gate", syscall.LOCK_EX)
	if err != nil {
		return nil, err
	}
	defer gate.Close()
	return m.obtain(ctx, t, visit)
}

// obtain 在持有 gate 时借用、共用或新建连接。
func (m Manager) obtain(ctx context.Context, t Target, visit bool) (*Lease, error) {
	j, err := m.read()
	if err != nil {
		return nil, err
	}
	busy, err := m.creating(ctx)
	if err != nil {
		return nil, err
	}
	ms, err := machines(ctx, m.Runner)
	if err != nil {
		return nil, err
	}
	if j != nil {
		v, err := j.match(ms)
		if err != nil {
			return nil, err
		}
		if v == nil {
			if busy != nil {
				return nil, busy
			}
			// 上次创建没有成功，或连接已不在。确认没有使用者后清除记录，再按全新的申请处理。
			if state, err := m.cleanup(ctx, true); err == nil && state == "absent" {
				return m.obtain(ctx, t, visit)
			}
			return nil, apperr.InvalidState("temporary route missing; run handoff routes recover %s before retry", m.core)
		}
		if j.Host != t.SSHHost || v.State != "connected" {
			return nil, apperr.InvalidState("managed route unavailable or configuration changed")
		}
	} else {
		var borrowed string
		for _, v := range ms {
			if v.ID != m.core {
				if v.Target == t.SSHHost {
					return nil, apperr.Permission("SSH target already bound to a different or unknown core")
				}
				continue
			}
			if visit && (v.Temporary || !v.Matches(t)) {
				return nil, apperr.Permission("existing route does not match the requested entry")
			}
			if v.State != "connected" || borrowed != "" || !nameRE.MatchString(v.Name) {
				return nil, apperr.InvalidState("existing route ambiguous or offline")
			}
			borrowed = v.Name
		}
		if borrowed != "" {
			return &Lease{Name: borrowed}, nil
		}
		return m.create(ctx, journal{Name: "hh-" + strings.ToLower(rand.Text()[:26]), Core: m.core, Host: t.SSHHost})
	}
	use, err := m.lock(ctx, "in-use", syscall.LOCK_SH)
	if err != nil {
		return nil, err
	}
	return &Lease{Name: j.Name, Temporary: true, manager: m, use: use}, nil
}

// create 在持有 gate 时新建连接。本地的锁和记录全部就绪后才调用 hc，
// 避免连接已建立却无法持有或找回。
func (m Manager) create(ctx context.Context, j journal) (_ *Lease, err error) {
	use, err := m.lock(ctx, "in-use", syscall.LOCK_SH)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			use.Close()
		}
	}()
	marker, err := m.markCreating(ctx)
	if err != nil {
		return nil, err
	}
	defer marker.Close()
	if ctx.Err() != nil {
		os.Remove(marker.Name())
		return nil, apperr.New(apperr.ExitRemote, "route_interrupted", "interrupted before the route was created")
	}
	// 建连前记下唯一名字。中途退出时，即使没有回执也能核验已创建的关联。
	if err := m.save(j); err != nil {
		os.Remove(marker.Name())
		return nil, err
	}
	// add 不随中断取消：中途杀掉 hc 无法判断连接是否已建立。完成后再处理中断。
	// hc 返回不代表连接已经可见：失败、超时或刚返回时请求都可能稍后生效。
	// 因此只有亲眼看到连接就绪，或 cleanup 确认移除后，才删除标记。其余情况从现在起重新计时。
	res, err := m.add(context.WithoutCancel(ctx), j, marker)
	m.touchCreating()
	if err != nil || res.Code != 0 {
		return nil, apperr.New(apperr.ExitRemote, "route_uncertain", "temporary route creation uncertain%s; check hc machine ls and run handoff routes recover %s", hcReason(res), m.core)
	}
	if err := m.settle(ctx, j); err != nil {
		m.touchCreating()
		// 先放下自己的使用权，回收时才能确认没有其他使用者。
		use.Close()
		return nil, m.abandon(ctx, j, err)
	}
	if err := os.Remove(marker.Name()); err != nil {
		use.Close()
		return nil, m.abandon(ctx, j, err)
	}
	return &Lease{Name: j.Name, Temporary: true, manager: m, use: use}, nil
}

func (m Manager) add(ctx context.Context, j journal, marker *os.File) (hcrun.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	args := []string{"machine", "add", "--temp", "--name", j.Name, "--json", j.Host}
	if h, ok := m.Runner.(hcrun.HoldingRunner); ok {
		return h.RunHolding(ctx, "hc", args, marker)
	}
	return m.Runner.Run(ctx, "hc", args, nil)
}

const maxReason = 200

// hcReason 取出 hc 给出的错误说明，整理成一行。没有可识别的说明时为空。
func hcReason(res hcrun.Result) string {
	for _, data := range [][]byte{res.Stderr, res.Stdout} {
		var reply struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &reply) != nil {
			continue
		}
		text := []rune(strings.Join(strings.Fields(strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return ' '
		}, reply.Error.Message)), " "))
		if len(text) > maxReason {
			text = append(text[:maxReason], '…')
		}
		if len(text) > 0 {
			return ": " + string(text)
		}
	}
	return ""
}

const creatingFile = "creating"

// createGrace 是创建结果不明时的宽限期。在此期间查不到连接不能当作没有创建。
var createGrace = 60 * time.Second

// markCreating 标记创建正在进行。锁由 hc 子进程继承，即使本进程被强制结束，
// 其他进程仍能看出创建尚未结束。
func (m Manager) markCreating(ctx context.Context) (*os.File, error) {
	f, err := m.lock(ctx, creatingFile, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, apperr.New(apperr.ExitRemote, "route_creating", "another route creation has not finished; retry later")
	}
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if err := os.Chtimes(f.Name(), now, now); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (m Manager) touchCreating() {
	now := time.Now()
	_ = os.Chtimes(filepath.Join(m.dir, creatingFile), now, now)
}

// creating 判断先前的创建是否可能仍会生效，是则 busy 说明原因。确认就绪或已回收的创建没有标记。
// 必须在取连接快照之前调用，否则创建恰好在两者之间完成时会被误判为不存在。
func (m Manager) creating(ctx context.Context) (busy, err error) {
	info, err := os.Lstat(filepath.Join(m.dir, creatingFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f, err := m.lock(ctx, creatingFile, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return apperr.New(apperr.ExitRemote, "route_creating", "temporary route is still being created; retry later"), nil
	}
	if err != nil {
		return nil, err
	}
	f.Close()
	if left := createGrace - time.Since(info.ModTime()); left > 0 {
		return apperr.New(apperr.ExitRemote, "route_creating", "temporary route may still appear after an unconfirmed creation; retry in about %d seconds", int(math.Ceil(left.Seconds()))), nil
	}
	return nil, nil
}

func (m Manager) pending(cause error) error {
	e := *apperr.From(cause)
	e.Message += "; cleanup pending, run handoff routes recover " + m.core
	return &e
}

// settle 等待刚创建的连接就绪。connecting 阶段可能还没有远端身份，此时只继续等待。
func (m Manager) settle(ctx context.Context, j journal) error {
	deadline := time.Now().Add(connectWait)
	for {
		if ctx.Err() != nil {
			return apperr.New(apperr.ExitRemote, "route_interrupted", "interrupted before the route was ready")
		}
		ms, err := machines(ctx, m.Runner)
		if err != nil {
			return err
		}
		waiting := true
		for _, v := range ms {
			if v.Name == j.Name && (v.State != "connecting" || v.ID != "") {
				if _, err := j.match(ms); err != nil {
					return err
				}
				if v.State == "connected" {
					return nil
				}
				waiting = v.State == "connecting"
			}
		}
		if !waiting || time.Now().After(deadline) {
			return apperr.New(apperr.ExitRemote, "route_unavailable", "temporary route not connected; verify routes before retry")
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// abandon 回收刚创建但没能交付的连接。只有看到身份吻合的原连接才移除，
// 看不到或无法核验时保留记录，由 routes recover 处理。
func (m Manager) abandon(ctx context.Context, j journal, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupWait)
	defer cancel()
	ms, err := machines(ctx, m.Runner)
	if err != nil {
		return m.pending(cause)
	}
	if v, err := j.match(ms); err != nil || v == nil {
		return m.pending(cause)
	}
	if _, err := m.cleanup(ctx, false); err != nil {
		return m.pending(cause)
	}
	return cause
}

// Release 永远不移除借用的路由。真实连接由最后一个调用者回收。
func (l *Lease) Release(ctx context.Context) error {
	if l.use == nil {
		return nil
	}
	gate, err := l.manager.lock(ctx, "gate", syscall.LOCK_EX)
	if err != nil {
		l.use.Close()
		l.use = nil
		return err
	}
	defer gate.Close()
	l.use.Close()
	l.use = nil
	_, err = l.manager.cleanup(ctx, false)
	return err
}

func (m Manager) Recover(ctx context.Context) (string, error) {
	gate, err := m.lock(ctx, "gate", syscall.LOCK_EX)
	if err != nil {
		return "", err
	}
	defer gate.Close()
	return m.cleanup(ctx, false)
}

// cleanup 在持有 gate 时核验并回收本工具的连接。onlyRecord 时只清除连接已不存在的记录，
// 连接仍在就原样保留并返回 present。
func (m Manager) cleanup(ctx context.Context, onlyRecord bool) (string, error) {
	exclusive, err := m.lock(ctx, "in-use", syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return "in_use", nil
	}
	if err != nil {
		return "", err
	}
	defer exclusive.Close()
	j, err := m.read()
	if err != nil {
		return "", err
	}
	if j == nil {
		return "unmanaged", nil
	}
	busy, err := m.creating(ctx)
	if err != nil {
		return "", err
	}
	ms, err := machines(ctx, m.Runner)
	if err != nil {
		return "", err
	}
	v, err := j.match(ms)
	if err != nil {
		return "", err
	}
	if v == nil && busy != nil {
		return "creating", nil
	}
	if v != nil && onlyRecord {
		return "present", nil
	}
	state := "absent"
	if v != nil {
		if _, err := hc(ctx, m.Runner, "machine", "rm", j.Name, "--json"); err != nil {
			return "", err
		}
		after, err := machines(ctx, m.Runner)
		if err != nil {
			return "", err
		}
		for _, item := range after {
			if item.Name == j.Name {
				return "", apperr.InvalidState("route removal unconfirmed")
			}
		}
		state = "removed"
	}
	if err := os.Remove(filepath.Join(m.dir, creatingFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return state, os.Remove(m.path())
}
