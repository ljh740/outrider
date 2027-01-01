package hv

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/localconfig"
	"github.com/ljh740/outrider/internal/route"
)

const (
	defaultIdle = 300              // 空闲多少秒后释放连接
	maxIdle     = 900              // 空闲时间的上限，也是单次持有的秒数上限
	readyWait   = 5 * time.Second  // 命令结束后最多再等持有者就绪的时间
	openWait    = 48 * time.Second // 建立或释放连接的时限
)

var (
	nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	coreRE = regexp.MustCompile(`^[a-zA-Z0-9]{8,64}$`)
)

// target 是 hv.json 中登记的一台设备。
type target struct {
	Kind    string `json:"kind"` // app 或 core
	SSHHost string `json:"ssh_host"`
	CoreID  string `json:"core_id"`
}

// UnmarshalJSON 只认原样的键名，标签仅用于写入。
func (t *target) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	err := json.Unmarshal(data, &fields)
	for key, to := range map[string]*string{"kind": &t.Kind, "ssh_host": &t.SSHHost, "core_id": &t.CoreID} {
		if err == nil {
			err = json.Unmarshal(fields[key], to)
		}
	}
	return err
}

func configDir(home string) string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(home, ".config")
}

func (a *app) config() string { return filepath.Join(configDir(a.home), "outrider/hv.json") }

// document 读取登记文件的原文，没有文件时为空。文件必须只能由本人修改。
func (a *app) document() (json.RawMessage, error) {
	var raw json.RawMessage
	_, err := localconfig.Read(os.Getenv, "hv.json", &raw)
	var e *apperr.Error
	if errors.As(err, &e) {
		if e.Code == "permission_denied" {
			return nil, fmt.Errorf(textUnsafeConfig, a.config())
		}
		return nil, fmt.Errorf(textBadConfig, a.config())
	}
	return raw, err
}

// targets 按文件中的顺序保存登记的设备。
type targets struct {
	names []string
	by    map[string]target
}

func (t *targets) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &t.by); err != nil || t.by == nil {
		return errors.New("routes must be an object")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.Token()
	for d.More() {
		name, _ := d.Token()
		var skip json.RawMessage
		if d.Decode(&skip) == nil && !slices.Contains(t.names, name.(string)) {
			t.names = append(t.names, name.(string))
		}
	}
	return nil
}

func (a *app) targets() (targets, error) {
	raw, err := a.document()
	if err != nil || raw == nil {
		return targets{}, err
	}
	// 键名按原样匹配。结构体字段不区分大小写，大小写不同的另一组键会改变授信的对象。
	var doc map[string]json.RawMessage
	var schema int
	var routes targets
	bad := json.Unmarshal(raw, &doc) != nil || json.Unmarshal(doc["schema"], &schema) != nil || schema != 1 ||
		json.Unmarshal(doc["routes"], &routes) != nil || routes.by == nil
	for name, t := range routes.by {
		bad = bad || !nameRE.MatchString(name) || !nameRE.MatchString(t.SSHHost) || !coreRE.MatchString(t.CoreID) || t.Kind != "app" && t.Kind != "core"
	}
	if bad {
		return targets{}, fmt.Errorf(textBadConfig, a.config())
	}
	return routes, nil
}

// target 查找登记，known 为假表示应经 SSH 访问。
func (a *app) target(host string) (t target, known bool, err error) {
	all, err := a.targets()
	t, known = all.by[host]
	return t, known, err
}

// check 在申请连接之前确认登记和终端身份。
func (a *app) check(host string) (target, error) {
	t, known, err := a.target(host)
	switch {
	case err != nil:
		return t, err
	case !known:
		return t, fmt.Errorf(textUnknownTarget, clean(host), a.config())
	case owner() == "":
		return t, errors.New(textNeedTerminal)
	}
	return t, nil
}

// link 是一条可用的 HC 连接。持有进程据此回报，也保存在持有记录中。
type link struct {
	Name      string `json:"name"`
	Local     string `json:"local"`
	CoreID    string `json:"core_id"`
	SSHHost   string `json:"ssh_host"`
	Temporary bool   `json:"temporary"` // 为假时是借用的常驻连接
}

func (l link) reaches(t target) bool { return l.CoreID == t.CoreID && l.SSHHost == t.SSHHost }

type leaseReply struct {
	Ready *link  `json:"ready,omitempty"`
	Error string `json:"error,omitempty"`
}

