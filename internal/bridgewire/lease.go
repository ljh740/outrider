// Package bridgewire 定义宿主和本机消息服务共用的租约协议。
package bridgewire

import (
	"errors"
	"strconv"
)

// version 命令报告的编译能力。
const (
	RenewCapability = "mcp.lease.renew"
	LinkCapability  = "mcp.health.links"
)

// Protocol 是 ask-human 与接收器之间的协议号。两边不同时拒绝接入，
// 不按旧协议继续工作。改动接口的含义时加一。
const Protocol = 1

// ProtocolHeader 在请求和响应中都带协议号，使任意一边过旧时都能发现。
const ProtocolHeader = "X-Ask-Human-Protocol"

// CurrentProtocol 判断对方报告的协议号是否与本程序相同。
func CurrentProtocol(v string) bool { return v == strconv.Itoa(Protocol) }

const (
	LeaseSeconds = 30
	// 给 hc 等待输入草稿的 90 秒预留一个原有的回执窗口。卡死的循环
	// 不能靠后台续租永久占有会话。
	ReceiptSeconds     = 60
	MaxDispatchSeconds = 90 + ReceiptSeconds
	FrontHeader        = "X-Ask-Human-Stdio-Pid"
	WorkerHeader       = "X-Ask-Human-Worker-Pid"
)

// 这些分类只用于处理已核实的租约冲突，网络故障不能触发接管。
var (
	ErrBusy  = errors.New("该会话已有在线 MCP 接入进程")
	ErrLost  = errors.New("agent 连接绑定无效")
	ErrClaim = errors.New("投递租约不匹配")
)

// ErrVersion 说明两边版本不同及处理命令。
var ErrVersion = errors.New("ask-human 与接收器版本不一致，已停止接入。" +
	"请把两边更新到同一版本并重启接收器：本机运行用 ask-human telegram-serve；" +
	"Docker 在仓库目录运行 ./telegram/build.sh docker，成功后运行 docker compose -f telegram/compose.yaml up -d --no-build。" +
	"然后用 ask-human telegram-health 核对，并重新连接 MCP")

func ConflictCode(err error) string {
	switch err {
	case ErrBusy:
		return "owner_busy"
	case ErrLost:
		return "owner_lost"
	case ErrClaim:
		return "claim_lost"
	case ErrVersion:
		return "version_mismatch"
	}
	return ""
}

// Conflict 只认固定的分类码，绝不按文案或任意 409 推断失权。
func Conflict(code string) error {
	for _, err := range []error{ErrBusy, ErrLost, ErrClaim, ErrVersion} {
		if code == ConflictCode(err) {
			return err
		}
	}
	return nil
}

// Link 是接收器的临时诊断记录。进程号不可用于鉴权，不包含连接密钥或消息。
type Link struct {
	AgentID  string `json:"agent_id"`
	Front    int    `json:"stdio_pid"`
	Worker   int    `json:"worker_pid"`
	Role     string `json:"role"`
	LastSeen int64  `json:"last_seen"`
}
