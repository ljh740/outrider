package prefs

// 面向用户的文字。
const (
	textUsage = `herdr-prefs：导出和导入 Herdr App 的非敏感偏好

  herdr-prefs export --to 目录 [--theme 名称]... [--apply]    把本机偏好写到指定目录
  herdr-prefs import --from 目录... [--apply]                 把指定目录的偏好合并到本机
  herdr-prefs rollback [--to 目录] [--apply]                  撤销最近一次导入，--to 撤销对该目录的导出
  herdr-prefs recover [--to 目录] [--keep-current]            还原被中断的操作，可保留中断后又被修改的文件
  herdr-prefs version                                         版本信息，JSON 格式

改动类命令默认只预览，加 --apply 执行。
--theme 和 --from 可以重复，后面的目录覆盖前面的。
export 和 import 可以加 --replace，备份后替换有冲突的内容。
`
	textNeeds      = "缺少 %s"
	textEmpty      = "%s 的值不能为空"
	textNotJSON    = "%s 不是有效的 JSON：%v"
	textNotObject  = "%s 应为 JSON 对象"
	textSection    = "%s 的 %s 应为对象"
	textStructure  = "%s：%v，请先自行处理"
	textBadName    = "名称 %q 无效"
	textBadTheme   = "%s 含有颜色以外的内容或格式不符"
	textNoApp      = "找不到 App 目录 %s，请先启动一次 Herdr App 或设置 HERDR_APP_HOME"
	textOverlap    = "导出目录不能与 App 目录重叠"
	textNoFile     = "找不到 %s"
	textSkipped    = "以下内容与本机有关、可能敏感或无法识别，不会导出（不显示内容）："
	textTaken      = "以下文件已存在且内容不同，未执行任何操作：\n  %s\n确认可以替换时加 --replace，原文件会先备份"
	textNothing    = "没有需要改动的内容"
	textExport     = "导出偏好"
	textExported   = "已导出到 %s。提交或分享前请再检查一遍内容\n"
	textNoFolder   = "找不到目录 %s"
	textLayouts    = "%s/layouts 不会导入，请自行管理布局\n"
	textNoPrefs    = "%s 中没有可导入的偏好"
	textRejected   = "以下内容不能导入（不显示内容），未执行任何操作：\n  %s"
	textConflicts  = "以下项目在本机有不同的设置，未执行任何操作：\n  %s\n确认以导入内容为准时加 --replace，原文件会先备份，可用 herdr-prefs rollback 还原"
	textImport     = "导入偏好"
	textImported   = "已完成。用 herdr-prefs rollback 可撤销"
	textAssignment = "  %s = %s\n"
)
