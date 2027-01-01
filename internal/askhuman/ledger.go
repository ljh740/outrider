package askhuman

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/bridgeledger"
)

// Ledger 是业务台账投影（父端 internal/bridgeledger.Recorder 实现）。
// phase：queued/sent/received/result/uncertain。
type Ledger interface {
	Record(ctx context.Context, a bridgeledger.Agent, m bridgeledger.Message, phase string) error
}

// pendingEntry 是待补记的台账追加。投递后台账失败时必须可恢复且幂等，绝不再次发送消息。
type pendingEntry struct {
	Version int                  `json:"version"`
	Phase   string               `json:"phase"`
	Agent   bridgeledger.Agent   `json:"agent"`
	Message bridgeledger.Message `json:"message"`
	Created int64                `json:"created_at"`
}

// pendingDir 位于台账状态根下，随 HANDOFF_STATE_DIR 一起隔离。
func (e *Env) pendingDir() (string, error) {
	if d := e.Getenv("ASK_HUMAN_LEDGER_PENDING_DIR"); d != "" {
		return d, nil
	}
	if d := e.Getenv("HANDOFF_STATE_DIR"); d != "" {
		return filepath.Join(d, "bridge-pending"), nil
	}
	if d := e.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "herdr-handoff", "bridge-pending"), nil
	}
	return filepath.Join(e.home(), ".local", "state", "herdr-handoff", "bridge-pending"), nil
}

// pendingName 由事件内容唯一决定：同一事件重复保存得到同名同内容文件，
// 不同事件（如多次中间回复、发送前 uncertain 与发送后 sent）各自独立，互不覆盖。
func pendingName(p pendingEntry) string {
	b, _ := json.Marshal([]string{p.Phase, p.Agent.Host, p.Agent.Server, p.Agent.Session, p.Message.ID, p.Message.Reply, p.Message.Status})
	h := sha256.Sum256(b)
	return p.Phase + "-" + hex.EncodeToString(h[:])[:32] + ".json"
}

var pendingPhases = map[string]bool{"queued": true, "sent": true, "uncertain": true, "received": true, "result": true}

// savePending 原子、持久地写入不可变的待补记条目：先写临时文件并 fsync，再用 link 发布
// （目标已存在时不覆盖），最后 fsync 目录；任一步失败都返回错误，调用方据此不发送或提示。
func (e *Env) savePending(p pendingEntry) error {
	if !pendingPhases[p.Phase] {
		return errors.New("未知台账阶段：" + p.Phase)
	}
	dir, err := e.pendingDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	p.Version = 1
	if p.Created == 0 {
		p.Created = time.Now().UnixNano()
	}
	name := filepath.Join(dir, pendingName(p))
	b, _ := json.Marshal(p)
	tmp := name + ".tmp-" + randomHex(4)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// link 不覆盖已有文件：同名即同一事件，已发布的条目保持不变。
	if err := os.Link(tmp, name); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

func (e *Env) removePending(p pendingEntry) {
	if dir, err := e.pendingDir(); err == nil {
		os.Remove(filepath.Join(dir, pendingName(p)))
	}
}

// flushPending 依次补记所有待补条目；成功后删除，失败保留，下次再试。返回剩余条数。
func (e *Env) flushPending(ctx context.Context) (int, error) {
	dir, err := e.pendingDir()
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	type item struct {
		path string
		p    pendingEntry
	}
	var items []item
	var firstErr error
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, de.Name())
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue // 其他接入进程已补记
		}
		var p pendingEntry
		if err != nil || json.Unmarshal(b, &p) != nil || p.Version != 1 || !pendingPhases[p.Phase] || de.Name() != pendingName(p) {
			if firstErr == nil {
				firstErr = errors.New("待补记台账条目损坏：" + de.Name())
			}
			continue // 损坏/未知阶段/名称与内容不符的条目保留，供人工检查，不删除不补记
		}
		items = append(items, item{path, p})
	}
	// 同一消息已有 sent 时，发送前写下的 uncertain 只是同一次尝试的保守占位，直接清理，不降级投递状态。
	attempt := func(p pendingEntry) string { // 同一次投递尝试：完整绑定 host/server/session + 消息
		b, _ := json.Marshal([]string{p.Agent.Host, p.Agent.Server, p.Agent.Session, p.Message.ID})
		return string(b)
	}
	sent := map[string]bool{}
	for _, it := range items {
		if it.p.Phase == "sent" {
			sent[attempt(it.p)] = true
		}
	}
	kept := items[:0]
	for _, it := range items {
		if it.p.Phase == "uncertain" && sent[attempt(it.p)] {
			os.Remove(it.path)
			continue
		}
		kept = append(kept, it)
	}
	items = kept
	order := map[string]int{"queued": 0, "sent": 1, "uncertain": 1, "received": 2, "result": 3}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].p.Created != items[j].p.Created {
			return items[i].p.Created < items[j].p.Created
		}
		return order[items[i].p.Phase] < order[items[j].p.Phase]
	})
	left := 0
	for _, it := range items {
		if err := e.Ledger.Record(ctx, it.p.Agent, it.p.Message, it.p.Phase); err != nil {
			left++
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := os.Remove(it.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			left++
		}
	}
	return left, firstErr
}

// recordOrKeep 立即记录；失败时持久保存不可变的待补记条目。返回 recorded=true 表示已写入台账。
// 两者都失败时返回错误（调用方据此提示，消息本身不重发）。
func (e *Env) recordOrKeep(ctx context.Context, p pendingEntry) (recorded bool, err error) {
	if err := e.Ledger.Record(ctx, p.Agent, p.Message, p.Phase); err == nil {
		return true, nil
	} else if serr := e.savePending(p); serr != nil {
		return false, errors.New("台账追加失败且无法保存待补记录：" + serr.Error())
	}
	return false, nil
}
