# 等待交接结果

`handoff wait <task-id>` 等到任务有需要处理的变化再返回，不依赖接收方主动发消息。它只读台账，不修改状态、不发送内容、不启动或关闭终端，也不常驻。

终端观察目前只用模拟的 `hc` 和客户端进程测试过，尚未在真实的 Claude Code 和 Codex 会话中完整验证。

```sh
handoff wait fix-login-20261124                         # 最长等待 540 秒
handoff wait fix-login-20261124 --after 7               # 只看序号 7 之后的变化
handoff wait fix-login-20261124 --once                  # 只读一次，立即返回
handoff wait fix-login-20261124 --on lab --project pExample  # 台账在其他机器
```

## 返回内容

输出是一个 JSON 对象，只含标识、状态和序号。正文用 `handoff show` 查看。

| 退出码 | `reason` | 含义 |
|---|---|---|
| 0 | `result` | 执行方提交了结果，等待 owner 核对。`accepted` 仍为 `false` |
| 0 | `closed` | owner 已关闭任务，`accepted` 为 `true` |
| 10 | `blocked` | 执行方报告受阻 |
| 11 | `awaiting_user` | 需要用户决定 |
| 12 | `dropped` | owner 已放弃任务 |
| 13 | `reopened`、`rework` | 等待期间任务重开或再次派发 |
| 14 | `peer_exited`、`peer_error`、`peer_blocked`、`peer_stopped` | 执行方的终端已结束或更换、客户端出错、停在确认界面，或已停下但没有提交结果 |
| 15 | `no_progress` | 台账和终端状态超过 `--stall` 秒没有变化，默认 1800，设为 0 可关闭 |
| 16 | `interrupted` | 收到终止信号，或使用 `--yield` 时本终端有新消息（`message_pending` 为 `true`） |
| 17 | `timeout`、`pending` | 到达 `--max-wait`，或 `--once` 时还没有变化 |
| 8 | `authority_unreachable` | 连续读取台账失败 |
| 6 | `authority_changed` | 机器路由已指向另一个 core |

其他错误沿用 `handoff` 的退出码。`resume` 是可直接执行的续等命令，`after` 是已处理到的序号。

终端 `idle` 或 `done` 不会被当作完成。`no_progress` 只是提示：客户端在同一轮内长时间工作时，终端状态也不变，请先查看再决定是否介入。

## 轮次与旧结果

默认从本轮派发开始看。owner 重开任务或用新的 `message_id` 再次发送，都会开始新一轮。之前的结果只作为 `latest_result` 列出，`current` 为 `false`，不会触发返回。使用 `--after` 时，之后发生的重开和再次派发也会返回。

- 结果只认接收方提交的。
- 事件的 `in_reply_to` 指明了某次投递时，按那次投递归入轮次，与入账先后无关。没有填写或无法识别时，按先后顺序判断。请接收方如实填写，以便准确区分迟到的旧回复。
- 重开后再次派发必须使用新的 `message_id`，并在重开之后登记。沿用旧编号会被视为旧投递的重复回执，对它的回复不算本轮结果。

每次投递后及时登记 `sent`。不重开任务时，如果首次投递一直没有登记就再次派发，台账无法分辨两次投递，再次派发会被当作首次。

台账也无法分辨“编号写错的旧回复”和“先于回执到达的新回复”。如果执行方误填的编号恰好被下一次派发使用，旧结果会被当作本轮结果。先用 `note` 登记新的 `message_id` 再发送，或先重开任务，都能避免这种情况。

返修时先记录 `reopen` 或新的 `sent`，再开始等待。只追加 `note` 不会开始新一轮。

## 跨机等待

加 `--on` 时，等待在本机运行，每 15 秒经现有路由读取一次。每次都由对方在读取台账前核对自身的 core ID，并在回复中返回。连接失败时重试，连续 3 次失败后返回，不改读本机台账。对方返回的错误只保留代码和固定说明，不带回那台机器的路径或日志。不属于这次读取、结论与退出码不符或序号倒退的回复视为读取失败，除此之外信任权威机返回的内容。对方的 `handoff` 不支持 `wait` 时直接报错，可先用 `handoff capabilities --on lab --require task.wait` 确认。

执行方的终端按 core ID 查找。找不到路由或连接断开时，`peer.observed` 为 `false` 并附原因，此时只能依据台账判断。

## 等待期间能否接收消息

主会话把等待放进后台后，其实已经空闲，Herdr 却仍显示忙碌。`hr ensure` 会区分这些情况，不需要额外配置：

| 会话 | `hr ensure` 的结果 | 可以投递 |
|---|---|---|
| 空闲或已完成 | `ready` | 新任务和协调消息 |
| Claude Code 主轮已结束，只剩后台命令 | `ready`，`background` 为后台命令数量 | 新任务和协调消息，后台命令不受影响 |
| Codex 正在前台运行 `hc wait` 或 `handoff wait` | `waiting` | 只投递提问、状态、回复和结果 |
| 其他正在工作的会话 | `busy` | 不投递 |
| 停在确认界面 | `blocked` | 不投递 |

带 `background` 的 `ready` 只说明主会话能处理消息，不说明它原来的任务已经完成，后台可能正在跑测试或等待复核。派会改动同一工作区的新任务前，先用 `handoff list --open` 确认对方没有未完成的任务。

- Codex 前台等待时应加 `--yield`，收到消息后 `handoff wait` 会返回，并给出续等命令，处理完消息后由它自行续等。不加时，消息不会打断等待，要到等待结束后才处理。`hc wait` 收到发给本终端的消息时总会返回，`reason` 为 `message`。Claude Code 应把等待放进后台任务，然后结束本轮。
- Claude Code 的判断依据是它当前显示的状态文字，例如 `1 shell still running` 或 `1 shell, 2 monitors still running`，必须整串一致，且没有子 agent。文字中含有其他内容，或以后的版本改变了文字，都按 `busy` 处理。已在 Claude Code 2.1.354 上观察到这种文字。
- Codex 的判断依据是它启动的进程中有没有等待命令。它可能同时在做其他事，因此不接受新任务。无法读取进程表，或等待命令的程序路径含有空格时，按 `busy` 处理。
- 终端状态仍是 `working`，因此 `hc send --if idle` 不适用于带后台命令的会话。投递前以 `hr ensure` 的结论为准。
