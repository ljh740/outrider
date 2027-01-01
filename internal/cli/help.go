package cli

const helpText = `handoff — Herdr 协作台账（Go CLI + SQLite）

用法: handoff <command> [options]

命令
  version                         当前二进制的版本、摘要、协议与编译能力
  capabilities [--on NAME] [--require A,B] [--optional C,D]
                                  只读检查版本兼容性，必需能力未确认时退出码 4
  routes list                    列出本机正在管理或待核实的目标 core ID
  routes recover <core-id>       仅回收本工具创建、身份吻合且已无人使用的临时连接
  identity [--terminal <addr>]    当前身份（HC_TERMINAL_ID + hc get 验证）；--terminal 解析 t3 或 machine/t3
  project resolve [--root DIR]    按 Git common dir 解析并注册项目（worktree 共库，clone 分库）
  project list                    已注册项目
  create --input-file F|-         新建任务（owner = 调用者），状态 queued
  append <task-id> --input-file F|-   追加事件
  recover <task-id> --input-file F|-  用户确认后接管原 owner 已结束或已重启的任务（仅权威机本地真实终端）
  show <task-id>                  任务与全部事件
  wait <task-id> [--after N] [--max-wait S] [--stall S] [--once] [--ledger-only] [--yield]
                                  只读等待结果、受阻、关闭、返修或执行方终端异常，可加 --on 和 --core-id
                                  --max-wait 默认 540 秒，--stall 默认 1800 秒，0 表示不判断停滞
                                  --yield 本终端有新消息时返回
  list [--open] [--status S] [--limit N]
  inbox  (--self | --actor ID) [--open]   recipient 为该身份的任务
                                  --self 另用 other_processes 列出本终端其他进程（如重启之前）的任务，未结的附下一步，outbox 相同
  outbox (--self | --actor ID) [--open]   owner 为该身份的任务（附各参与者最近事件/result）

通用参数
  --state-dir DIR   状态根（默认 ${XDG_STATE_HOME:-~/.local/state}/herdr-handoff）
  --project ID      指定项目，否则按 --root 或当前目录解析。非 Git 目录须有显式映射
  --actor NAME      写操作：显式 headless 身份 manual:NAME（unverified）；查询：也可传完整 id
  --human           文本输出（默认 JSON）
  --on MACHINE      经 hc exec --on 在权威机执行同一 CLI（项目操作需 --project，不可与 --human/--root/--state-dir 同用）
  --via ALIAS       按本机 routes.json 借用连接或按需建临时连接，调用结束后释放
  --core-id ID      为 wait 指定预期的权威机 core 身份
  --remote-bin P    远端 handoff 路径（默认 handoff）；--timeout S 远端超时（1..600，默认 60）

create 输入（schema 1，未知字段报错）
  {"schema":1,"kind":"handoff|question","title":"…","request":"…",
   "recipient":{"terminal":"t3 | machine/t3"} 或 {"id":"hc:<core>/<t>@<ms> | manual:NAME"},
   "source_kind":"user_direct|agent_relay|tool_observation|manual",
   "task_id?":"…","event_id?":"…","parent_task_id?":"…","source_ref?":"…","evidence?":["…"],"message_id?":"…"}

append 输入
  {"schema":1,"kind":"<kind>","event_id?":"…","body?":"…","source_kind?":"…","source_ref?":"…",
   "evidence?":["…"],"message_id?":"…","in_reply_to?":"…","expected_sequence?":N}
  kind: sent|received|send_failed|delivery_unknown（只改送达信息）
        started|blocked|awaiting_user（owner 或 recipient）
        result（needs_review=true，不会关闭任务）  note
        close|drop|reopen（仅 owner；关闭后只接受 reopen）
  幂等：相同 event_id + 相同内容返回原回执（duplicate=true）；内容不同 → idempotency_conflict。

recover 输入（不支持 --actor 或 --on；不等于验收关闭）
  {"schema":1,"event_id":"唯一ID","expected_owner":"完整原owner ID","expected_sequence":N,
   "user_confirmed":true,"reason":"接管原因","source_kind":"user_direct",
   "source_ref":"用户直接确认的来源","evidence":["核验依据"]}
  核验原 owner 的权威机与会话状态；核验失败或仍存活则拒绝。
  agent 在同一终端重启后，在重启后的会话中运行；原进程号仍存在时拒绝。其他终端申请时，原终端须已结束。
  原 owner 和核验依据保存在 owner_recovered 事件；接管后由新 owner 单独 append close。
  user_confirmed 是操作员声明，不是审批凭据；不得把 agent 转述冒充用户直接授权。

退出码  0 成功  1 内部  2 参数/输入  3 不存在  4 冲突/状态（sequence_conflict 可重试）
        5 权限  6 身份  7 项目解析  8 远端
        wait 另有  0 结果或已关闭  10 受阻  11 待用户决定  12 已放弃  13 重开或返修
                   14 执行方终端异常或停下  15 长时间无变化  16 被中断  17 到时或暂无变化
错误输出  {"error":{"code":"…","message":"…","retryable":true?}}
`
