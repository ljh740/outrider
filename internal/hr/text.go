package hr

// 面向用户的文字。

const textUsage = `hr：在 Herdr App 中按角色启动、复用和检查 agent 会话

  hr ensure <角色[#实例]> [--dry-run] [--focus]
                                在当前 Space 查找、核验角色，没有时新开。--dry-run 只检查，--focus 切换过去
  hr <角色[#实例]> [--dry-run]  在当前终端原地启动角色，供你在 shell 中使用
  hr ls [--dry-run] [--json] [-p 项目]
                                列出角色与已开的 Tab。--dry-run 不同步目录，也不归档旧记录
  hr claim <角色#任务简称> [--dry-run]
                                你直接任命后，由该会话登记并改名
  hr claim                      查看本终端的登记
  hr claim --revoke             撤销登记并还原名称
  hr card <角色>                显示该角色的卡在哪里，由 agent 读取

  hr setup                      在终端中打开菜单，配置 agent 规则
  hr setup check|plan|apply|undo|recover
                                同样的操作，输出 JSON，供 agent 使用。详见 hr setup --help
  hr init                       没有注册表时创建通用角色，不覆盖已有文件
  hr doctor [--json]            只读检查本机配置、会话和台账
  hr recovery [--json]          只读检查各终端的会话恢复登记
  hr recovery --forget          取消本终端的恢复登记

  hr hook <claude|codex|devin>  供客户端的 SessionStart hook 调用
  hr shell-init zsh             输出可选的会话恢复脚本，由你自行加载
  hr version                    程序的版本、提交和摘要

角色定义在 ~/.agents/herdr-roles/roles.json，可用 HERDR_ROLES_REGISTRY 指定其他文件。
`

const textSetupUsage = `hr setup：检查、预览、写入和撤销本机的 agent 规则

  hr setup                                  在终端中打开菜单，其他情况下同 check
  hr setup check                            只读检查，不写任何配置
  hr setup plan [项目...]                   预览将要改动的文件，给出摘要
  hr setup apply [同样的项目] --digest 摘要  写入。与预览不一致时停止
  hr setup undo [项目...] [--digest 摘要]    预览撤销，加 --digest 执行
  hr setup recover [--keep-current]         还原被强制中断的写入，可保留中断后又被修改的文件

plan 和 apply 还可以加：
  --role 名称=命令    在角色注册表中加入角色，例如 reviewer=codex，可以重复
  --overwrite 项目    替换被你改过的内容，原内容会备份，可以重复

项目：skill、prompt、hook 表示全部已安装的客户端，也可写 skill:claude 这样的单项。
card 是全部角色卡，roles 补齐缺少的通用角色，也可写 card:dev、role:dev。另有 zsh。
不写项目时为 skill 和 prompt。除菜单外输出均为 JSON。
`

// 用法
const (
	textDoctorUsage   = "用法：hr doctor [--json]"
	textCardUsage     = "用法：hr card <角色>，显示当前项目中该角色的卡"
	textHookUsage     = "用法：hr hook <claude|codex|devin>"
	textInitUsage     = "用法：hr init"
	textShellUsage    = "用法：hr shell-init zsh"
	textEnsureUsage   = "用法：hr ensure <角色> [--dry-run] [--focus]"
	textResumeUsage   = "用法：hr recovery [--json | --forget]"
	textClaimUsage    = "用法：hr claim <角色#任务简称>，例如 lead#helper"
	textClaimUsageAll = "用法：hr claim [<角色#任务简称> [--dry-run] | --revoke]"
	textDigestNeeded  = "缺少 --digest，请先用 hr setup plan 预览"
)

// 注册表与角色
const (
	textNotInstalled   = "未安装或 PATH 中找不到 %s，没有启动"
	textCodexTooOld    = "当前 Codex 不支持 %s，没有启动。请更新 Codex，或从 %s 中该角色的 argv 里去掉它"
	textNoRegistry     = "没有角色注册表 %s。运行 hr init 创建通用角色，或用 HERDR_ROLES_REGISTRY 指定已有文件"
	textBadRegistry    = "角色注册表 %s 读取失败：%v"
	textNotObject      = "顶层必须是对象"
	textNoRoot         = "项目缺少 root"
	textRoleName       = "角色格式应为 reviewer 或 reviewer#任务简称"
	textUnknownRole    = "未定义角色：%s"
	textBadRole        = `角色的 kind 或 argv 无效，应写成 {"kind": "claude", "argv": ["claude"]}`
	textRoleProgram    = "角色启动程序与 kind 不一致"
	textNoProject      = "注册表里没有项目 %s"
	textNoProjectSpace = "项目条目缺少 spaces"
	textSpaceMissing   = "没有名为 %s 的 Space，请先在 App 里建好"
	textSpaceTwice     = "名为 %s 的 Space 不止一个，请先处理重名"
	textInitExists     = "%s 已存在，未改动"
	textInitFailed     = "无法创建 %s：%v"
	textInitDone       = "已创建 %s："
	textInitRole       = "%s 用 %s"
	textInitNext       = "可以直接修改文件，换成其他客户端或加上模型参数"
)

