# handoff：交接记录

写给想了解交接怎么记录、怎么查的用户，以及需要直接调用命令的 agent。

`handoff` 记下谁把什么交给了谁、做到哪、结果如何。平时不用自己输入命令：对 agent 说“把这个交给 dev，做完告诉我”，它会按 `outrider` 技能记录。想自己看时：

```sh
handoff list --open --human            # 当前项目没完成的任务
handoff show fix-login-20261124        # 一个任务的全部经过
handoff inbox --self --open            # 交给当前会话的
handoff outbox --self --open           # 当前会话交出去的
```

完整的命令和输入说明见 `handoff --help`。安装见[这里](install.md)。

## 一次交接的过程

Herdr 负责把消息送到，`handoff` 只记录。发起方建任务，用 Herdr 送达后登记：

```sh
cat <<'JSON' | handoff create --input-file -
{"schema":1,"task_id":"fix-login-20261124","event_id":"fix-login-20261124-create",
 "kind":"handoff","title":"修复登录超时","request":"登录超过 10 秒会报错，请修复",
 "recipient":{"terminal":"t3"},"source_kind":"user_direct"}
JSON
printf '%s' '{"schema":1,"event_id":"fix-login-20261124-sent","kind":"sent","message_id":"fix-login-001"}' \
  | handoff append fix-login-20261124 --input-file -
handoff wait fix-login-20261124
```

执行方用 `handoff append` 记录 `started` 和 `result`。发起方核对结果后关闭：

```sh
printf '%s' '{"schema":1,"kind":"close","body":"已核对结果和证据"}' | handoff append fix-login-20261124 --input-file -
```

- `result` 只表示做完了，不等于验收。只有发起方能关闭任务。
- 送达、任务完成和用户批准是三件事，台账状态不授予任何权限。
- 普通的独立任务不需要建台账。
- 给 agent 的完整规则见 [`herdr-handoff.md`](../prompts/herdr-handoff.md)。

### 等待结果

`handoff wait <task-id>` 等到任务有结果、受阻、被关闭、需要返修，或执行方的终端异常时返回，不需要接收方主动发消息。它只读台账，返回结构化结果和固定的退出码，可用上次的序号继续等待。返回结果不等于验收，仍由 owner 核对后关闭。

```sh
handoff wait fix-login-20261124
handoff wait fix-login-20261124 --after 7 --max-wait 300
```

退出码、跨机等待，以及等待期间能否接收消息，见[等待交接结果](waiting.md)。这项功能目前只用模拟的终端和客户端测试过，尚未在真实的 Herdr App、Claude Code 和 Codex 会话中完整验证。

### 经 ask-human 投递的消息

MCP 消息桥自动执行 `queued → sent → received → result` 记账，正文携带 `ledger_task_id`。agent 只调用原 MCP `message_ack` / `message_reply`，不要重复 `handoff create`。投递前写入失败不发送；投递后的失败保存在待补队列，恢复只补记、不重发。普通消息 completed、任务 done、审批 approved 是三套独立状态。`ask-human` 自带记账代码，不要求 `handoff` 进程常驻。

服务发起任务的 owner 是 `manual:ask-human`，recipient 绑定服务端会话；这是显式服务身份，不代表人类授权，也不属于原生终端 `--self` 收件箱。用 `handoff list` 或面板查看。结果仅标为待验收，操作员核对证据后才能关闭：

```sh
handoff show <ledger_task_id>
printf '%s' '{"schema":1,"kind":"close","body":"已核对结果和证据"}' | handoff append <ledger_task_id> --actor ask-human --input-file -
```

没有终端身份时可以手动指定身份。手动 `--actor` 标记为 unverified，不能替代审批或绕过会话认证。

## 数据在哪里

默认在 `~/.local/state/herdr-handoff`，按项目分开。按以下顺序取第一个：

1. 命令的 `--state-dir`
2. 环境变量 `HANDOFF_STATE_DIR`
3. `$XDG_STATE_HOME/herdr-handoff`，须为绝对路径
4. `~/.local/state/herdr-handoff`

- 同一个 Git 仓库的各个 worktree 共用台账，不同的 clone 分开。
- 目录中有项目注册表、各项目的 SQLite 台账、消息与项目的绑定，以及待补的事件。MCP 与面板应使用同一个目录。
- 备份时先停止相关写入进程，再完整复制目录，不要只复制 SQLite 主文件。

## 在其他设备上使用

`--on` 使用 Herdr 中已有的设备名，`--project` 是对方的项目 ID：

```sh
handoff --on lab --project pExample list --open
```

### 核对对方支持什么

```sh
handoff capabilities --require handoff,task.wait
handoff capabilities --on lab --require task.wait
```

