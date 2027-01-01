# herdr-prefs

写给想在设备之间同步 Herdr 偏好的用户。它把字体、主题、快捷键等写到你指定的目录，或从目录逐项合并到本机，适合配合私有的个人配置仓库使用。不联网。支持 macOS 和 Linux，安装见[安装说明](install.md)。

## 使用

所有改动类命令默认只预览，加 `--apply` 才执行。

```sh
herdr-prefs export --to ~/my-config/common --theme my-theme --apply
herdr-prefs import --from ~/my-config/common --from ~/my-config/hosts/laptop
herdr-prefs import --from ~/my-config/common --from ~/my-config/hosts/laptop --apply
herdr-prefs rollback --apply
```

- `export` 写出本机当前的完整结果，不区分各项来自哪个目录。
- `import` 可以给出多个 `--from`，后面的覆盖前面的。
- 每一项都与上次导入的值比较。本机没有改过才更新。本机改过或删除过的项会列出来，整个导入不执行。确认以导入内容为准时加 `--replace`。
- `rollback` 撤销最近一次导入，可重复。导入后又改过的文件不会被撤销覆盖。撤销导出时加 `--to 目录`。
- 操作被强制中断后运行 `herdr-prefs recover`。
- 只改导入的项，`settings.json` 和 `keys.json` 的其余内容原样保留。配置文件是软链接时拒绝写入。

完整的目录示例见 [examples/personal-config](../examples/personal-config/)。面板由 [herdr-mods](herdr-mods.md) 安装，选择文件可放在同一个仓库。

## 哪些内容会同步

| 文件 | 同步 | 不同步 |
|---|---|---|
| `settings.json` | 缩放、字体、终端显示、主题名、颜色、外观、声音开关 | `core`、`wsl`、`worktrees`、布局选项、声音文件、更新、遥测，以及不认识的项 |
| `keys.json` | App 命令、面板命令、单个控制键 | 输入文本、启动程序、带本机 ID 的绑定 |
| `themes/` | 用 `--theme` 指定且只含颜色的主题 | 其他主题 |
| `layouts/` | 无 | 全部。布局可含图片、路径、面板参数和机器信息，请自行管理 |

其他文件一律不读取，包括机器列表、共享状态、会话、台账和凭据。未导出的项只显示名称，不显示内容。导入使用相同的规则，遇到不允许的内容时整个导入失败。

规则只能识别已知的形式。分享或提交前仍请检查导出内容。

备份在 `${XDG_STATE_HOME:-~/.local/state}/herdr-prefs/`，仅本人可读，不会自动清理。备份含有完整的旧配置，不要分享。
