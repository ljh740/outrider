package askhuman

import (
	"errors"
	"sync/atomic"
	"time"

	"github.com/ljh740/outrider/internal/bridgewire"
)

// 每次取得投递权都产生独立对象。网络请求只使用发起时的凭据，迟到的
// 响应不能覆盖后来取得的租约。续租不获取串行工具和投递使用的 b.mu。
type bridgeLease struct {
	id, owner string
	binding   map[string]any
	lost      atomic.Bool
	last      atomic.Pointer[time.Time]
	progress  atomic.Pointer[time.Time]
	inFlight  atomic.Pointer[string]
}

func (l *bridgeLease) touch(progress bool) {
	now := time.Now()
	if progress {
		l.progress.Store(&now)
	}
	l.last.Store(&now)
}

func (l *bridgeLease) stalled() bool {
	return time.Since(*l.progress.Load()) >= bridgewire.MaxDispatchSeconds*time.Second
}

func (l *bridgeLease) call(e *Env, operation string, extra map[string]any) (map[string]any, error) {
	if l == nil || l.lost.Load() {
		return nil, bridgewire.ErrLost
	}
	data := copyMap(extra)
	data["owner"] = l.owner
	data["agent_id"] = l.id
	reply, err := e.messagingAPI("/v1/bridge/"+operation, data, true)
	if errors.Is(err, bridgewire.ErrLost) {
		l.lost.Store(true)
	}
	if err == nil && reply["status"] != "ok" {
		return nil, fail("接收器没有确认租约操作")
	}
	if err == nil && operation == "renew" {
		l.touch(false)
	}
	return reply, err
}

// renew 只续租，不使用 tick 兜底，否则可能意外领取另一条消息。
func (l *bridgeLease) renew(e *Env, snap Snapshot, message string) error {
	current := snap.asMap()
	if !sameBinding(l.binding, current) {
		return fail("当前会话身份已变化，暂停续租")
	}
	if l.lost.Load() {
		return bridgewire.ErrLost
	}
	if l.stalled() {
		return fail("投递循环超时，暂停续租")
	}
	_, err := l.call(e, "renew", map[string]any{"agent": current, "message_id": message})
	return err
}

func (b *Bridge) renewLoop() {
	defer close(b.renewDone)
	interval := b.env.Tick
	if interval == 0 {
		interval = 4 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-b.stop:
			return
		case <-ticker.C:
		}
		l := b.lease.Load()
		if l == nil || l.lost.Load() || time.Since(*l.last.Load()) < interval+interval/2 {
			continue
		}
		if l.stalled() {
			b.logError("ask-human MCP 长时间未完成投递轮询，暂停后台续租")
			continue
		}
		snap, err := b.env.agentSnapshot()
		if err == nil && l == b.lease.Load() {
			var id string
			if current := l.inFlight.Load(); current != nil {
				id = *current
			}
			err = l.renew(b.env, snap, id)
		}
		if err != nil && !errors.Is(err, bridgewire.ErrClaim) {
			b.logError("ask-human MCP 续租失败：" + err.Error())
		}
	}
}

// report 的临时失败只重试回报。确认租约已转移后，该回报不能借新 owner
// 再提交。投递结果仍以原消息和台账为准，不重新发送终端输入。
func (b *Bridge) report() error {
	_, err := b.lease.Load().call(b.env, "report", b.pendingReport)
	if err == nil || errors.Is(err, bridgewire.ErrLost) || errors.Is(err, bridgewire.ErrClaim) {
		b.pendingReport = nil
	}
	return err
}
