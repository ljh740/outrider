# personal-agents

App 自带 agent 列表的增强版，与原面板并存，不替换它。

**需要**：Herdr App 自带的 `workspace-chrome` 图标。

**会做什么**：写入 App 的 agent 导航顺序、置顶标记和排序方式，把状态变化时间存在本面板的 `localStorage`。不运行外部程序。

**可绑定的命令**：`personal-agents.select-1` 到 `select-9`，`personal-agents.latest-done`。需自行加入 `keys.json`，面板显示时才生效。

**来源与许可**：修改自 [herdr-app](https://github.com/herdrdev/herdr-app) v0.1.16 的 `defaults/mods/agents`，Apache License 2.0，全文见 `LICENSE`。上游该版本没有 NOTICE 文件。`hv-return.js` 为 outrider contributors 编写，MIT，见 `LICENSE-outrider`。

**相对上游的修改**：

- 增加按编号选择和跳到最近完成的命令。
- 隐藏由 `hv` 从另一台机器映射回来的重复 agent（`hv-return.js`）。
- 排序菜单指向本面板。
- 检查模式下不运行命令、不启动定时器、不写数据。
