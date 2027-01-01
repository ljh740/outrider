# recent-agents

按“完成、等待处理、其他”的顺序列出 agent，可搜索并跳转。

**需要**：`hc`。要看到对话时间，本机和远端机器都需要 `herdr-mods`。缺少时只是看不到那台机器的对话时间，其余功能不受影响。

**会做什么**：

- 在每台已连接的机器上运行 `herdr-mods activity`，由它运行 `hc get`。在没有 `/proc` 的系统上还会运行 `lsof`，定位进程打开的会话文件。
- 从尾部读取 Claude Code 和 Codex 的本机会话文件，**只返回最后活动时间，不返回对话内容**。
- 把时间缓存在本面板的 `localStorage`。

**许可**：MIT，见 `LICENSE`。
