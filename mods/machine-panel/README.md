# machine-panel

勾选或取消勾选已知的 SSH 机器连接。

**需要**：`hc`。

**会做什么**：

- 每 3 秒运行 `hc machine ls`。
- 只在点击时运行 `hc machine add` 或 `hc machine rm`。断开连接不影响远端终端和任务。
- 把见过的机器名、SSH 目标和会话名写入 App 的共享状态 `machine-panel.targets`，用于重新连接。
- 读取可选的 `<App 目录>/machine-panel.json` 作为初始列表。它是你的本机文件，不随本包分发，卸载时也不删除。

临时连接不显示。通过 `--via` 建立的连接只显示、不能切换，因为无法还原原命令。

**许可**：MIT，见 `LICENSE`。
