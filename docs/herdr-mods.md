# herdr-mods

写给想安装 Herdr App 面板的用户。`herdr-mods` 安装、更新和移除下面的面板。支持 macOS 和 Linux，需要已启动过一次的 Herdr App，运行时不联网。安装命令见[安装说明](install.md)。

| 面板 | 用途 | 许可 |
|---|---|---|
| `handoff` | 只读查看交接台账、消息和审批，需要 `handoff` | MIT |
| `machine-panel` | 勾选或取消 SSH 机器连接 | MIT |
| `recent-agents` | 按状态和最近活动查找 agent。要看到其他机器上的对话时间，那台机器也要装 `herdr-mods` | MIT |
| `personal-agents` | agent 列表增强版：编号选择、隐藏 `hv` 映射的重复项 | Apache-2.0 和 MIT |
| `personal-spaces` | Space 侧栏增强版：隐藏 `hv` 映射的重复项 | Apache-2.0 和 MIT |

每个面板的权限、来源和修改说明见 [`mods/`](../mods/) 中各自的 `README.md`。后两个修改自 Herdr App 自带面板，使用不同的名称，与原面板并存。

## 安装面板

```sh
herdr-mods status                          # 列出面板、所需权限和状态
herdr-mods check --all                     # 可选：用 herdr-app 检查临时副本
herdr-mods install handoff recent-agents   # 预览
herdr-mods install handoff recent-agents --apply
```

也可以用 `--all`，或用 `--selection 文件` 读取选择文件。`herdr-mods selection` 输出当前选择，格式为 `{"schema": 1, "panels": ["handoff"]}`。

面板写入 `~/.config/herdr-app/mods/`，设置了 `HERDR_APP_HOME` 时写入该目录下的 `mods/`。运行中的 App 会立即加载。面板不会自动出现在界面上：`handoff`、`machine-panel` 和 `recent-agents` 用 `herdr-app do mod.open '{"name":"handoff"}'` 打开，或绑定 `mod.open:handoff` 快捷键。`personal-agents` 和 `personal-spaces` 需放进你自己的布局。

## 更新面板

更新 `herdr-mods` 后，面板不会自动更新。先导出已安装的名单，预览：

```sh
panels=$(mktemp) && herdr-mods selection > "$panels" && herdr-mods install --selection "$panels"
```

核对后，在同一个终端中执行：

```sh
herdr-mods install --selection "$panels" --apply
```

## 撤销和移除

撤销最近一次安装或移除，可重复：

```sh
herdr-mods rollback --apply
```

移除指定的面板：

```sh
herdr-mods uninstall handoff --apply
```

- 只写入和删除登记过的文件。目标文件来自别处（即使内容相同），或安装后被你改过时，整个操作失败，所有文件保持原状。
- 加 `--replace` 会先备份再替换。以前手动安装过同名面板时，用它接管，`rollback` 可还原。
- 安装记录只对当时的 App 目录有效。整个目录换成另一个（例如换电脑后恢复的）之后，不会按旧记录移除或撤销，里面的面板算作手动安装的，用 `install --replace` 重新接管。旧记录另存，不会删除。
- 面板目录或文件是软链接时始终拒绝，请先自行处理。
- 操作被强制中断后，运行 `herdr-mods recover` 还原。中断后又被改过的文件会列出来，不会被删除或覆盖，核对后可加 `--keep-current` 保留它们并还原其余文件。是否改过按内容判断。中断时没写完或之后被改过的 `.tmp` 临时文件也会保留并列出，核对后可自行删除。
- App 自己生成的文件和你添加的文件会保留并列出。
- 删除 `herdr-mods` 之前，先用 `herdr-mods uninstall --all --apply` 移除面板。

安装记录和备份在 `${XDG_STATE_HOME:-~/.local/state}/herdr-mods/`，仅本人可读，不会自动清理。

## 许可

命令和自有面板为 [MIT](../LICENSE)。`personal-agents` 和 `personal-spaces` 修改自 Herdr App，采用 [Apache-2.0](../mods/personal-agents/LICENSE)。对话时间的判定沿用 herdr-agent-recency，[MIT](../internal/mods/LICENSE-herdr-agent-recency)。