// serveLease 是隐藏子命令 _lease：持有一条连接，直到标准输入关闭或收到信号。
// 它是独立的进程，前台的 hv 被强制结束时，标准输入随之关闭，连接仍能释放。
func (a *app) serveLease(host string) error {
	// 调用者崩溃后写回报会断管，默认行为是立即退出，来不及释放连接。
	signal.Ignore(syscall.SIGPIPE)
	ctx, release := context.WithCancel(a.context())
	defer release()
	go func() {
		io.ReadFull(os.Stdin, make([]byte, 1))
		release()
	}()
	reply := func(r leaseReply) error { return json.NewEncoder(os.Stdout).Encode(r) }
	lease, info, core, err := a.acquire(ctx, host)
	if err == nil {
		if err = reply(leaseReply{Ready: info}); err == nil {
			<-ctx.Done()
		}
	}
	// Core 已停止时连接随之结束。此时调用 hc 会把 Core 重新启动，因此只留下记录，由下次使用者处理。
	if lease != nil && a.running() {
		cleanup, cancel := context.WithTimeout(context.Background(), openWait-3*time.Second)
		defer cancel()
		if lease.Release(cleanup) != nil {
			reply(leaseReply{Error: fmt.Sprintf(textCleanup, core)})
			return exit(4)
		}
	}
	if err != nil {
		reply(leaseReply{Error: message(err)})
		return exit(1)
	}
	return nil
}

func message(err error) string {
	var e *apperr.Error
	if !errors.As(err, &e) {
		return err.Error()
	}
	text := e.Message
	for _, t := range routeTexts {
		text = regexp.MustCompile(`(?s)`+t[0]).ReplaceAllString(text, t[1])
	}
	return text
}

func (a *app) acquire(ctx context.Context, host string) (*route.Lease, *link, string, error) {
	t, err := a.check(host)
	if err != nil {
		return nil, nil, "", err
	}
	self, err := a.actor()
	if err != nil {
		return nil, nil, "", err
	}
	want := route.Target{CoreID: t.CoreID, SSHHost: t.SSHHost}
	m, err := route.New(a.runner, os.Getenv, self.MachineID, t.CoreID)
	if err != nil {
		return nil, nil, "", err
	}
	lease, err := m.AcquireVisit(ctx, want)
	if err != nil {
		return nil, nil, "", err
	}
	// 回读实际连接后才交付。借用的常驻连接若变成临时连接，随时可能被其所有者移除。
	v, err := route.Connected(ctx, a.runner, lease.Name)
	if err == nil && (!v.Matches(want) || v.Temporary != lease.Temporary) {
		err = errors.New(textRouteChanged)
	}
	return lease, &link{v.Name, self.MachineID, v.ID, v.Target, v.Temporary}, t.CoreID, err
}

// held 是由子进程持有的连接，用完后 release。
type held struct {
	link
	proc   *child
	stdin  io.Closer
	out    *bufio.Reader
	key    string
	report func(string) // 释放没有得到确认时的提示
}

// unchanged 确认登记仍是开始操作时的 t。用户在等待期间改了登记，就不能再用原来的连接。
func (a *app) unchanged(host string, t target) error {
	now, err := a.check(host)
	if err == nil && now != t {
		err = errors.New(textConfigChanged)
	}
	return err
}

// lease 取得到 t 的连接。origin 为空时使用本机 Core。
func (a *app) lease(host string, t target, origin string) (*held, error) {
	if err := a.unchanged(host, t); err != nil {
		return nil, err
	}
	if origin == "" {
		var err error
		if origin, err = a.local(); err != nil {
			return nil, err
		}
	}
	c := exec.Command(a.self, "_lease", host)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // 不随终端的 Ctrl+C 一起结束
	stdin, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	c.Stdout = w
	h := &held{stdin: stdin, out: bufio.NewReader(r), key: a.holdKey(host, origin), report: func(s string) { fmt.Fprintln(os.Stderr, s) }}
	h.proc, err = start(c)
	w.Close()
	if err != nil {
		r.Close()
		return nil, err
	}
	line, err := a.firstLine(h.out, openWait)
	var reply leaseReply
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		err = errors.New(textLeaseTimeout)
	case err != nil:
	case json.Unmarshal([]byte(line), &reply) != nil || reply.Ready == nil:
		if err = errors.New(textNoRoute); reply.Error != "" {
			err = errors.New(clean(reply.Error))
		}
	default:
		h.link = *reply.Ready
		if err = a.unchanged(host, t); err == nil && (h.Local != origin || !h.reaches(t)) {
			err = errors.New(textRouteChanged)
		}
	}
	if err != nil {
		h.release()
		return nil, err
	}
	touch(h.key)
	return h, nil
}