// 调用 Herdr
const (
	textTimeout         = "%s 超时"
	textCannotRun       = "%s 无法执行（%v）"
	textFailedCode      = "%s 失败（退出码 %d）"
	textNotJSON         = "%s 未返回有效 JSON"
	textNotJSONObject   = "%s 返回无效对象"
	textReturnedError   = "返回错误"
	textExitCode        = "退出码 %d"
	textTerminalGone    = "%s 终端不存在（not_found，%s）"
	textFailed          = "%s 失败（%s）"
	textNoProgram       = "找不到程序"
	textNoCore          = "无法确认本机 core 身份"
	textNoTerminal      = "缺少真实 HC_TERMINAL_ID；不能按界面焦点猜测当前 Space"
	textCallerGone      = "调用者终端不可用"
	textCallerAddress   = "调用者终端地址与继承身份不一致"
	textCallerNotMapped = "调用者未唯一映射到 App 的 Space 和 Tab"
	textCallerMismatch  = "App 映射与 core 身份不一致"
	textCallerMoved     = "调用者位置发生变化，请重新执行"
	textRemoteCaller    = "请在目标机器的真实 Herdr 终端运行 hr；本机不代用远端身份"
	textNoCwd           = "无法确认调用者工作目录"
	textWrongSpace      = "项目与 Space 名称不一致，请核对实际终端位置"
)

// 查找与新建
const (
	textSameRole          = "当前 Space 有多个同名角色 %s，请先消除歧义"
	textManyPanes         = "角色 Tab 不是单一终端，不能自动选择"
	textRoleEnded         = "角色终端已经结束或身份无效；请先处理旧 Tab"
	textRoleMoved         = "角色终端映射发生变化，请重新查询"
	textRoleStopped       = "角色已停止，%s 已退回登录 Shell，保留同名 Tab"
	textOtherFolder       = "同名角色属于不同仓库或 worktree；不能自动复用"
	textStillStarting     = "无法核验同名 Tab 中的 agent，可能仍在启动。不会复用或另建。到该 Tab 查看，可能在等你确认信任文件夹或更新"
	textOtherAgent        = "同名 Tab 不是预期 agent，或仍在启动、已退回 Shell；不会覆盖"
	textOtherProgram      = "无法核验角色前台程序；不会复用或另建"
	textOtherArgs         = "角色启动参数不符：%s；不会替换现有会话"
	textNoThreads         = "无法读取 Codex 恢复会话的模型信息"
	textThreadMismatch    = "恢复会话缺少模型记录或工作目录不符"
	textBadInstance       = "%q 不是有效的实例名称"
	textNotCreated        = "%s。未新建"
	textAmbiguousNext     = "有多个可用会话，请由用户指定其中一个。未新建"
	textStartingNext      = "客户端仍在启动，几秒后重新执行同一命令"
	textStartingLook      = "启动超过 10 秒仍没有就绪。到该 Tab 查看，可能在等你确认信任文件夹或更新。处理后重新执行同一命令"
	textCreatedNext       = "hc wait 后重新 hr ensure 核验；ready 才能发送任务"
	textWaitingNext       = "对方正在等待交接结果，不接受新任务。只投递协调消息。hc wait 和带 --yield 的 handoff wait 会被消息打断，由对方处理后自行续等"
	textBeingCreated      = "该角色正在由另一调用创建，请稍后重新查询"
	textNoNewTerminal     = "创建未返回 terminal；保留待核对记录，不自动重试"
	textPendingUnsure     = "上次创建结果不确定，禁止重复创建；核对 App 后处理 %s"
	textPendingAddress    = "旧记录缺少可核验的本机终端地址"
	textPendingFresh      = "%v，仍在创建保护期内，禁止重复创建"
	textPendingCheck      = "%s 旧记录核验失败，%v。无法确认已结束，保留 %s，禁止重复创建"
	textPendingAlive      = "上次创建结果不确定或终端仍存在，禁止重复创建；核对 %s"
	textPendingUnreadable = "创建记录 %s 无法读取，请核对 App 后处理"
	textPendingOther      = "创建记录 %s 与当前角色不符，请核对 App 后处理"
	textPendingBroken     = "记录无法读取"
	textPendingLock       = "记录与锁不匹配"
	textPendingKept       = "保留 %s，%v"
	textPendingArchived   = "已归档 %s"
	textNoSpaces          = "App 未返回有效 Space 列表"
	textPartialSpace      = "App 返回的 Space 不完整"
	textPartialTab        = "App 返回的 Tab 不完整"
	textListHead          = "项目 %s  Space %s"
	textListClaim         = "（任命，%s）"
	textListInvalid       = "（任命已失效）"
)

