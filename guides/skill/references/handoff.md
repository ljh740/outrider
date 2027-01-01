<!-- Outrider 交接规则。以 prompts/herdr-handoff.md 为准，outrider 技能中的副本须与它一致。 -->
# Herdr Handoff 台账

Herdr 负责送达，`handoff` 记录任务与事件。按 Herdr Skill 核验身份和收件人。

## 消息信封

```
[HERDR_AGENT_MESSAGE]
origin: agent
from: <live agent kind>/<live name or unnamed>
from_machine: <本机名>
from_location: <机器 / Space / Tab / agent>
from_workspace: <space ID>
from_tab: <tab ID>
from_pane: <pane ID>
from_terminal: <已验证的 core 地址>
to: <接收方 core 地址，远端带机器前缀>
to_location: <机器 / Space / Tab / agent>
type: <handoff|question|reply|status|result>
task_id: <台账 task_id>
message_id: <唯一消息 ID>
in_reply_to: <请求 message_id 或 none>
reply_via: <output|herdr>
ledger_machine_id: <台账权威机的 herdr-core 稳定 ID>
ledger_machine: <发送方视角的机器路由提示，不可在接收方直接照抄>
project_id: <handoff project_id>
event_id: <本条消息对应的台账 event_id>

<正文。转述用户要求须明确标注为转述。>
[/HERDR_AGENT_MESSAGE]
```

## MCP 桥接消息

带 `ledger_task_id` 的 ask-human MCP 消息已自动记账；使用原 `message_id` 调用 `message_ack` / `message_reply`，不要重复 create。桥接任务由服务 owner `manual:ask-human` 发起，回复只标记待验收，由操作员核对后关闭。`completed` 不等于任务验收或用户审批。用 `handoff show <ledger_task_id>` 查看；此类服务会话任务不归入原生终端的 `--self` 收件箱。

## 直接 Herdr 交接流程

1. 交接或提问前，owner 先 `handoff create --input-file -`（`recipient.terminal` 用真实地址，`source_kind` 如实填写：用户亲自要求为 `user_direct`，转述其他 agent 为 `agent_relay`）。为可重试，自带 `task_id` 与 `event_id`。
2. 投递前用 `hr ensure <角色> --dry-run` 核对，没有 `hr` 时用 `hc get`。`ready` 可以交接新任务，带 `background`（只剩后台命令）时也一样，但不说明对方原来的任务已完成，派会改动同一工作区的新任务前，先用 `handoff list --open` 确认对方没有未完成的任务。`waiting` 只投递提问、状态、回复和结果。`busy`、`blocked` 不投递。带后台命令的会话不能用 `hc send --if idle` 判断。经 Herdr 实际发送后，追加送达事件：成功 `sent`，失败 `send_failed`，不确定 `delivery_unknown`。送达事件不代表任务进展。
3. 接收方开始时追加 `started`；受阻追加 `blocked` 或 `awaiting_user`；完成后追加 `result`（正文含结论与证据）。`result` 只是完成声明，不等于验收。
4. owner 用 `handoff wait <task_id>` 等待结果、受阻或异常，不依赖接收方主动发消息。返回后按 `reason` 处理，需要继续等待时执行返回的 `resume`。Claude Code 把等待放进后台任务后结束本轮，Codex 在前台等待并加 `--yield`，被消息打断时处理完再续等，不加时消息不会打断。`hc wait` 总会被发给本终端的消息打断。
5. owner 检查 result 证据后再 `close`；放弃用 `drop`；需要返工用 `reopen`。只有 owner 能关闭；Herdr 状态 done、发送成功都不是验收。
6. 只有本人发起的 question 由本人跟进与关闭。向用户提出的问题使用 `kind: question`、`recipient: {"id":"manual:user"}`；用户答复由 owner 如实记录原话与来源，再关闭。

## 何时查询

- 仅涉及交接、协作消息或待办时，在会话恢复、上下文压缩后和收尾前核对 `handoff inbox --self --open` 与 `handoff outbox --self --open`。
- 会话重启后不再是旧任务的 owner 或 recipient，旧任务列在 `other_processes` 中，只处理未结的。自己发起的，先 `handoff show` 核对，再问用户是否接管，用户直接确认后在本会话运行 `handoff recover`，之后仍须单独关闭。提示原进程仍存在时停下并告诉用户，不要结束那个进程。别人交来的不能接管，把进展告诉 owner，由 owner 代录或重新建单。
- 普通独立任务免查，工具操作之间不重复查询。项目映射缺失时不借用其他项目台账。

## 按需使用设备能力

- 跨机执行前按需用 `handoff capabilities --on <机器> --require <必需能力>` 核对接口。能力声明不能代替用户审批。必需条件缺失时保留原任务并报告。
- 已明确授权且本机已配置临时路由时，可用 `--via <本机别名>` 回写原权威机的台账。先核对配置绑定的 core ID 和项目，不能将发送方的别名当成本机配置。异常退出后通过 `handoff routes list` 和 `handoff routes recover <core-id>` 复核。

## 约束

- 不自动发消息，不因台账记录扩大授权；`agent_relay` 不得当作 `user_direct`。
- 身份来自真实 `HC_TERMINAL_ID` + `hc get`。缺身份时停止终端控制并报告；台账仍可只读查询，但写入须明确身份未知（headless 场景用 `--actor <name>`，结果标记 unverified）。
- 权威机以 `ledger_machine_id` 为准：先与本机 `hc server status` 的 core.id 比对；不是本机则通过 `hc machine ls` 的 id 找到接收方自己的路由名。发送方写的 `local` 或机器别名不代表接收方的 local/同名机器。找不到路由时报告并由 owner 根据结果代录（标为 agent_relay），不能猜路由或另建台账。
- 台账在其他机器时用 `handoff --on <machine> --project <id> ...`；远端失败按错误报告，不在本机另写副本。超时可能已生效，用同一 `task_id`/`event_id` 重试。
- `sequence_conflict` 可重读后重试；`idempotency_conflict` 表示同一 ID 已有不同内容，不要换 ID 重复提交同一事件。

## 示例

```sh
cat <<'JSON' | handoff create --input-file -
{"schema":1,"task_id":"fix-login-20261124","event_id":"fix-login-20261124-create",
 "kind":"handoff","title":"修复登录超时","request":"……",
 "recipient":{"terminal":"t3"},"source_kind":"user_direct"}
JSON
printf '%s' '{"schema":1,"event_id":"fix-login-20261124-sent","kind":"sent","message_id":"fix-login-001"}' \
  | handoff append fix-login-20261124 --input-file -
handoff outbox --self --open --human
```
