package hv

// 面向用户的文字都在这里。本次只有中文，以后增加语言时从这个文件着手。

const usageVisit = `用法：hv [选项] [主机[/Space[/Tab]]]
      hv -m -s <Space> <主机>
      hv list | sync <主机/Space> | unmount <主机/Space> | recover <主机/Space>

按需访问其他机器上的 Herdr Space 和终端。省略主机时显示设备菜单，默认交互。

选项：
  -o, --observe        旁观，不能输入，也不改变远端尺寸
  -p, --peek           只看快照，指定 Tab 时输出一屏后退出
      --json           快照使用 JSON
  -s, --space <名称>   选择 Space，可以用名称或 ID
  -m, --mount          把整个 Space 映射到本机的 Herdr App
  -n, --new-tab        把选中的终端加入本机的临时访问 Space
      --idle <秒>      在后台空闲多久后自动脱离，默认 300，0 表示不脱离
      --version        显示版本
  -h, --help           显示帮助

映射：
  list                 列出映射和连接状态
  sync                 让映射与远端当前的 Tab 一致
  unmount              关闭映射，远端终端保留
  recover              继续被中断的同步

登记设备：hv add <SSH 名称>
版本与构建：hv version
执行命令：hv exec、batch、run、get、read、wait、file read、connect、disconnect、doctor，各有 --help

菜单：方向键、搜索或编号加回车选择，Esc 返回，Ctrl+R 刷新，Ctrl+C 退出。
旁观：方向键移动，q 脱离。
交互：Ctrl+\ 或 ~. 脱离，~? 打开菜单，~~ 输入一个 ~。
`

const usageAdd = `用法：hv add [--name <名称>] [--dry-run] [--digest <摘要>] [--json] <SSH 名称>

读取一台设备的 Core ID 和类型，登记后测试连通。只连接指定的这一台。

  --name <名称>        在 hv 中使用的名称，默认与 SSH 名称相同
  --dry-run            只连接并显示将登记的内容，不写入
  --digest <摘要>      预览给出的摘要，设备身份、名称或类型与预览不同时停止
  --json               输出 JSON
`

const usageVersion = `用法：hv version

输出 JSON：版本、提交、平台和程序摘要。
`

const usageDoctor = `用法：hv doctor

列出登记的设备、连接状态和当前持有的连接。不修改任何内容，也不会启动 Herdr Core。
`

const usageOnce = `  --once               用完即释放，不留空闲连接
`

var usageRoute = map[string]string{
	"connect": `用法：hv connect [--idle <秒>] <设备>

预先建立连接，供后面的命令共用。--idle 是空闲多久后释放，1–900，默认 300。
`,
	"disconnect": `用法：hv disconnect <设备>

释放当前终端持有的连接，其他使用者不受影响。
`,
	"exec": `用法：hv exec [选项] <设备> -- <程序> [参数…]

在设备上执行一个程序，输出和退出码与直接执行相同。不经过 shell。

` + usageOnce + `  --cwd <目录>         工作目录
  --timeout <秒>       最长运行时间，1–600，默认 60
  -i                   把标准输入转发给程序
  --json               输出 hc 的原始 JSON，用其中的 code 判断结果
`,
	"run": `用法：hv run [选项] <设备> -- <程序> [参数…]

在设备的新终端中启动程序并立即返回。输出中的 job 供 hv get、read、wait 使用。

` + usageOnce + `  --cwd <目录>         工作目录
  --outlive-parent     发起它的终端结束后仍继续运行
`,
	"batch": `用法：hv batch [--once] <设备>

从标准输入读取 JSON，依次执行多个短命令，例如 [["pwd"],["ls","-l"]]。任何一项失败后停止。

` + usageOnce,
	"file": `用法：hv file read [--once] <设备> <路径>

输出设备上一个文件的内容。

` + usageOnce,
	"get": `用法：hv get [--once] <job>

输出 hv run 所启动任务的状态。

` + usageOnce,
	"read": `用法：hv read [--once] <job>

输出任务当前的屏幕内容。

` + usageOnce,
	"wait": `用法：hv wait [--once] <job>

等待任务结束并输出结果。

` + usageOnce,
}