// 原地启动
const (
	textHereCwd       = "无法核对当前终端的实时工作目录"
	textHerePanes     = "当前 Tab 有多个终端，改名会影响其他终端；请用 hr ensure 新开 Tab"
	textHereRename    = "herdr-app do tab.rename 失败"
	textHereStarting  = "当前 Tab 已命名为 %s，启动 %s"
	textHereFlags     = "恢复参数核验失败：%v"
	textHereExec      = "无法启动 %s：%v"
	textHereAmbiguous = "%s 有多个可用会话：%s，请指定其中一个"
	textShown         = "%s 已存在（%s），已切换过去"
	textShowFailed    = "切换到 Tab %s 失败"
)

// 目录同步
const (
	textDocFailed  = "%s 失败，可能存在并发修改，未重试"
	textDocUnsure  = "core 中无法唯一确认 Space 和版本"
	textDocMoved   = "首个 Tab、终端或目录已变化，跳过同步"
	textDocUnknown = "core 写入结果不确定，未重试"
	textDocUnread  = "core 已写入，App 尚未确认新目录"
	textSyncFailed = "Space 目录同步未确认（%v）"
)

// 任命
const (
	textPrivateDir      = "%s 必须是本用户的私有目录"
	textClaimUnreadable = "任命登记不可读"
	textClaimUntrusted  = "任命登记不可信"
	textClaimNoTerminal = "缺少真实 HC_TERMINAL_ID，只能在本机 Herdr 终端中处理任命"
	textClaimOf         = "终端 %s 的任命"
	textClaimBusy       = "%s 正由另一调用处理，请稍后重试"
	textClientUnknown   = "无法核实当前客户端的类型和进程"

	textClaimPending    = "上次任命没有完成"
	textClaimEnded      = "任命已结束"
	textClaimReplaced   = "对话已更换"
	textClaimUnverified = "无法核实当前对话"
	textClaimTerminal   = "终端已结束或更换"
	textClaimMoved      = "Tab 名称或位置已改变"
	textClaimPlace      = "App 与 core 的位置不一致"
	textClaimPanes      = "Tab 中不止一个终端"
	textClaimExited     = "受命的客户端已退出"
	textClaimClient     = "客户端进程已更换"
	textClaimFolder     = "工作目录已不是任命时的仓库"
	textClaimCore       = "core 已更换"
	textClaimSuperseded = "已被新的任命取代"
	textClaimIdentity   = "终端身份不一致"
	textClaimNoRole     = "当前项目已没有这个角色"
	textClaimInvalid    = "%s 的任命已失效（%s），不能沿用。需要时由用户重新任命"
	textClaimUnfinished = "%s 对 %s 的任命没有完成，请在该会话重新执行 hr claim，或用 --revoke 取消"

	textRenameMoved     = "改名期间 Tab 位置发生变化，请重新核对"
	textRenameUnread    = "无法回读 Tab 名称"
	textRenameUnknown   = "改名结果未知（%v）。登记未生效，核对后重新执行同一命令"
	textRenameFailed    = "改名没有生效，Tab 仍为 %s，未登记"
	textUnnamed         = "未命名"
	textClaimNotice     = "登记只标明身份，不授予权限，不接管已有任务。"
	textClaimShared     = "本 Tab 有多个终端，改名会影响其他终端，请先移到单独的 Tab"
	textClaimNotOwn     = "本命令不是由该终端当前的客户端执行，只能为自己登记"
	textClaimNested     = "嵌套启动的客户端不能代替外层会话登记"
	textCodexHint       = "。Codex 的多个会话共用后台进程时也会这样，见 hr setup check 中的 warnings"
	textClaimStart      = "无法核实客户端进程的启动时间"
	textClaimTaken      = "当前 Space 已有同名 Tab %s，请换一个任务简称"
	textClaimOther      = "本会话已登记为 %s，请先执行 hr claim --revoke"
	textClaimDuplicate  = "Space 中出现同名 Tab"
	textClaimRefused    = "%s，任命未生效，%s"
	textNameRestored    = "名称已还原"
	textNameKept        = "名称未能还原，请执行 hr claim --revoke"
	textRevokeNotOwn    = "本命令不是由该终端执行，只能处理自己的登记"
	textRevoked         = "任命已撤销，但%s。处理后可重新执行 hr claim --revoke"
	textRevokePanes     = "Tab 中有多个终端，未改名"
	textRevokeName      = "Tab 名称未能还原"
	textClaimMainOnly   = "任命属于本终端的主会话，不适用于嵌套启动的客户端"
	textClaimIncomplete = "任命未完成（%v），请重新执行同一命令核对"
)

