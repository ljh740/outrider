# personal-spaces

App 自带 Space 侧栏的增强版，与原面板并存，不替换它。

**需要**：`hc`、`git`，以及 Herdr App 自带的 `workspace-chrome` 图标和 `menu`、`machine-add` 面板。

**会做什么**：

- 运行 `git` 读取分支和提交差距，运行 `hc machine ls` 读取机器状态，监视本机仓库的 Git 目录。
- 把 worktree 对应的 Space 移到主仓库下方，并写入 Space 颜色。
- 机器被重建后，只在点击 Connect 时运行 `hc machine rm` 和 `hc machine add`。删除前重新读取列表，连接已变化或被同名连接替换时停止。

**来源与许可**：修改自 [herdr-app](https://github.com/herdrdev/herdr-app) v0.1.21 的 `defaults/mods/spaces`，Apache License 2.0，全文见 `LICENSE`。上游该版本没有 NOTICE 文件。`hv-return.js` 为 outrider contributors 编写，MIT，见 `LICENSE-outrider`。

**相对上游的修改**：

- 隐藏由 `hv` 映射回本机的重复 Space（`hv-return.js`）。只影响显示，不断开连接。
- 重新连接前核对连接没有变化。
- 检查模式下不运行命令、不启动定时器、不写数据、不移动 Space。