// 用法错误。
const (
	textUnknownOption = "不认识的选项 %s"
	textNeedValue     = "%s 需要一个值"
	textNeedNumber    = "%s 需要整数"
	textNoValue       = "%s 不接受值"
	textTooFew        = "缺少参数"
	textTooMany       = "多余的参数 %s"
	textOnePath       = "只支持读取一个路径"
	textOnlyRead      = "只支持 file read"
	textNeedProgram   = "请在 -- 后提供程序及参数"
	textTimeoutRange  = "--timeout 应为 1–600 秒"
	textPathUsage     = "使用 主机/Space[/Tab] 或 -s，不能混用"
	textIdleNegative  = "--idle 不能为负数"
	textHostUsage     = "设备参数应为 SSH Host 别名"
	textJSONUsage     = "--json 只用于快照"
	textPeekUsage     = "用法：hv --peek 主机[/Space[/Tab]]"
	textTabUsage      = "请指定一个 Tab 或整组映射"
	textNeedTTY       = "交互需要终端，快照请用 -p"
	textNewTabUsage   = "用法：hv -n 主机/Space/Tab"
	textMappingUsage  = "用法：hv list，或 hv sync、unmount、recover 加 主机/Space"
	textSpaceUsage    = "用法：hv 主机 -s Space [--mount]"
)

// 环境与外部程序。
const (
	textNoHome   = "需要 HOME 为绝对路径"
	textTimeout  = "%s 超时"
	textNotFound = "找不到 %s，请检查 PATH"
	textExit     = "%s 失败，退出码 %d"
	textReceipt  = "%s 未得到有效回执，核对现场后再操作"
	textNoOrigin = "无法核验本机 Core，已停止以避免回连当前终端"
	textNetwork  = "网络中断"
)

// 登记与连接。
const (
	textUnsafeConfig   = "不安全的配置文件 %s，须为本人所有、他人不可写的普通文件"
	textBadConfig      = "配置无效 %s"
	textUnknownTarget  = "未授信的 HC 目标 %s，请核对 %s。未尝试 SSH"
	textNeedTerminal   = "需要真实 Herdr 终端身份"
	textLeaseTimeout   = "路由申请超时，请用 hc machine ls 核对，不自动重试"
	textNoRoute        = "未能取得 HC 连接，未执行远端操作"
	textRouteChanged   = "HC 连接与登记或申请时不符，已停止"
	textConfigChanged  = "登记已变化，请刷新"
	textCleanup        = "清理未确认，请用 hc machine ls 核对目标 %s，勿重放原操作"
	textIdleRange      = "空闲时间应为 1–900 秒"
	textOwnerGone      = "发起终端已结束"
	textHolding        = "%s → %s · 空闲 %d 秒释放"
	textHeldAlready    = "当前终端已持有此连接 · 空闲 %d 秒释放"
	textHoldBusy       = "正在建立或释放连接"
	textHoldChanged    = "持有身份已变化"
	textReleasedEarly  = "建立期间已被释放"
	textConnectUnknown = "连接未确认，请用 hv doctor 核对"
	textConnectFailed  = "未能建立连接"
	textDisconnectHere = "请从发起终端断开"
	textDisconnected   = "当前终端已释放使用权，其他使用者不受影响"
	textNoHold         = "当前终端没有此连接"
	textOwnerChanged   = "发起终端已变化"
	textHoldReplaced   = "持有者已更换"
	textHoldDead       = "持有进程已退出，请用 hv doctor 核对"
	textReleaseTimeout = "等待释放超时，请用 hv doctor 核对"
)