// 角色卡
const (
	textBadPath     = "环境变量 %s 的值 %s 无法使用：%v"
	textGuides      = "无法写出内置的说明文件 %s：%v"
	textGuidesLink  = "%s 是软链接或类型不符，没有写入，请先移走"
	textCardIgnored = "没有采用 %s，它实际是 %s，请用户换成自己的文件"
	textNoCard      = "没有 %s 的角色卡。内置的有 %s。也可以在项目中新建 roles/%s.md"
	textCardNext    = "先完整读取 cards 中的每个文件，再开始工作。内容不一致时，以排在前面的为准。用户在对话中的要求优先于角色卡"
)

// SessionStart hook 给 agent 的提示
const (
	textHookUnsure   = "无法核对本对话是否仍是任命时的对话"
	textHookClaim    = "[Herdr] 任命登记未核对（%v）。"
	textHookSession  = "[Herdr] 会话登记未完成（%v），角色核验继续。"
	textHookLost     = "[Herdr 角色] %v。不要认领角色。"
	textHookSpace    = "[Herdr 角色] Space 与项目不匹配，禁止认领。"
	textHookInvalid  = "[Herdr 角色] %v。本会话没有继承该角色，不要认领。Tab 名称可用 hr claim --revoke 还原。"
	textHookRefused  = "[Herdr 角色] %v。不要认领该角色。"
	textHookWhere    = "Space %s，Tab %s，终端 %s"
	textHookConflict = "[Herdr 角色] 当前位置（%s）对应角色 `%s`，应由 %s 担任，而 hook 类型是 %s，实际 app=%s、前台程序=%s。不要认领该角色；向用户报告类型冲突。"
	textHookInstance = "本会话是该角色的 `%s` 实例。"
	textHookVague    = "启动期程序类型暂未核实；先用 hc get 核实本人 agent 类型，匹配后再认领，不把未知状态当作类型冲突。"
	textHookPartial  = "启动期应用或前台未完全核实，暂不认领。先用 hr ensure <角色> --dry-run 核对。"
	textHookMoved    = "终端身份已变化"
	textHookDuty     = "项目职责为%s。"
	textHookModel    = "已核对启动或恢复配置 %s。"
	textHookClaimed  = "它由用户在本会话中直接任命，仅对当前对话有效。启动模板的客户端和模型不适用于本会话。"
	textHookOrder    = "角色卡内容不一致时，以排在前面的为准。"
	textHookLater    = "需要启动、复用角色或交接时，再读 %s。"
	textHookRole     = "[Herdr 角色] 当前角色模板 `%s`（%s；已核验 App 与 core 映射）。%s完整读取以下规则：%s。%s" +
		"全局角色仅定义启动配置与协作入口；具体职责、写权限由项目规则及当前授权任务确定。项目覆盖优先；角色身份不是业务授权。规则缺失时报告，不凭历史猜测。"
)

// 会话恢复
const (
	textResumeRegistry   = "角色注册表不可用"
	textResumeClient     = "注册表指定的客户端不可用"
	textResumeNoClient   = "PATH 中没有 %s，可在注册表的 clients 中指定"
	textResumeHC         = "无法查询 Herdr（%v）"
	textResumeIdentity   = "无效的终端身份"
	textResumeNoTerminal = "缺少本地终端身份"
	textResumeNotKept    = "终端未保留或身份已变"
	textResumeSettings   = "不支持的配置文件"
	textResumeModel      = "模型参数无效"
	textResumeEffort     = "推理等级无效"
	textResumeDaemon     = "后台进程参数无效"
	textResumeUntrusted  = "拒绝读取不可信的会话记录"
	textResumeFolder     = "会话目录无效"
	textResumeIsolated   = "[Herdr] 其他终端有损坏或不可读的记录，已隔离。"
	textResumeChanged    = "终端身份已经变化"
	textResumeMissing    = "原会话或目录不可用"
	textResumeForgotten  = "已取消本终端当前的本地恢复登记。原会话和历史文件保留。"
	textResumeNone       = "未登记"
	textResumeReady      = "已登记"
	textResumeUnkept     = "未启用 keep"
	textResumeUnsure     = "记录待核验"
	textResumeOff        = "恢复已停用"
	textResumeRunning    = "原进程仍在运行"
	textResumeOldCodex   = "当前 Codex 不支持 %s，请更新 Codex 后重新打开终端"
	textResumeExec       = "无法启动客户端（%v）"
	textResumeFailed     = "[Herdr] 会话未自动恢复，保留终端和记录：%v。"
)

// 诊断
const (
	textDoctorAbsent    = "未安装"
	textDoctorSpace     = "Space 重名或未打开"
	textDoctorClosed    = "未打开"
	textDoctorPending   = "创建待复核"
	textDoctorClaim     = "任命/%s/%s"
	textDoctorEnded     = "终端已结束"
	textDoctorRules     = "规则"
	textDoctorMissing   = "缺失，运行 hr setup plan 预览"
	textDoctorOutdated  = "已过期，运行 hr setup plan 预览更新"
	textDoctorNoAsk     = "未安装，仅审批和消息功能需要"
	textDoctorOff       = "已关闭"
	textDoctorReceiver  = "接收器未就绪"
	textDoctorHealthy   = "健康"
	textDoctorMCP       = "消息服务可达，非离线注册 %d（未逐个握手）"
	textDoctorNoHandoff = "未安装，仅台账功能需要"
	textDoctorOpen      = "返回 %d 条未结事项"
	textDoctorMapping   = "映射/%s"
)

