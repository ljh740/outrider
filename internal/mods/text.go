package mods

// 面向用户的文字。
const (
	textUsage = `herdr-mods：安装、更新和移除 Herdr App 面板

  herdr-mods status [--json]                 列出面板、所需权限和安装状态
  herdr-mods install 面板... [--apply]       安装或更新面板
  herdr-mods uninstall 面板... [--apply]     移除已安装的面板
  herdr-mods rollback [--apply]              撤销最近一次安装或移除
  herdr-mods recover [--keep-current]        还原被中断的操作，可保留中断后又被修改的文件
  herdr-mods check 面板...                   用 herdr-app 检查面板的临时副本
  herdr-mods selection                       输出已安装面板的选择文件
  herdr-mods activity 终端...                输出本机终端中 agent 最后一次对话的时间，供面板使用
  herdr-mods version                         版本信息，JSON 格式

改动类命令默认只预览，加 --apply 执行。
面板可以写名称，也可以用 --all 表示全部，或用 --selection 文件 读取选择文件。
install 和 uninstall 可以加 --replace，备份后替换有冲突的文件。
`
	textNoCatalog   = "程序不完整，面板清单有误：%v"
	textNotJSON     = "%s 不是有效的 JSON：%v"
	textSelection   = `%s 的格式应为 {"schema": 1, "panels": ["名称"]}`
	textOneWay      = "请指定面板名称、--all 或 --selection 文件中的一种"
	textUnknown     = "没有这些面板：%s。可用：%s"
	textNoneLeft    = "没有这些面板：%s。没有已安装的面板"
	textConflicts   = "以下文件不是由本工具安装，或安装后被修改过，未执行任何操作：\n  %s\n%s"
	textTakeOver    = "确认可以替换时加 --replace，由本工具接管这些文件，原内容会先备份，可用 herdr-mods rollback 还原"
	textDropAnyway  = "确认可以删除时加 --replace，文件会先备份，可用 herdr-mods rollback 还原"
	textNoApp       = "找不到 App 目录 %s，请先启动一次 Herdr App 或设置 HERDR_APP_HOME"
	textNothing     = "没有需要改动的内容"
	textAccess      = "%s：%s\n"
	textAdopt       = "  接管  %s（内容相同，移除面板时会一并删除）\n"
	textInstall     = "安装 "
	textUninstall   = "移除 "
	textDone        = "已完成。用 herdr-mods rollback 可撤销"
	textRest        = "%s：%s（%s）\n"
	textRestApp     = "仅剩 App 生成的文件，可自行删除"
	textRestOther   = "含有不属于本工具的文件，已保留"
	textNoProgram   = "找不到 herdr-app"
	textCheckSlow   = "60 秒内没有完成"
	textPassed      = "通过  %s\n"
	textFailed      = "失败  %s\n  %s\n"
	textAppHome     = "App 目录：%s\n"
	textPending     = "上次操作没有完成，请运行 herdr-mods recover"
	textPanel       = "\n%s  %s\n"
	textPanelAbout  = "  %s，%s\n"
	textPanelGone   = "  这个版本不再包含它"
	textPanelAccess = "  - %s\n"
	textPanelEdited = "  已修改或缺失：%s\n"

	textNoTerminals = "请给出终端地址，例如 t1"
	textTerminal    = "%q 不是本机终端的地址"
	textNoPID       = "终端中没有正在运行的程序"
	textNoRecord    = "未找到该进程的对话记录"
	textHCFailed    = "hc get 没有成功：%s"
	textHCOutput    = "hc 的输出无法识别"
	textLsofFailed  = "无法查看进程打开的文件：%v"
)

var textStates = map[string]string{
	stateAvailable: "未安装", stateUnmanaged: "已有同名面板，未受管", stateInstalled: "已安装", stateOutdated: "可更新", stateModified: "安装后被修改",
}