func (h *held) release() {
	h.stdin.Close()
	touch(h.key)
	h.proc.stop(openWait, 3*time.Second)
	if !h.proc.ProcessState.Success() && h.CoreID != "" {
		h.report(fmt.Sprintf(textCleanup, h.CoreID))
	}
}

// 每个终端对每台设备保存一份持有记录。同名的 .lock 由持有者占用，.released 是最近一次主动断开，
// .warning 是没有得到确认的清理，.recover 让并发的命令依次恢复离线的连接。
func (a *app) holdKey(host, origin string) string {
	data, _ := json.Marshal([]string{origin, owner(), host})
	sum := sha256.Sum256(data)
	return filepath.Join(a.state(), "holds", hex.EncodeToString(sum[:]))
}

type holdRecord struct {
	Host      string `json:"host"`
	Name      string `json:"name"`
	Owner     string `json:"owner"`
	Core      string `json:"core"`
	PID       int    `json:"pid"`
	CreatedMS int64  `json:"created_ms"`
	Idle      int    `json:"idle"`
	Route     link   `json:"route"`
}

func readHold(key string) (r holdRecord, err error) {
	data, err := os.ReadFile(key)
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	return
}

// touch 推迟空闲释放。没有持有者时不创建记录，记录不可用时不影响命令。
func touch(key string) { now := time.Now(); os.Chtimes(key, now, now) }

// isHeld 判断是否已有持有者，包括正在建立或释放的。
func isHeld(key string) bool {
	f, err := os.Open(key + ".lock")
	if err != nil {
		return false
	}
	defer f.Close()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == syscall.EWOULDBLOCK
}

func releasedSince(key string, begin time.Time) bool {
	info, err := os.Stat(key + ".released")
	return err == nil && !info.ModTime().Before(begin)
}

// reuse 供短命令使用：自己取得连接执行，同时留下与 connect 相同的持有者，空闲后释放。
// run 开始后就不再重试，远端命令最多执行一次。
func (a *app) reuse(host string, once bool, run func(link) error) error {
	t, err := a.check(host)
	if err != nil {
		return err
	}
	origin, err := a.local()
	if err != nil {
		return err
	}
	key, begin := a.holdKey(host, origin), time.Now()
	shared := isHeld(key)
	h, err := a.lease(host, t, origin)
	if err != nil && !final(err) && shared {
		// 原有连接可能已断网离线。此时尚未执行远端命令，可以重新申请一次。
		// 并发的命令依次恢复，后来者直接共用先恢复的连接。
		h, err = a.recoverLease(host, t, origin, key)
	}
	if err != nil {
		return err
	}
	defer h.release()
	if once || !h.Temporary {
		return run(h.link)
	}
	holder := a.keep(host, key, begin)
	result := run(h.link)
	if a.stopped() != nil {
		return result
	}
	// 持有者就绪后才释放自己的使用权，避免重复登录。
	touch(key)
	end := time.Now()
	if holder != nil {
		holder.answer(a, readyWait)
	}
	// 命令较久时原持有者可能已到期，补上。刚启动失败的不立即再试，用户已主动释放的不重建。
	if left := readyWait - time.Since(end); (holder == nil || end.Sub(begin) > readyWait) && left > 0 {
		if holder = a.keep(host, key, begin); holder != nil {
			holder.answer(a, left)
		}
	}
	return result
}