var doctorKinds = map[string]string{"skill": "技能", "prompt": "全局规则", "hook": "SessionStart"}

// hr setup
const (
	textQuote           = "引号或反斜杠没有结束"
	textNoSelf          = "找不到 hr 的安装位置"
	textSetupBroken     = "记录 %s 已损坏"
	textDeadLink        = "%s 是失效的软链接，请先自行处理"
	textNotUTF8         = "%s 不是 UTF-8 文本"
	textThroughLink     = "路径经过软链接。只改写它指向的文件，链接保留"
	textMarkers         = "%s 中 %s 的标记重复或不成对，请先自行处理"
	textZshTwice        = "标记之外还有一处会话恢复脚本，请只保留一处"
	textZshOwn          = "沿用用户已有的加载语句，不由本工具管理"
	textBlockEdited     = "标记内的内容被改过"
	textBlockKept       = "标记内的内容被改过，保留现状"
	textBlockChanged    = "标记内的内容在写入后被改过，保留现状"
	textNotStandardJSON = "%s 不是标准 JSON（%v），无法安全修改"
	textTopNotObject    = "%s 的顶层不是对象"
	textStructure       = "%s 的结构不符：%v"
	textEntryChanged    = "写入的内容在之后被改过，保留现状"
	textHookShape       = "%s 中 %s 的结构不符"
	textHookUnclear     = "有一条 hook 提到了角色核验，但无法确认它的作用"
	textHookNarrow      = "已有的角色 hook 只在 %v 时运行，没有覆盖启动和恢复"
	textHookMany        = "有多个角色 hook，请只保留一个"
	textHookGone        = "指向的程序已不存在：%s"
	textHookBroken      = "已有 hook 指向的程序不存在：%s"
	textTOML            = "%s 无法解析：%v"
	textRolesShape      = "%s 的 roles 不是对象"
	textRoleExists      = "已有同名角色且内容不同，不会改写"
	textManifest        = "版本与文件摘要清单"
	textManifestBroken  = "%s 已损坏，请先自行处理"
	textNotDir          = "%s 不是目录"
	textSkillLink       = "技能目录是指向其他位置的软链接，由你自行更新"
	textSkillForeign    = "已有同名技能，不是本工具安装的"
	textSkillEdited     = "以下文件被改过：%s"
	textSkillKept       = "以下文件在写入后被改过，整个技能保留现状：%s"
	textCardShared      = "%s 与 %s 指向同一个文件 %s，请先分开"
	textCardForeign     = "已有你自己的卡，继续使用"
	textCardEdited      = "你改过这张卡，继续使用你的版本"
	textCardNewer       = "你改过这张卡，继续使用你的版本。内置的卡有新版，可以对照 %s"
	textCardNoRecord    = "没有安装记录，无法确认是否由本工具写入，保留现状"
	textCardKept        = "你改过这张卡，保留现状"
	textNoClients       = "没有检测到客户端，按默认写入，安装后才能使用"
	textClientsAbsent   = "没有检测到 %s，相应的角色先用 %s。以后可以在 %s 中更换，检查的角色换成另一家的模型会更独立"
	textRoleCommand     = "角色 %s 的命令无法解析：%v"
	textRoleSyntax      = "角色写作 名称=命令，例如 reviewer=codex。名称用小写字母开头，命令须是 %s：%s"
	textRoleTwice       = "同一个角色只能指定一次"
	textRoleUnusable    = "角色 %s 无法使用：%v"
	textRolesSelect     = "roles 补齐缺少的通用角色，role:dev 只加一个，其他的用 --role 名称=命令"
	textComponentOld    = "无法读取版本，可能是旧版"
	textComponentMixed  = "版本是 %s，hr 是 %s。各命令应使用同一版本，请一起更新"
	textComponentLacks  = "缺少 %s，请更新"
	textNoItem          = "没有可设置的项目 %s。可选：%s。其他角色用 --role 名称=命令"
	textNoUndoItem      = "没有可撤销的项目 %s。可选：%s"
	textNothing         = "没有检测到支持的客户端，请先安装，或写明项目，例如 skill:claude prompt:claude"
	textOverwrite       = "--overwrite 只能用于本次选择的项目：%s"
	// 菜单中只显示标记之前的部分，命令行的用法在那里不适用。
	textAddOverwriteMark = "。要用新内容替换"
	textAddOverwrite     = textAddOverwriteMark + "，加 --overwrite %s"
	textNotAsPreviewed   = "文件或选择与预览不一致，未写入任何内容。请重新预览并由用户确认"
	textLabelApply       = "写入 %s"
	textLabelUndo        = "撤销设置"
	textGone             = "写入的内容已不在文件中，可能已被删除或改写。没有改动文件，只清除记录"
	textLost             = "没有安装记录，只能移除仍属于本工具的内容。如果当时用 --overwrite 替换过你的内容，无法从这里恢复"
	textNoteNew          = "已打开的会话读不到新规则，写入后请新开会话"
	textNoteTrust        = "Codex 会跳过未确认的 hook。写入后请用户在 Codex 中运行 /hooks 查看并信任"
	textNoteZsh          = "会话恢复从新开的终端开始生效"
	textNoteNoHook       = "%s 没有启用 hook，启用 zsh 后它们的会话不会自动恢复"
	textSetupPiped       = "hr setup：不在终端中，只做检查。用法：hr setup check|plan|apply|undo|recover，详见 hr setup --help"
)