// routeTexts 把 internal/route 的错误换成面向 hv 用户的说明。那些错误与 handoff 共用，处理办法也按 handoff 写。
var routeTexts = [][2]string{
	{`temporary route creation uncertain: (.*); check hc machine ls and run handoff routes recover \w+`, "没有确认连接已建立：$1。一分钟后可以重试"},
	{`temporary route creation uncertain; check hc machine ls and run handoff routes recover \w+`, "没有确认连接已建立。一分钟后可以重试"},
	{`temporary route may still appear after an unconfirmed creation; retry in about (\d+) seconds`, "上次的连接还没有确认结果，请约 $1 秒后重试"},
	{`(?:another route creation has not finished|temporary route is still being created); retry later`, "正在建立连接，请稍后重试"},
	{`temporary route not connected; verify routes before retry`, "没有连上，请用 hv doctor 核对后重试"},
	{`; cleanup pending, run handoff routes recover \w+`, "。连接记录尚未清除，可用 hv doctor 核对"},
	{`temporary route missing; run handoff routes recover \w+ before retry`, "上次的连接已不在，但仍有程序在使用它的记录。请等它们结束后重试"},
	{`managed route unavailable or configuration changed`, "已有的连接离线或登记已变化，请用 hv doctor 核对"},
	{`SSH target already bound to a different or unknown core`, "这个 SSH 名称已有连接，但 Core 与登记不同或尚未确认，请用 hc machine ls 核对"},
	{`existing route does not match the requested entry`, "已有的连接与登记不一致，未借用，请用 hc machine ls 核对"},
	{`existing route ambiguous or offline`, "已有的常驻连接离线或不唯一，请用 hc machine ls 核对"},
	{`temporary route identity changed; check hc machine ls before recovery`, "连接的身份已变化，请用 hc machine ls 核对"},
	{`interrupted (?:before the route was (?:created|ready)|while (?:another process is changing this route|checking routes))`, "已中断"},
	{`hc machine (\w+) failed; recheck route state`, "hc machine $1 失败，请用 hv doctor 核对"},
	{`invalid hc machine list`, "无法识别 hc machine ls 的结果"},
	{`ambiguous machine names`, "hc machine ls 中有重名的连接，请先核对"},
	{`no verified connected route for \S+`, "连接已断开"},
	{`unsafe managed route directory|unsafe route journal`, "连接记录的权限或类型不安全，已停止"},
	{`invalid route journal; refusing to modify connections`, "连接记录无法解析，没有改动任何连接"},
	{`route removal unconfirmed`, "没有确认连接已移除"},
}

// hv doctor。
const (
	textDoctorTargets  = "本地目标 %d · %s\n"
	textDoctorNoCore   = "本机 Herdr Core 没有运行，已跳过连接检查。hv 不会代为启动"
	textDoctorReady    = "本机身份已核验，连接就绪"
	textDoctorManaged  = "受管 %s · %s\n"
	textDoctorHold     = "%s · %s · 持有终端 %s · %s"
	textUnchecked      = "未检查"
	textNotConnected   = "未连接"
	textConflict       = "冲突"
	textRecordUsed     = "在用或待释放"
	textRecordStale    = "记录待核对"
	textHoldStale      = "记录残留，持有进程已退出"
	textTemporary      = "临时"
	textBorrowed       = "借用"
	textHoldUnreadable = "持有记录待复核"
)

// 远端执行。
const (
	textBatchStopped   = "hv: 第 %s 项退出 %s，后续未执行"
	textBatchInput     = "batch 需要 1–100 组 JSON argv，每组最多 128 项，共 64 KiB 以内"
	textJobFormat      = "请使用 hv run 返回的 job 标识"
	textJobCore        = "任务所属 Core 不匹配"
	textJobChanged     = "任务终端身份已变化"
	textAddressChanged = "地址变化"
	textSubmitted      = "任务已提交，核对原地址，勿重发：%s"
)

// 登记设备。
var addRefusals = map[string]string{
	"no-hc":     "没有找到 hc，请先在该设备上安装 Herdr",
	"no-core":   "Herdr Core 没有运行，请先在该设备上启动。hv 不会代为启动",
	"no-check":  "无法确认 Herdr Core 是否在运行（需要 perl 或 python3），已停止。可按说明手工登记",
	"no-status": "hc server status 执行失败，请在该设备上检查 Herdr Core",
}