func (a *app) recoverLease(host string, t target, origin, key string) (*held, error) {
	f, err := a.lock(key+".recover", 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	a.dropOffline(key)
	return a.lease(host, t, origin)
}

// dropOffline 释放本终端已离线的连接。hc 自行重连最长要等 30 秒。没有可释放的连接时直接重新申请。
func (a *app) dropOffline(key string) {
	r, err := readHold(key)
	if err != nil {
		return
	}
	if _, err := route.Connected(a.context(), a.runner, r.Name); err != nil {
		a.releaseHold(key, &r)
	}
}

// keep 没有持有者时在后台启动一个。失败只意味着下次重新连接，不影响命令。
func (a *app) keep(host, key string, begin time.Time) *holder {
	if isHeld(key) || releasedSince(key, begin) {
		return nil
	}
	h, _ := a.spawn(host, defaultIdle, begin)
	return h
}

type holder struct {
	proc *child
	out  *os.File
}

// spawn 在后台启动持有者。标准流都不继承，调用方的管道不会因它挂住。
func (a *app) spawn(host string, idle int, begin time.Time) (*holder, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer w.Close()
	c := exec.Command(a.self, "_hold", host, strconv.Itoa(idle), strconv.FormatInt(begin.UnixNano(), 10))
	c.Stdout = w
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	p, err := start(c)
	if err != nil {
		r.Close()
		return nil, err
	}
	return &holder{p, r}, nil
}

// answer 限时等待持有者的答复。超时则让它结束，由它自行释放。
func (h *holder) answer(a *app, limit time.Duration) (string, error) {
	line, err := a.firstLine(bufio.NewReader(h.out), limit)
	if err != nil {
		h.proc.Process.Signal(syscall.SIGTERM)
	}
	return line, err
}

// created 是发起终端的创建时间，用来识别终端已结束后地址被重新使用。
func (a *app) created() (int64, error) {
	var t struct {
		Address   string
		State     string
		CreatedMS int64 `json:"created_ms"`
	}
	if err := a.ask(10*time.Second, &t, "hc", "get", owner(), "--json"); err != nil {
		return 0, err
	}
	if t.Address != owner() || t.State != "live" {
		return 0, errors.New(textOwnerGone)
	}
	return t.CreatedMS, nil
}

// serveHold 是隐藏子命令 _hold，由 connect 或首条命令在后台启动。它没有控制接口，不监听网络。
func (a *app) serveHold(host string, idle int, begin time.Time) error {
	signal.Ignore(syscall.SIGPIPE)
	say := func(text string) { fmt.Println(text) }
	err := a.hold(host, idle, begin, say)
	if err != nil && !final(err) {
		say("hv: " + clean(message(err)))
		return exit(1)
	}
	return err
}

func (a *app) hold(host string, idle int, begin time.Time, say func(string)) error {
	origin, err := a.local()
	if err != nil {
		return err
	}
	if idle < 1 || idle > maxIdle {
		return errors.New(textIdleRange)
	}
	t, err := a.check(host)
	if err != nil {
		return err
	}
	created, err := a.created()
	if err != nil {
		return err
	}
	key := a.holdKey(host, origin)
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		return err
	}
	lock, err := tryLock(key+".lock", syscall.LOCK_EX)
	if err != nil {
		return err
	}
	if lock == nil {
		return a.extend(key, t, created, idle, say)
	}
	defer lock.Close()
	os.Remove(key)
	defer os.Remove(key)
	h, err := a.lease(host, t, origin)
	if err != nil {
		return err
	}
	h.report = func(s string) { os.WriteFile(key+".warning", []byte(s), 0o600) }
	defer h.release()
	os.Remove(key + ".warning") // 已重新核验并取得连接，撤销上次的清理提示
	record := holdRecord{host, h.Name, owner(), origin, os.Getpid(), created, idle, h.link}
	if err := replace(key, record); err != nil {
		return err
	}
	// 建立期间用户已执行 disconnect。写入后再核对，两边总有一方看到对方。
	if releasedSince(key, begin) {
		return errors.New(textReleasedEarly)
	}
	say(fmt.Sprintf(textHolding, host, h.Name, idle))
	return a.untilIdle(key, origin, created)
}

// extend 续用已有的持有者。自动持有的空闲时间较短，显式 connect 可以延长，不会缩短。
func (a *app) extend(key string, t target, created int64, idle int, say func(string)) error {
	r, err := readHold(key)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New(textHoldBusy)
	}
	if err != nil {
		return err
	}
	if r.CreatedMS != created || r.Route.CoreID != t.CoreID {
		return errors.New(textHoldChanged)
	}
	v, err := route.Connected(a.context(), a.runner, r.Name)
	if err != nil {
		return err
	}
	if !v.Matches(route.Target{CoreID: t.CoreID, SSHHost: r.Route.SSHHost}) || v.Temporary != r.Route.Temporary {
		return errors.New(textRouteChanged)
	}
	if idle > r.Idle {
		r.Idle = idle
		if err := replace(key, r); err != nil {
			return err
		}
	}
	touch(key)
	say(fmt.Sprintf(textHeldAlready, r.Idle))
	return nil
}

// untilIdle 等到空闲到期、记录被删除、发起终端结束或达到单次上限。
func (a *app) untilIdle(key, origin string, created int64) error {
	begin := time.Now()
	for next := begin.Add(5 * time.Second); time.Since(begin) < maxIdle*time.Second; {
		info, err := os.Stat(key)
		if err != nil {
			return nil
		}
		r, err := readHold(key)
		if err != nil || time.Since(info.ModTime()) >= time.Duration(r.Idle)*time.Second {
			return nil
		}
		if time.Now().After(next) {
			if !a.running() {
				return nil
			}
			now, err := a.created()
			if core, _ := a.local(); err != nil || now != created || core != origin {
				return nil
			}
			next = time.Now().Add(5 * time.Second)
		}
		if err := a.sleep(250 * time.Millisecond); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) connect(host string, idle int) error {
	if _, err := a.check(host); err != nil {
		return err
	}
	if idle < 1 || idle > maxIdle {
		return errors.New(textIdleRange)
	}
	h, err := a.spawn(host, idle, time.Now())
	if err != nil {
		return err
	}
	line, err := h.answer(a, 60*time.Second)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New(textConnectUnknown)
	case err != nil:
		return err
	case line == "":
		return errors.New(textConnectFailed)
	case strings.HasPrefix(line, "hv: "):
		return errors.New(line[4:])
	}
	fmt.Println(line)
	return nil
}