var componentNames = []string{"hc", "herdr-app", "handoff", "hv", "ask-human", "herdr-mods", "herdr-prefs"}

var quietComponents = []string{"herdr-mods", "herdr-prefs"}

var componentUse = map[string]string{
	"hc": "终端与 agent 消息", "herdr-app": "Herdr App 窗口", "handoff": "交接台账和远程路由",
	"hv": "访问其他设备", "ask-human": "手机审批，可选",
	"herdr-mods": "Herdr App 面板", "herdr-prefs": "同步 Herdr 偏好",
}

var impacts = map[string]string{
	"skill":  "新增一个技能目录，agent 在需要时读取。",
	"prompt": "在全局规则文件中加入一段带标记的触发条件，不改其他内容。",
	"hook":   "每次启动或恢复会话时运行 hr hook，核对角色并登记会话，会增加少量启动时间和上下文。",
	"zsh":    "Herdr 重启后自动继续原来的会话。会停用 Herdr 自带的恢复（取消 OSC7577_TOKEN），没有启用 hook 的客户端不再自动恢复。",
	"card":   "把角色卡放到本机，方便你修改。不放也能用内置的卡。",
	"roles":  "定义角色对应的客户端和启动参数。未定义时不能用 hr ensure 启动角色。",
}

// Codex 的后台进程。{codex} 换成实际的程序。
const (
	textDaemon = "Codex 的多个会话共用一个后台进程，命令会带着第一个会话的终端身份执行。交接、任命和 hv 会记到别的终端名下，" +
		"角色之间无法正确配合。Herdr 也要求 Codex 不使用后台进程"
	textDaemonSolo   = "{codex} --no-daemon"
	textDaemonAlways = "手动启动 Codex 时都加上这个参数，已打开的会话要重新打开。从 Herdr App 直接打开的，以及本工具写入的角色已经带上"
	textDaemonBefore = "会中止正在后台运行的 Codex 任务，先确认没有需要保留的"
	textDaemonOff    = "{codex} features disable daemon_auto_start"
	textDaemonStop   = "关闭已打开的 Codex 会话，执行 {codex} app-server daemon stop，再重新打开"
	textDaemonRoles  = "已有的角色 %s 没有带这个参数，请自行在 %s 的 argv 中加上 %s"
	textDaemonUnsure = "无法确认 Codex 的多个会话是否共用一个后台进程。共用时，交接和任命会记到别的终端名下"
	textDaemonCheck  = "{codex} features list"
	textDaemonLook   = "查看 daemon_auto_start 一行，为 true 时启动 Codex 要加 --no-daemon。没有这一行，或该版本没有此命令时不受影响"

	textRoleInProject = "%s（项目 %s）"
	textAdviceCheck   = "请先核对：%s"
	textAdviceFix     = "请先处理："
	textAdviceStart   = "启动时使用："
)