const (
	textAddUnreachable = "无法连接 %s：%v"
	textUnrecognized   = "返回内容无法识别"
	textNoCoreID       = "无法识别 Core ID"
	textAppClosed      = "该设备装有 Herdr App，但窗口没有打开。打开后才能查看它的 Space 和 Tab"
	textNameTaken      = "%s 已登记为另一个 SSH 名称 %s，未改动。可用 --name 换一个名称"
	textCoreDiffers    = "%s 已登记，但 Core ID 不同：登记的是 %s，现在是 %s。未改动。确认设备确实重装或更换后，自行修改 %s"
	textAlreadyAdded   = "这台设备已登记为 %s，未改动"
	textBadHost        = "请给出 SSH 配置中的 Host 别名，不支持 user@host 或附加参数"
	textBadName        = "名称只能使用字母、数字、点、下划线和短横线，最多 64 个字符"
	textThisMachine    = "这是本机，不需要登记"
	textDigestDiffers  = "与预览不一致，未登记。%s 现在是 Core %s、类型 %s，配置在 %s。请重新预览"
	textSameDevice     = "%s 与已登记的 %s 是同一台设备，hv 仍通过 SSH 名称 %s 访问，未改动"
	textKind           = "类型 %s"
	textKindDiffers    = "登记的类型是 %s，现在检测为 %s，未改动"
	textPreview        = "以上是预览，未写入 %s\n登记时加上 --digest %s"
	textAlreadyListed  = "已登记，无需改动"
	textAdded          = "已登记到 %s"
	textAddedBefore    = "已登记为 %s，无需改动"
	textMoved          = "%s 的实际位置已变化，未登记。请重新预览"
	textTooBig         = "登记后 %s 会超过 %d 字节，无法再读取。未改动"
	textTestOK         = "连通测试通过%s"
	textTestSkipped    = "未做连通测试：%s"
	textTestFailed     = "连通测试失败：%s"
	textTestOutside    = "不在 Herdr 终端中，请在 Herdr 终端里执行 hv exec 确认"
	textTestNoCore     = "本机 Herdr Core 没有运行，hv 不会代为启动"
	textTestOther      = "没有连接 %s 原有的入口，需要时执行 hv exec %s -- true"
)

// 清单与快照。refusals 是远端脚本给出的原因。
var refusals = map[string]string{
	"no-hc":     "目标机上找不到 hc，请检查它的 ~/.local/bin 和 PATH",
	"no-core":   "目标机的 Herdr Core 没有运行，请先在目标机上启动。hv 不会代为启动",
	"no-check":  "无法确认目标机的 Herdr Core 是否在运行（需要 perl 或 python3），已停止",
	"no-status": "无法读取目标机的终端清单，请确认目标机的 App 和 core 正在运行",
	"no-app":    textNoLayout + "。目标是没有 App 的服务器时，先运行 hv add <主机>",
	"no-hash":   "目标机上没有 sha256sum 或 shasum，无法核对终端的身份，已停止",
	"changed":   "目标已移动、退出或身份改变，请刷新后重选",
}

var statusNames = map[string]string{"working": "工作中", "blocked": "待处理", "done": "完成", "idle": "空闲", "error": "异常"}

const (
	textListFormat     = "清单格式异常，请确认远端启动脚本没有向标准输出写入额外内容"
	textNoLayout       = "无法读取目标机的 App 布局，请确认目标机的 App 正在运行"
	textOwnCore        = "所选设备指向当前 Core，请改选其他设备"
	textNoFrame        = "未取得有效快照"
	textOneTerminal    = "未唯一匹配，请先用 -p 查看终端地址"
	textSpaceAmbiguous = "Space 不存在或重名，请在菜单选择或使用完整 ID"
	textTabAmbiguous   = "Tab 不存在或同名，请用菜单选择或指定终端地址"
	textManyPanes      = "多个窗格，请指定终端地址"
	textSnapshot       = "快照"
	textSnapshotLine   = "快照 · %s · %s · %s"
	textNoSize         = "尺寸未知"
	textUnknown        = "未知"
	textIncomplete     = "画面可能不完整"
	textPeekNote       = "选一个终端查看当前屏幕"
	textPeekPrompt     = "回车返回  r 刷新  o 旁观"
	textPeekInteract   = "  i 交互"
	textPeekQuit       = "  q 退出 › "
)