func (a *app) disconnect(host string) error {
	if owner() == "" || !nameRE.MatchString(host) {
		return errors.New(textDisconnectHere)
	}
	origin, err := a.local()
	if err != nil {
		return err
	}
	key := a.holdKey(host, origin)
	// 正在执行的命令结束后不再重建持有者。
	if f, err := os.OpenFile(key+".released", os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Close()
		touch(key + ".released")
	}
	if err := a.releaseHold(key, nil); err != nil {
		return err
	}
	fmt.Println(textDisconnected)
	return nil
}

// releaseHold 让持有者释放并等它结束。expected 限定只释放看到的那一个。
func (a *app) releaseHold(key string, expected *holdRecord) error {
	warning := func() error {
		if text, err := os.ReadFile(key + ".warning"); err == nil {
			return errors.New(string(text))
		}
		return nil
	}
	r, err := readHold(key)
	if errors.Is(err, os.ErrNotExist) {
		if err := warning(); err != nil {
			return err
		}
		return errors.New(textNoHold)
	}
	if err != nil {
		return err
	}
	created, err := a.created()
	if err != nil {
		return err
	}
	if r.CreatedMS != created {
		return errors.New(textOwnerChanged)
	}
	if expected != nil && (r.PID != expected.PID || r.Name != expected.Name) {
		return errors.New(textHoldReplaced)
	}
	alive := isHeld(key)
	os.Remove(key)
	if !alive {
		return errors.New(textHoldDead)
	}
	f, err := a.lock(key+".lock", 50*time.Second)
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New(textReleaseTimeout)
	}
	if err != nil {
		return err
	}
	f.Close()
	return warning()
}

// doctor 只读地列出登记、连接和持有情况。
func (a *app) doctor() error {
	all, err := a.targets()
	if err != nil {
		return err
	}
	fmt.Printf(textDoctorTargets, len(all.names), a.config())
	if !a.running() {
		for _, host := range all.names {
			fmt.Printf("%s  %s  %s\n", host, all.by[host].Kind, textUnchecked)
		}
		fmt.Println(textDoctorNoCore)
		return nil
	}
	var list struct{ Machines []route.Machine }
	if err := a.ask(10*time.Second, &list, "hc", "machine", "ls", "--json"); err != nil {
		return err
	}
	for _, host := range all.names {
		state := textNotConnected
		for _, m := range list.Machines {
			if m.ID == all.by[host].CoreID {
				if state != textNotConnected {
					state = textConflict
					break
				}
				state = m.State
			}
		}
		fmt.Printf("%s  %s  %s\n", host, all.by[host].Kind, state)
	}
	if owner() == "" {
		return nil
	}
	self, err := a.actor()
	if err != nil {
		return err
	}
	managed, err := route.Pending(os.Getenv, self.MachineID)
	if err != nil {
		return err
	}
	fmt.Println(textDoctorReady)
	for _, core := range managed {
		state := textRecordStale
		for _, m := range list.Machines {
			if m.ID == core {
				state = textRecordUsed
			}
		}
		fmt.Printf(textDoctorManaged, core, state)
	}
	a.listHolds(self.MachineID)
	return nil
}

func (a *app) listHolds(core string) {
	files, _ := filepath.Glob(filepath.Join(a.state(), "holds/*"))
	for _, file := range files {
		switch filepath.Ext(file) {
		case ".warning":
			if text, err := os.ReadFile(file); err == nil {
				fmt.Println(clean(string(text)))
			}
		case "":
			r, err := readHold(file)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				fmt.Println(textHoldUnreadable)
				continue
			}
			state := textHoldStale
			if isHeld(file) {
				if state = textBorrowed; r.Route.Temporary {
					state = textTemporary
				}
			}
			if r.Core == core {
				fmt.Println(clean(fmt.Sprintf(textDoctorHold, r.Host, r.Name, r.Owner, state)))
			}
		}
	}
}

// dial 判断 socket 是否有人监听。
func dial(path string) bool {
	c, err := net.DialTimeout("unix", path, 3*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}