// 菜单
const (
	textPlainRead      = "按回车返回 › "
	textPlainAsk       = "输入编号后回车，0 返回，Ctrl+C 退出 › "
	textBadNumber      = "没有这个编号，或这一项不能选"
	textNotSelectable  = "这一项不能选"
	textTooSmall       = "窗口太小"
	textFooterTyped    = "编号 %s · 回车确认 · 0 返回"
	textFooterMore     = "↓ 还有 %d 行 · "
	textFooterPick     = "↑↓ 选择 · 回车确认 · Esc 返回 · Ctrl+C 退出"
	textFooterRead     = "↑↓ 翻看 · Esc 返回 · Ctrl+C 退出"
	textNothingWritten = "没有写入任何内容。"

	textNamedRole = "角色 %s"
	textNamedCard = "角色卡 %s"
	textNamedOf   = "%s 的%s"

	textCaution       = "注意：%s。"
	textCautionFix    = "  %s：%s"
	textCautionThis   = "处理"
	textCautionAll    = "也可以对所有会话关闭它"
	textCautionImpact = "    影响：%s。"
	textCautionCheck  = "  核对：%s"
	textRemindSolo    = "手动启动 Codex 时请用 %s"
	textRemindFix     = "Codex 的后台进程需要先处理：%s"
	textRemindCheck   = "请核对 Codex 是否共用后台进程：%s"

	textChecking         = "正在检查…"
	textCheckFailedTitle = "检查没有完成"
	textCheckFailed      = "检查没有完成：%v"
	textNoFileChanged    = "没有改动任何文件。"

	textHomeTitle      = "hr setup · 检查结果"
	textHomeIntro      = "这里把 Outrider 接到你的 agent 上。先看，再选，确认后才会写入，之后也能撤销。"
	textHomePrograms   = "程序"
	textHomeClients    = "客户端"
	textHomeNoClient   = "  没有找到 Claude Code、Codex、Devin 或 Agy。请先安装其中一个。"
	textHomeReady      = "。推荐的内容已经配置好了"
	textHomeStuck      = "。有些内容你改过或无法自动处理，默认不动，进去可以看原因"
	textMenuSelect     = "选择要配置的内容"
	textMenuSelectHelp = "下一步会先给你看改动，不会直接写入"
	textMenuUndo       = "撤销写入过的内容"
	textMenuHelp       = "接下来做什么"
	textMenuExit       = "退出"

	textRecoverTitle  = "上次写入没有完成"
	textRecoverButton = "还原到写入前"
	textRecoverLater  = "先不处理，退出"
	textRecoverKeep   = "保留这些文件现在的样子，还原其余文件"
	textRecovering    = "正在还原…"
	textRecovered     = "上次的写入已处理"
	textRecoverBack   = "上次的写入没有完成，以下文件已还原："
	textRecoverNone   = "没有需要还原的文件。"
	textRecoverKept   = "以下文件在中断后又被修改，保留了现在的样子："
	textRecoverLeft   = "以下临时文件的内容对不上，没有删除，核对后可以自己删："

	textSelectIntro      = "已勾选的是推荐内容。回车勾选或取消，选好后到最后一项看改动。"
	textPickClients      = "给哪些客户端配置"
	textPickKinds        = "配置什么"
	textRecommended      = "（推荐）"
	textOptional         = "（可选）"
	textPickRoles        = "需要哪些角色"
	textPickHave         = "（已有 %s，不会改动）"
	textPickRole         = "%s：%s，用 %s"
	textRolesStuck       = "角色：无法自动处理"
	textChangeClient     = "更换角色使用的客户端"
	textChangeClientHelp = "写代码和检查用不同的客户端，更容易发现问题"
	textChangeIntro      = "回车换成下一个客户端，Esc 返回。"
	textPickReady        = "选好了"
	textPickGo           = "看看会改哪些文件"
	textNoneTitle        = "还没有勾选"
	textNoneText         = "至少勾选一项，再看改动。"

	textPlanning     = "正在计算改动…"
	textNoPreview    = "无法预览"
	textPreviewTitle = "预览改动"
	textPreviewIntro = "还没有写入。选中文件可以看具体改动，选最后的“确认写入”才会写。"
	textPreviewNone  = "勾选的内容没有需要写入的改动。"
	textPreviewStuck = "这些不会改动："
	textPreviewAfter = "写入后"
	textReplace      = "用新内容替换%s"
	textReplaceHelp  = "你改过的那部分会被换掉，写入前会备份"
	textConfirm      = "确认写入 %d 个文件"
	textConfirmHelp  = "写入前自动备份，中途出错会全部还原"
	textDetails      = "具体改动"

	textFileCount       = "（%d 个文件）"
	textFileUndo        = "移除当时写入的内容"
	textFileLink        = "路径经过软链接，实际改写 %s，链接保留"
	textVerbMixed       = "更新"
	textWholeDelete     = "整份删除，现在的内容如下："
	textWholeDeleteOnly = "整份删除"
	textWholeCreate     = "整份新建，内容如下："
	textWholeCopy       = "整份复制自 %s"

	textWriting       = "正在写入…"
	textWriteFailed   = "写入时出错"
	textWrote         = "已写入 %d 个文件。"
	textWroteBackup   = "备份在 %s。"
	textRechecking    = "正在再次检查…"
	textRecheckFailed = "再次检查没有完成：%v"
	textRecheckGood   = "再次检查：勾选的内容都已生效。"
	textRecheckBad    = "再次检查，以下内容没有生效："
	textRoleNotSaved  = "角色 %s：没有登记"
	textFinished      = "写入完成"
	textFinishExit    = "完成，退出"
	textFinishHome    = "返回主菜单"
	textFarewellUndo  = "撤销：再次运行 hr setup，选“撤销写入过的内容”。"

	textFinding       = "正在查找写入过的内容…"
	textUndoTitle     = "撤销"
	textUndoNothing   = "没有找到可以撤销的内容。"
	textUndoIntro     = "撤销会移除写入过的内容，你自己的内容不动。先选范围，下一步会给你看改动。"
	textUndoAll       = "全部撤销"
	textUndoAllHelp   = "移除下面所有内容"
	textUndoShared    = "。%s 共用这一份，撤销后都读不到"
	textNoUndo        = "无法撤销"
	textRemoveTitle   = "预览撤销"
	textRemoveIntro   = "还没有撤销。选中文件可以看具体改动，选最后的“确认撤销”才会执行。"
	textRemoveKept    = "这些会保留："
	textRemoveConfirm = "确认撤销"
	textRemoving      = "正在撤销…"
	textRemoveFailed  = "撤销时出错"
	textRemovedTitle  = "已撤销"
	textRemoved       = "已撤销。"
	textRemovedKept   = "你改过的部分保留在原处。"
	textRemovedNew    = "已经打开的会话仍记得旧规则，重新打开后生效。"

	textNextTitle   = "接下来"
	textNextNew     = "- 新开一个 agent 会话。已经打开的会话读不到新规则。"
	textNextTry     = "- 先试一次：在你的项目里新开一个 agent，对它说“%s”"
	textNextDev     = "  它找到问题后，接着说“让 dev 改掉最重要的那条，改完你再检查一遍。”"
	textNextRoles   = "- 想让几个 agent 分工配合，可以回到菜单勾选角色，例如 dev 和 reviewer。"
	textNextNoHV    = "- 要让 agent 访问其他设备，先安装 hv，再用 hv add 登记。"
	textNextPhone   = "- 想在手机上批准操作，在自己的终端运行 ask-human telegram-setup。这里不会读取你的凭据。"
	textNextNoPhone = "- 想在手机上批准操作，先安装 ask-human，再在自己的终端运行 ask-human telegram-setup。这里不会读取你的凭据。"
)

