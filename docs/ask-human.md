# ask-human：手机审批与消息

写给想在手机上批准操作，或从手机给 agent 发消息的人。

平时对 agent 说“发布前先让我在手机上点一下同意”就行。它会发来一条 Telegram 消息，写明要做什么，你点同意后才继续。对应的命令是：

```bash
ask-human request --title "操作说明" --detail "具体命令、影响范围和原因"
ask-human wait <request_id> --timeout 30    # 换成上一步返回的 request_id
```

第一次使用需要准备，只做一次：

1. [安装 `ask-human`](install.md)。
2. 在 BotFather 创建一个专用的 Telegram Bot，不与其他接收程序共用 Token。
3. 查到你本人的 Telegram 数字用户 ID。它不是用户名，也不是 Bot 的 ID，可以用能显示用户 ID 的 Telegram 客户端或机器人查询。
4. 在自己的终端里运行 `ask-human telegram-setup`，按提示输入 Token 和数字用户 ID。Token 隐藏输入，不要粘贴到聊天、命令参数或仓库。已有凭据时它会拒绝，不会覆盖。
5. 在手机上私聊 Bot，发送 `/start`。
6. [启动接收器](#启动接收器)，再运行 `ask-human telegram-health` 确认。

`ask-human` 不会拦截 agent 的命令，要靠 agent 按规则主动申请。用 `hr setup` 可以装好这些规则，见[给 agent 的规则](#给-agent-的规则)。

## 请求批准

`request` 成功发送后返回退出码 0 和 pending 请求 ID，这不是用户批准；必须用 `wait` 获取最终决定。

| `wait` 退出码 | 状态 | 处理 |
|---|---|---|
| 0 | approved | 仅执行申请范围内的操作 |
| 1 | denied | 放弃操作 |
| 2 | pending | 再次等待 |
| 3 | expired/error | 不视为批准；报告原因 |

请求默认有效期 7200 秒，`--ttl` 允许 1–86400 秒。完整消息最多 4000 个 UTF-16 单位，超过会拒绝发送，不截断授权范围。`wait --timeout` 默认 480 秒；工具调用超时需额外留出至少 60 秒余量。`--agent` 可标注发起方，否则自动识别。

用户在对话或确认框中已经明确批准同一操作时，不需要再申请。只有未覆盖的操作、范围或风险扩大、明确要求独立确认时才需要新的批准。已经发出的手机请求，仍须用原请求 ID 等到结果。

## 启动接收器

接收器收取你在手机上的点击。有两种运行方式，命令相同：

| 方式 | 适合 | 设置 |
|---|---|---|
| [本机](#本机运行不需要-docker) | 不想装 Docker，可以让一个终端一直开着 | `ASK_HUMAN_RUNTIME=local` |
| [Docker](#docker-运行) | 希望在后台常驻，Docker 启动后自动恢复 | 默认 |

**同一个 Bot 只能有一个接收器。** 切换方式前先停掉原来的。`ask-human telegram status` 的 `runtime` 与 `runtime_source` 显示本次命令使用的方式及其来源，出错时不会自动改用另一种。

### 本机运行（不需要 Docker）

支持 macOS 和 Linux。完成上面的准备后启动：

```bash
export ASK_HUMAN_RUNTIME=local
ask-human telegram-serve
```

`telegram-serve` 在前台常驻，Ctrl+C 停止；不自动安装 launchd/systemd。另一个终端或 agent 也需要设置同一运行模式：

```bash
export ASK_HUMAN_RUNTIME=local
ask-human telegram-health
ask-human request --title "操作说明" --detail "具体操作及影响"
ask-human wait <request_id> --timeout 30    # 换成上一步返回的 request_id
```

| 设置 | 本地模式默认值 |
|---|---|
| `ASK_HUMAN_RUNTIME` | 不设置时为 `docker`；本地设为 `local` |
| `ASK_HUMAN_LOCAL_BIN` | 当前 `ask-human` 二进制，以 receiver 角色运行 |
| `ASK_HUMAN_TELEGRAM_CONFIG_DIR` | `~/.config/ask-human-telegram` |
| `ASK_HUMAN_DATA` | `~/.local/share/ask-human-telegram` |

本地模式直接执行 Go 二进制，不调用 Docker。数据目录权限 0700，状态及 socket 权限 0600。凭据沿用相同的 `bot-token` 和 `identity.json` 文件格式，由接收器读取，不通过命令参数或标准输出传递。

已在使用 Docker 的机器应先执行 `docker compose -f telegram/compose.yaml stop receiver`，再启动本地模式。两种模式默认使用独立存储，不会自动迁移历史请求；切换前应先结束待审批请求。若必须保留历史，应在接收器停机后另行备份和迁移状态，不要同时写同一份数据。切换模式不会自动修改其他 agent 的环境变量。

### Docker 运行

完成上面的准备后启动。构建镜像需要克隆本仓库、Go 1.26+ 和已运行的 Docker。

```bash
cd /path/to/outrider
./telegram/build.sh
ask-human messaging-setup    # 生成本机接口凭据，已有时不覆盖
docker compose -f telegram/compose.yaml up -d --no-build
# 接收器完成首次长轮询可能需要约 25 秒；health 未就绪时稍后重试。
ask-human telegram-health
```

`telegram-setup` 必须在本机交互终端运行。凭据写入 `~/.config/ask-human-telegram/`，目录 0700、文件 0600，只读挂载进容器。可通过 `ASK_HUMAN_TELEGRAM_CONFIG_DIR` 统一覆盖配置目录（CLI 和 Compose 使用同一个变量）。

镜像从 `scratch` 构建，仅包含静态 Go 程序和系统公共 CA 证书，不需要拉取基础镜像。`build.sh` 使用本机 Go 交叉编译到 Docker 引擎架构。容器没有 shell、公网监听端口或 Docker socket 挂载；宿主 CLI 使用 `docker exec` 调用容器内 Unix socket。已设置只读根文件系统、去除 capabilities、禁止提权、128 MiB 内存上限、0.25 核 CPU 上限、32 PID 上限及 5 MB × 3 日志轮转。

```bash
# 查看健康和资源（不要输出 secrets）
ask-human telegram-health
docker stats --no-stream ask-human-telegram
docker compose -f telegram/compose.yaml logs --tail 30
# 停止接收器，保留历史状态（不要加 -v）
docker compose -f telegram/compose.yaml down
```

`restart: unless-stopped` 在 Docker 引擎启动后恢复服务；它不会自行启动 macOS 上的 Docker 引擎。健康检查失败只标记 unhealthy，不会自动重启仍存活的容器。状态文件暂无自动清理，应按需要另行设计保留策略。Telegram Bot 聊天不是端到端加密，不要在审批正文中放密钥。此方案不防同一宿主用户主动篡改工具或 Docker 状态。

### 审批怎样才算数

容器和本机接收器都只记录授权，不执行被批准的命令。

服务通过 `getUpdates` 长轮询收取按钮，校验数字 user_id、私聊 chat_id、原消息 ID、请求 ID 和一次性随机凭证。首次有效决定生效。状态文件原子替换并 fsync 后才返回授权；磁盘错误会封锁授权，需修复并重启。收到点击时已到期的请求不会补认批准。机器人消息显示“已批准”仅说明授权已记录，不表示操作已执行。可发送 `/pending` 查看待审批请求列表。

单个接收器统一分发多个 agent 的请求。状态与更新游标存储在 Compose named volume 中，重启保留。不得对同一个 Bot 再运行其他 `getUpdates` 消费者。启动时检测到 webhook 会拒绝启动，不会自动删除已有 webhook。发送结果不确定时不自动重发，避免重复审批；相关请求按错误处理。

## 暂时不用 Telegram

```sh
ask-human telegram off
ask-human telegram status
handoff version
```

开关保存在 `${XDG_CONFIG_HOME:-~/.config}/outrider/config.json`，不修改 Telegram 凭据。没有这个文件时视为开启。关闭后 Telegram 审批、消息服务、stdio MCP 和 receiver 入口均拒绝启动，不连接 Telegram。本地 `handoff` 与直接 Herdr 交接独立可用。`ask-human receiver --help` 只在本地显示用法，不受开关影响，也不读取标准输入。未知命令或多余参数立即以退出码 3 失败。需用户确认时直接在当前会话提问，不将功能关闭视为批准。`ask-human telegram status` 中的 `handoff_enabled` 表示台账不受这个开关限制。

`ask-human telegram on` 恢复入口，但不会自动配置凭据或启动服务。开关在进程启动时检查；若已有 receiver/MCP 运行，应先按部署方式停止，再关闭开关。本机试用不注册 Telegram MCP。

## 审批消息里的来源

`request` 用 `HC_TERMINAL_ID` 和 `hc get` 只读查询调用方所在的终端，并确认终端的前台程序就是调用方的上级进程，不使用界面焦点。消息同时显示可读位置（例如 `demo / report`）、agent 类型、注册名和真实 ID。查询失败时明确标记未核实，不伪造名称，也不阻止审批请求发送。

```bash
# 只读预览身份，不向 Telegram 发送消息
ask-human identity
```

`request --agent demo-report` 是调用方提供的显示标签，不会注册名称，也不能用来寻址。

## 从手机给 agent 发消息

Telegram 和本机程序可向指定 agent 投递消息。Herdr 负责终端投递，MCP 子进程负责验证当前会话、注册、续租、领取消息和回传结果。MCP 随 Claude / Codex 启停，投递不依赖可选的本机巡检服务。仅注册的会话出现在菜单中。

首次启用消息服务（不覆盖已有凭据）。下面是 Docker 方式，中间两行在仓库目录中执行，本机方式见下文：

```bash
ask-human messaging-setup
./telegram/build.sh docker
docker compose -f telegram/compose.yaml up -d --no-build
codex mcp add ask-human -- "$HOME/.local/bin/ask-human" mcp
claude mcp add --scope user ask-human -- "$HOME/.local/bin/ask-human" mcp
```

Codex 还需要在其 `[mcp_servers.ask-human]` 配置中允许继承环境变量（只列名称，不固定值）：

```toml
env_vars = ["HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HC_SESSION", "HC_SOCKET", "HANDOFF_STATE_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "ASK_HUMAN_RUNTIME", "ASK_HUMAN_TELEGRAM_CONFIG_DIR", "ASK_HUMAN_API_URL"]
```

新启动的客户端加载 MCP；已有会话需重新连接 MCP 或重启客户端。必须从真实 Herdr 环境启动，缺失环境或 session 身份时不会注册，也不会操控 UI 聚焦的其他会话。本地模式同样支持：运行 `messaging-setup` 后重启 `ASK_HUMAN_RUNTIME=local ask-human telegram-serve`，自动监听 127.0.0.1:18765。MCP 应继承相同运行模式和配置目录。

Telegram 私聊点击菜单或发送 `/menu`：选择 Agent → 选择模式 → 输入正文 → 确认发送。也支持 `/agents`、`/queue`、`/pending`、`/cancel`。显示 workspace、tab、agent 名称；菜单有效期 10 分钟，切换后旧按钮失效。Claude 立即模式有允许中断的确认按钮。投递状态和 agent 回复返回原 Telegram 私聊；普通文字不是审批凭证。

### MCP 工具

MCP 工具：`agent_register`、`agent_rename`、`agent_update`（职责/暂停接收）、`agent_status`、`agents_list`、`message_send`、`message_ack`、`message_reply`、`approval_request`、`approval_wait`。连接后自动注册；可将自己的别名设为 `demo-report` 或 `demo_agent`。别名只修改消息服务注册信息。实际投递始终绑定 host/server/session/kind，新会话不能接管同名旧会话的消息。重复名称会拒绝注册，可显式选择新名称。正常断开立即显示 offline；意外断开在 30 秒租约过期后显示 offline。离线消息等待原会话重连，默认 24 小时过期。

### 投递方式与状态

- `when_idle`：默认，只有 Herdr 报告 idle/done 才提交；working 时留在服务队列。
- `immediate`：Codex 追加到当前轮；Claude 可能中断正在运行的工具，必须同时设置 `allow_interrupt=true`（CLI 加 `--allow-interrupt`）。blocked/unknown 时不发送按键。
- `queued` 仅表示已落盘；`dispatching` 正在提交；`delivered` 仅表示 Herdr 已接受；`acknowledged` 是目标通过 MCP 确认；`completed` 是目标回传完成结果。
- 超时/服务重启时无法确定提交结果，记为 `uncertain`，不自动重发。仍允许目标对原消息确认/回复。过期未提交为 `expired`。

投递前重复核对身份和状态，但 Herdr 尚无原子 compare-and-send；用户同时输入时仍存在竞态，不承诺绝对空闲或 exactly-once。Claude 立即模式还核对自身排队消息与 `ctrl+enter` 提示，核对失败不会盲按中断键。首次投递前需成功写入目标项目的本地 Go 台账；台账不可用时保留 queued 并记录原因。首次记账固定项目归属，agent 改名或切换 cwd 不会改变该消息所属项目。服务不执行消息正文，agent 按已有授权边界处理，敏感操作仍走审批。

### 本机程序调用

API 仅发布 `http://127.0.0.1:18765`，需要 Bearer 凭据。程序使用配置目录内 `api-token`；MCP 使用独立 `bridge-token`，API 凭据无注册、修改会话或伪造回执权限。不要把凭据放在 URL、日志或命令参数。拒绝带 Origin 的浏览器请求。可通过 `ASK_HUMAN_API_URL` 修改 CLI 使用的 loopback 地址。

```bash
ask-human agents
ask-human send --target demo-report --text '请汇报进度' --message-key report-20261031
ask-human message-status m_返回的消息ID
```

直接调用示例（仅标准库，凭据只放请求头）：

```python
import json
from pathlib import Path
from urllib.request import Request, urlopen

payload = {
    "target": "demo-report", "text": "请汇报进度",
    "mode": "when_idle", "client_message_id": "report-20261031",
    "ttl": 86400,
}
token = (Path.home() / ".config/ask-human-telegram/api-token").read_text().strip()
req = Request("http://127.0.0.1:18765/v1/messages/send",
              data=json.dumps(payload).encode(),
              headers={"Authorization": "Bearer " + token, "Content-Type": "application/json"})
with urlopen(req, timeout=10) as response:
    print(json.load(response))
```

- `POST /v1/agents`（`{}`）或 `GET /v1/agents`：已注册 agent。
- `POST /v1/messages/send`：入队；`target` 接受唯一别名或 agent ID。
- `POST /v1/messages/get`（`{"message_id":"m_..."}`）或 GET 加同名查询参数：状态/回复。
- `POST /v1/messages/list`（`{}`）或 GET：最近 100 条消息。

同一来源的 `client_message_id` 是幂等键；重试同一内容返回原消息，不同内容报错。程序应保存并复用该键。正文最多 3000 个 UTF-16 单位，TTL 1–604800 秒，默认 86400 秒。最多保留 10000 条消息；达到上限拒绝新消息，目前不自动归档。

## 故障与恢复

### 等待时报错

Telegram 后端的 `wait` 在请求仍为 pending 时同时检查接收器健康：尚未完成首次轮询，或距上次成功轮询超过 90 秒，会返回 `3/error`、原 `request_id` 和明确原因。请求本身仍保留为 pending，不会因连接故障被批准或取消；恢复后可对原 ID 再次执行 `wait`。短暂断连未超过阈值时仍正常等待。已持久化的 approved/denied 及已经过期的结果照常返回，状态存储故障仍阻止读取授权。该机制不会主动通知没有调用 CLI 的 agent，也不能检测手机是否弹出通知。

### 多个入口和连接巡检

一个 Codex 会话可以启动多个 stdio 入口，每个入口还有自己的 guard 子进程。接收器按 `host/server/session/kind` 只授予一个有效 owner，候补入口不能领取消息或替 owner 回报。原 owner 退出或租约过期后，候补必须重新核验同一会话并通过接收器注册。终端重建、前台进程更换或绑定改变时拒绝接回。guard 只恢复 MCP 握手，不重放工具请求。

独立续租请求只刷新已验证的连接及其在途消息，不领取新消息。正常轮询已续租时不会再频繁发心跳。回执中断超过 60 秒或整次投递超过 150 秒，清理时将仍在投递中的消息标记为 `uncertain`。主循环长期停滞时后台也会停续。接收器重启后，已领取但未确认的消息仍保持 `uncertain`，不自动重发。重启后，已有连接在下一次轮询验证身份后恢复，正常间隔 3–8 秒，不需要重连；在此之前续租会被拒绝，但不算失权。

用 `ask-human version` 的 `capabilities` 检查是否包含 `mcp.lease.renew` 和 `mcp.health.links`。正在运行的接收器与本机 `ask-human` 协议不同时，接入、巡检和 `telegram-health` 都会报告版本不一致，并给出更新命令，不会继续领取消息。已运行本机 `mcp-watch` 时，使用 `ask-human mcp-health` 检查最近一次巡检。`registry=true` 表示取得了会话和入口数据，具体入口仍要核对各自的状态。正常投递无需额外运行巡检。未启用 Telegram 的机器无需为台账开启此服务。

- `sessions` 是本机 Herdr 会话的注册新鲜度，`links` 按 stdio 入口和实际 worker 的父子关系逐条列出。只凭父 PID 和单条会话心跳无法断定每个入口在线。诊断用进程号不参与鉴权，接收器按需返回最近 5 分钟内的非敏感入口记录，不写入持久化状态。
- `online` 表示入口拥有有效租约，`standby` 表示同一会话已有在线 owner。只有这两种状态可通过连接检查。`no_worker` 表示会话心跳还没过期，但入口的工作进程已经不在。`lost` 表示已失权，`waiting_owner` 表示候补暂时找不到可确认的 owner。`unverified` 和 `ambiguous` 表示证据不足或冲突，不能据此清理进程。
- `stale` 时先对比实时 `ask-human agents` 和多轮巡检。普通心跳不单独刷盘，磁盘 `last_seen` 不能代替实时数据。多个会话同时短暂过期时，先检查共享接收器可用性、采样时间和系统休眠，再定位单个入口。Codex 不会被自动输入重连命令。仅原先显式登记的本机 Claude 空闲会话可按既有条件尝试恢复，并且两次检查都必须只有一个入口。

### 升级接收器

更新源码或 `ask-human` 不会更新正在运行的接收器和全局提示词。两边协议不同时，MCP 接入和 `telegram-health` 会报告版本不一致并停止，按下面的步骤更新到同一版本即可。只更新 `handoff` 时不需要动接收器。

先确认没有待审批的请求和正在投递的消息。保持原来的运行方式和状态目录，不要重新生成已有凭据，也不要同时启动两个使用同一个 Bot 的接收器。

**本机运行**：

1. 在运行 `telegram-serve` 的终端按 Ctrl+C 停掉接收器。
2. 停下后再备份状态目录（默认 `~/.local/share/ask-human-telegram`）和原来的程序。
3. [更新 `ask-human`](install.md#更新和回退)，重新运行 `ask-human telegram-serve`。

**Docker 运行**，在原来的仓库目录中执行。只重启容器不会换镜像，需要重新构建。任何一步失败都先停下，不要继续后面的步骤：

1. 停掉接收器，再备份状态和镜像。备份带时间，不会覆盖以前的：

   ```bash
   at=$(date +%Y%m%d-%H%M%S) &&
   docker compose -f telegram/compose.yaml stop receiver &&
   docker cp ask-human-telegram:/data "$HOME/ask-human-receiver-$at" &&
   docker tag ask-human-telegram:local "ask-human-telegram:backup-$at"
   ```

2. 把仓库更新到要用的版本，同时更新本机的 `ask-human`。自己改过 `telegram/compose.yaml` 时先备份。
3. 构建镜像，成功后才用原来的 Compose 项目和 volume 启动。不要用 `down -v`：

   ```bash
   ./telegram/build.sh docker &&
   docker compose -f telegram/compose.yaml up -d --no-build
   ```

两种方式最后都用 `ask-human telegram-health` 核对，再重新连接 MCP，并用 `hr setup check` 查看规则是否过期。备份中有审批和消息内容，不要提交到仓库。

若只有命令出错，可恢复备份的程序；若涉及状态格式，先停止进程、保留故障现场并按对应版本恢复整份备份，不能直接删台账或重发 uncertain 消息。

## 给 agent 的规则

规则以 [`prompts/ask-human-rule.md`](../prompts/ask-human-rule.md) 为准，推荐用 `hr setup` 安装和更新：全局只保留触发条件与授权边界，详细内容由 `outrider` 技能按需提供。手工安装的做法见 [agent 规则](../prompts/README.md#手工安装)。