// 菜单。
const (
	textDevices         = "hv  /  HC · SSH 设备"
	textAlias           = "SSH 别名 › "
	textBadAlias        = "请输入有效的 SSH Host 别名"
	textReading         = "正在读取 %s 的本机终端…"
	textSpacesAndAgents = "Space 与 agent"
	textSpaceGone       = "原 Space 已无可访问的终端"
	textPickPane        = "选择窗格"
	textPanes           = "%d 个窗格"
	textObserve         = "旁观"
	textInteract        = "交互"
	textConnected       = "● 已连接"
	textDrifted         = "◐ 映射有变"
	textMappingNote     = "%s · %s模式 · %d Tabs"
	textOpenLocal       = "↗ 打开本地 Space"
	textCloseLocal      = "⊖ 断开整个 Space"
	textSyncTabs        = "↻ 同步远端 Tab"
	textMountSpace      = "连接整个 Space 到本地"
	textConfirmClose    = "断开 %s / %s？"
	textCloseNote       = "关闭本地映射，远端终端保留"
	textKeep            = "取消，保留连接"
	textCloseAll        = "确认断开整个 Space"
	textConfirmSync     = "同步远端 Tab？"
	textCancel          = "取消"
	textConfirm         = "确认同步"
	textLeft            = "已离开 %s，可刷新清单"

	textNoOptions     = "  暂无可选项"
	textNoMatch       = "  无匹配结果"
	textPages         = "%d/%d   p 上页   n 下页"
	textNumberHelp    = "0 返回   q 退出"
	textNumberManual  = "a 手输别名   "
	textNumberRefresh = "r 刷新   "
	textChoose        = "选择 › "
	textBadNumber     = "请输入当前页的编号或下方快捷键"
	textSearch        = "搜索 / 编号 › %s▏  %d 项"
	textMenuHelp      = "↑↓ 选择 · 回车进入 · Esc 返回"
	textFullBack      = "Esc 返回 · Ctrl+C 退出"
	textFullManual    = "Ctrl+A 手输 · Ctrl+C 退出"
	textFullRefresh   = "Ctrl+R 刷新 · Ctrl+C 退出"
)

// 接入终端。
const (
	textInteractHint  = `交互 · Ctrl+\ 或 ~. 脱离，~? 菜单，~~ 输入 ~`
	textObserveHint   = "旁观 · q 脱离"
	textRedirected    = "已定位本地映射 Tab"
	textNoFocus       = "无法确认本地焦点，保留手动脱离"
	textIdleDetached  = "后台空闲，已脱离"
	textSwitched      = "已切换到现有交互连接"
	textAlreadyOpen   = "此终端已有交互连接，请先脱离"
	textReconnect     = "\n网络中断，%d 秒后重连 · 回车取消\n"
	textCancelled     = "已取消连接"
	textVerifyTimeout = "连接或核验超时"
	textBanner        = "远端启动输出过长"
	textStuck         = "连接未正常退出"
	textEndedEarly    = "连接在核验前断开"
	textEnded         = "连接已断开，请刷新清单后重选"

	textSessionNote   = "已脱离 · Ctrl+D 会传给远端"
	textSessionBack   = "返回上级，保持脱离"
	textSessionResume = "重新进入交互"
	textSessionWatch  = "只读旁观，q 返回"

	textObserving    = "旁观 %s  行 %d/%d  列 %d/%d"
	textObserveHelp  = "方向键/hjkl 移动 · G 跟随 · q 返回"
	textSizeLost     = "已无法跟踪远端尺寸，画面可能不准 · q 返回"
	textBadSize      = "远端尺寸异常"
	textTooLarge     = "远端输出超出限制"
	textTargetGone   = "旁观目标已结束或发生变化"
	textObserveEnded = "旁观连接已断开，请刷新后重选"
)