var (
	textTooSmallHelp = []string{"放大后继续", "Esc 返回", "Ctrl+C 退出"}
	textRecoverAsk   = []string{"上次写入被强制中断，要先处理才能继续。", "还原会把上次涉及的文件恢复成写入前的样子。"}
	textRecoverDone  = []string{"上次的改动其实已经全部生效，只差收尾，现在已经补上。没有还原任何文件。", "不想要的话，可以用“撤销写入过的内容”移除。"}
	textNextHV       = []string{"- 要让 agent 访问其他设备，先看清楚是不是那台，再登记。把 lab 换成你平时 ssh 用的名称：", "    hv add lab --dry-run", "    hv add lab --digest <上一条给出的摘要>"}
)

var (
	kindOrder  = []string{"skill", "prompt", "hook", "zsh", "card"}
	kindTitles = map[string]string{"skill": "使用说明", "prompt": "触发规则", "hook": "启动时核对角色（hook）", "zsh": "重启后自动继续会话（zsh）", "card": "角色卡"}
	kindWhy    = map[string]string{
		"skill":  "告诉 agent 交接、访问其他设备和分工时怎么操作，用到时才读。",
		"prompt": "在客户端的全局规则文件里加一小段，告诉 agent 什么时候该看使用说明。你原有的内容不动。",
		"hook":   impacts["hook"],
		"zsh":    impacts["zsh"] + "需要同时勾选上一项。",
		"card":   impacts["card"],
	}
	fileUses = map[string]string{
		"skill":  "给 agent 的使用说明，用到时才读",
		"prompt": "加一小段规则，告诉 agent 什么时候看使用说明",
		"hook":   "让客户端启动时运行 hr hook，核对角色",
		"zsh":    "让新开的终端自动继续原来的会话",
		"card":   "放一份角色卡，方便你修改",
		"role":   "登记角色和它使用的客户端",
	}
	stateTitles     = map[string]string{stateMissing: "未配置", stateCurrent: "已是最新", stateOutdated: "有新版", stateModified: "你改过", stateConflict: "无法自动处理", stateUnavailable: "不可用"}
	componentStates = map[string]string{stateMissing: "没有安装", stateOutdated: "需要更新"}
	verbs           = map[string]string{"create": "新建", "update": "修改", "delete": "删除"}
	roleUses        = map[string]string{"dev": "写代码，自己测好再交", "reviewer": "独立挑错，不帮着改", "lead": "带队，你只跟它说话", "designer": "做界面", "advisor": "帮你选方案"}
	// trials 是写入角色后建议先试的一句话，按推荐顺序。
	trials = [][2]string{
		{"reviewer", "你来当 reviewer，看一下最近一次提交。"}, {"dev", "你来当 dev，改一个你觉得最值得改的小问题。"},
		{"lead", "你来当 lead，说说这个项目接下来该做什么。"}, {"designer", "你来当 designer，看看这个页面哪里难用。"},
		{"advisor", "你来当 advisor，说说这个项目的结构有什么风险。"},
	}
)