能力来自命令注册表，表示已编译的接口。它不能证明外部工具可用、设备空闲或操作已获授权。远端没有声明协议或能力时返回 `state=incompatible`，一律当作不可用。必需能力未确认或协议不兼容时退出码为 4。可选缺口列在 `missing_optional`。

### 按需临时连接

没有常驻连接时，用 `--via` 按本机授信配置借用或创建连接，只在显式指定时生效。配置写在 `${XDG_CONFIG_HOME:-$HOME/.config}/outrider/routes.json`，须为仅本人拥有的普通文件，建议权限 `0600`。使用已配置的 SSH Host 和已核对的目标 core ID，不保存密钥、密码或任意 shell 命令。

```json
{
  "schema": 1,
  "routes": {
    "lab": {
      "core_id": "0123456789abcdef0123456789abcdef",
      "ssh_host": "lab-host",
      "projects": ["pExample"]
    }
  }
}
```

```sh
handoff capabilities --via lab
handoff inbox --self --open --via lab --project pExample
handoff routes list
handoff routes recover 0123456789abcdef0123456789abcdef
```

在真实 Herdr 终端发起。`--via` 支持版本、能力和 `show/list/inbox/outbox/append/wait`。项目操作必须带允许的目标项目 ID，不能同时指定 `--on`、`--root`、`--state-dir` 或自选远端二进制。它不会开启反向常驻关联。

- 并发调用共享同一目标的临时连接，最后一次调用结束时复核并移除。
- 借来的连接始终保留。`hc machine add --temp` 本身没有到期机制。
- 进程被强制终止或清理失败时，用 `routes list` 找到目标，再用 `routes recover` 复核。正在使用的连接返回 `in_use`，创建结果尚未确定时返回 `creating` 并保留记录，请一分钟后再试，身份变化时拒绝移除。
- 清理失败不会重发原命令，写操作超时仍要用原任务号与事件号核对。

## 原会话已经结束或重启

台账按终端和其中的进程识别会话。发起任务的 agent 结束或重启后，任务仍在，但新会话不算发起方，不能关闭它，需要用户确认后接管。

**在同一个终端里重启了 agent**（例如用 `--resume` 重新打开）：直接在重启后的会话里接管。`handoff outbox --self` 会把本终端其他进程发起的任务列在 `other_processes` 中，重启之前的任务就在这里，其中未结的会说明下一步。全部满足才允许：

- 申请的会话与原 owner 在同一机器、同一终端，终端没有重新创建过。
- 命令由终端当前的前台进程启动，原进程留下的后台命令不行。
- 原 owner 记录了进程号，而且这个进程在权威机上已经不存在。进程号仍存在时拒绝，包括已被其他程序占用的情况；无法查询时也拒绝。这时不要结束那个进程，请核对原会话，等它自行退出并重新确认后再试。

**终端已经关闭**：由其他终端中的会话接管。原终端还在时拒绝。

两种情况的命令相同，在**该权威机的真实 Herdr 终端**运行 `handoff recover <task-id> --project <id> --input-file <json>`。先 `show` 核对原 owner、任务序号和业务证据，再由用户直接确认接管；输入字段见 `handoff --help`。`user_confirmed` 与 `source_ref` 是操作员的审计声明，不是权限令牌，也不能代替其他业务审批。

恢复入口拒绝 `--actor`、`--on`、服务 owner、仍在运行的会话、核验失败及过期序号。它保留创建者历史，追加包含原 owner、新 owner、接管原因和终端核验结果的 `owner_recovered` 事件，仅变更任务 owner；新 owner 核对业务结果后仍须单独 `append close`。原 `result` 不自动验收，其他任务不受影响。同一 `event_id`、相同内容可安全重试，不应通过修改数据库或伪造会话清理孤儿任务。

**接收任务的 agent 重启后**，新会话不能再写 `started`、`blocked` 或 `result`，也不能接管接收方身份。`handoff inbox --self` 同样用 `other_processes` 列出这些任务。把进展告诉发起方，由发起方代为记录，或者重新建一张交给当前终端的任务。

## 在 Herdr App 中查看

[`handoff` 面板](../mods/handoff/README.md)提供任务、消息和审批等只读入口，用 [`herdr-mods`](herdr-mods.md#安装面板) 安装。它不会批准请求或发送消息。

配置 `bin` 为 `handoff` 路径、`serviceBin` 为 `ask-human` 路径、`stateDir` 为共同状态目录。远端须在相应机器提供同一 `bin` 路径，并可用 `serviceBins`、`stateDirs` 按机器名覆盖。`view` 可设 `tasks`、`messages`、`approvals`，`taskId` 直接定位任务。从源码手动安装时，先运行 `herdr-app check mods/handoff`，再按 Herdr App 的方式复制该目录。

## 更多

- [等待交接结果](waiting.md)：退出码、轮次和跨机等待。