// 代理向菜单和 hv list 报告的状态。
const (
	stateWaiting      = "待连接"
	stateConnecting   = "连接中"
	stateConnected    = "已连接"
	stateReconnecting = "重连中"
	stateDetached     = "已脱离"
	stateFailed       = "连接失败"
	stateUnknown      = "状态待核实"
	stateRemoved      = "已移除"
)

// 整组映射。
const (
	textAppReply         = "Herdr App 的 %s 结果不确定，请检查 App"
	textNeedApp          = "请在本机 Herdr App 的普通终端中管理映射"
	textSelfUnknown      = "无法核验当前终端"
	textNotInApp         = "当前终端不在本机 App 中"
	textBadRecord        = "映射记录 %s 已损坏，没有改动它。请核对本机的 Space，再自行移走这个文件"
	textBadKey           = "无效映射 ID"
	textNoMapping        = "找不到本地映射"
	textNoTabs           = "映射已无 Tab"
	textForeignTab       = "发现额外或已替换的 Tab / 窗格，拒绝关闭"
	textNotOurs          = "终端已脱离 hv 管理，拒绝关闭"
	textStarting         = "代理仍在启动，等它就绪后再关闭"
	textNotStarted       = "代理没有启动，未关闭。请到对应的 Tab 查看原因，不需要时在 App 中关闭这个 Space"
	textCloseUnknown     = "未确认本地 Space 已关闭，保留记录"
	textTabCloseUnknown  = "未确认旧 Tab 已关闭"
	textIncompleteTabs   = "Tab 创建不完整"
	textNoMappings       = "暂无映射"
	textMappingChanged   = "映射已变化，请重新选择"
	textMappingAmbiguous = "映射不存在或重名，请用 hv list 核对本地 ID"
	textUnmounted        = "已断开本地映射"
	textAlreadyMapped    = "已经接入该终端"
	textNoNewTab         = "无法定位新建 Tab"
	textModeDiffers      = "已有不同模式的映射，请先 unmount"
	textNeedSync         = "远端 Tab 或终端身份变化，请同步映射"
	textNeedUnmount      = "映射不完整，请先 unmount"
	textNeedRecover      = "存在未完成的同步，请先用 hv recover 恢复"
	textTabClosed        = "对应本地 Tab 已关闭，请同步映射"
	textTabFound         = "已定位现有 Tab"
	textVisits           = "临时访问 · "
	textVisitsSync       = "临时访问不支持整组同步"
	textLocalChanged     = "本地 Space 已变化"
	textLayoutChanged    = "布局发生变化，停止同步"
	textLayoutUnknown    = "布局尚未确认"
	textLayoutPending    = "目标布局未就绪"
	textNothingToRecover = "未找到唯一的待恢复映射"
	textRecovered        = "映射已恢复"
	textCannotSync       = "映射不可同步，核对 hv list 或 hv recover"
	textSyncTarget       = "请指定一个可同步的远端 Space"
	textSyncPreview      = "新增 %d · 关闭本地代理 %d  %s"
	textSynced           = "新增 %d · 移除 %d · 改名 %d"
	textRollback         = "操作中断：%w。恢复待核对：%v"
	textCommitPending    = "已进入提交阶段，请用 hv recover 继续核验：%w"
	textOtherMark        = "已有不同的映射来源，保留原标记"
	textNoMark           = "侧栏去重未启用："
	textWrongBridge      = "本机映射已变化"
	textNotReady         = "映射尚未就绪"
	textBridgeChecking   = "正在核对当前终端"
	textBridgeCreating   = "映射正在创建，请稍候。若创建已中断，请在别的终端运行 hv unmount %s"
	textBridgeSyncing    = "同步正在进行，请稍候。若同步已中断，请在别的终端运行 hv recover %s"
	textBridgeWaiting    = "↗ %s · 切换到此 Tab 自动连接，或按回车连接"
	textBridgeDetached   = "\n已脱离 · 回车重新连接 › "
	textBridgeHint       = "交互 · ~. 脱离 · ~? 菜单"
)
