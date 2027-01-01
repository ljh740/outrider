# agent 规则

推荐让 agent 按 [SETUP.md](../SETUP.md) 配置，或自己运行 `hr setup`。它会安装 `outrider` 技能，并在全局规则中加入一段触发条件。安装程序本身不会改动任何规则文件。

| 文件 | 用途 | 与技能的关系 |
|---|---|---|
| [`herdr-handoff.md`](herdr-handoff.md) | 用 `handoff` 记录交接 | 技能中的 `references/handoff.md` 与它相同 |
| [`ask-human-rule.md`](ask-human-rule.md) | 用 `ask-human` 请求批准 | 技能中的 `references/approval.md` 与它相同 |

这两个文件是唯一的修改入口，副本须同步更新，由测试保证一致。技能的其余内容在 [`guides/skill`](../guides/skill/SKILL.md)，它和角色卡一起编入 `hr`。

## 手工安装

不使用 `hr` 时，可以自行把 `herdr-handoff.md` 或 `ask-human-rule.md` 放进 agent 的规则文件，更新后需要手工同步。更新 `ask-human-rule.md` 时：

1. 备份目标文件：`~/.codex/AGENTS.md`、`~/.claude/CLAUDE.md`、`~/.gemini/GEMINI.md`。
2. 核对每个文件各有且仅有一对 `user:ask-human:start` 和 `user:ask-human:end` 标记。缺少、重复或顺序不对时停下，先处理好。
3. 审阅差异后只替换标记之间的内容，保留其余内容。
4. 逐一与源文件比对。再做一次应没有差异。

## 修改规则时

`ask-human` 的 MCP 初始化说明和审批工具描述须保留相同的授权边界，用 `go test ./internal/askhuman -run TestApprovalPolicy` 检查。MCP 客户端重新连接后才会读到新说明。

规则只指导 agent 如何调用命令，不授予任何权限。
