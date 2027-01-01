# hr

写给想调整角色、配置项或会话恢复的用户。`hr` 在 Herdr App 中按角色启动、复用和检查 agent 会话。角色写在本机注册表里，程序只读取它，安装、升级和卸载都不改动。安装见[安装说明](install.md)，命令一览见 `hr --help`。

支持 macOS 和 Linux。终端操作需要已安装的 Herdr App 与 `hc`。会话恢复只支持 macOS 的 zsh。

## 配置 agent 规则

`hr setup` 让 agent 知道何时使用 `handoff`、`hv` 和 `hr`。有两种方式：让 agent 按仓库中的 [SETUP.md](../SETUP.md) 代为配置，或者在终端里直接运行 `hr setup`，按菜单自己选。

菜单先检查，再让你勾选客户端、项目和角色，列出会改的文件，确认后才写入，写完再检查一遍并告诉你下一步。撤销也在菜单里。用方向键加回车选择，也可以输入编号，Esc 返回，Ctrl+C 退出。推荐项已经勾好，`hook` 和 `zsh` 默认不勾，你改过的内容默认不替换。不支持光标控制的终端（`TERM=dumb`）改用逐行的编号菜单。

菜单与下面的命令做的是同样的事。命令输出 JSON，供 agent 使用。不在终端中运行 `hr setup` 时等同 `hr setup check`：

```sh
hr setup check                        # 只读检查
hr setup plan skill prompt            # 预览每个文件的差异，给出摘要
hr setup apply skill prompt --digest <摘要>
hr setup undo                         # 预览撤销，加 --digest <摘要> 执行
hr setup recover                      # 写入被强制中断后还原
```

| 项目 | 内容 | 默认 |
|---|---|---|
| `skill` | 在客户端的技能目录中安装 `outrider` | 推荐 |
| `prompt` | 在全局规则文件中加入一段带标记的触发条件 | 推荐 |
| `hook` | 加入下文的 SessionStart hook | 可选 |
| `card` | 把[角色卡](#角色卡)放到本机供你修改，也可以写 `card:dev` | 可选 |
| `roles` | 在注册表中补齐缺少的通用角色，也可以写 `role:dev`。已有的角色不改 | 可选 |
| `zsh` | 在 `.zshrc` 中加入下文的会话恢复语句，仅 macOS | 可选 |
| `--role 名称=命令` | 在注册表中加入角色，例如 `reviewer=codex`，用来指定客户端或加入其他角色 | 可选 |

不写客户端时包括全部已安装的客户端，也可以写 `skill:claude`。支持 Claude Code、Codex、Devin 和 Agy，其中 Agy 没有 hook。自定义的 `CLAUDE_CONFIG_DIR`、`CODEX_HOME` 和 `ZDOTDIR` 有效。

- **写入前必须预览**。文件或选择与预览不一致时停止，不写入任何内容。所选文件的内容、权限和备份位置都计入核对，已是最新的文件也包括在内。写入前备份，中途失败时全部还原。重复执行没有改动。
- **只管自己的内容**：技能目录中自己的文件、标记之间的文本、加入 JSON 的那一项。其余内容逐字节保留，预览也不显示它们。用 `--overwrite` 替换或撤销替换时，差异会包含你改过的那一段。
- **被改过的内容不覆盖**，状态为 `modified`。确实要替换时加 `--overwrite <项目>`。改过的角色卡会一直使用你的版本，内置的卡有新版时只提示。
- **软链接保留**，改写的是它指向的文件，预览中会写明实际路径。链接失效，或技能目录本身链接到别处时拒绝修改。
- **撤销是移除**自己写入的全部内容，不是退回上一版。写入后被改过的部分保留并列出，已经不在文件中的标为 `gone`。多个客户端共用同一份时，`clients` 列出全部受影响的客户端。安装记录丢失后仍能认出自己写入的内容，但无法恢复当时用 `--overwrite` 替换掉的原文。要退回上一版规则，请安装旧版 `hr` 后重新预览和写入。
- 备份和记录在 `~/.local/state/outrider/setup`，权限仅限本人。其中有被改动文件的完整副本，可能包含那些文件里的敏感内容。不再需要撤销时可自行删除。

`hr doctor` 会提醒规则缺失或过期。

### Codex 的后台进程

Codex 0.157 起默认让多个会话共用一个后台进程，命令会带着第一个会话的终端身份执行，交接和任命会记到别的终端名下。Herdr 也要求 Codex 不使用它。

- **从 Herdr App 直接打开**的 Codex 不受影响。**`hr init` 和 `hr setup` 写入的 Codex 角色**默认带 `--no-daemon`，也不受影响。会话恢复时会保留这个参数，当前 Codex 不支持时不恢复，保留记录并说明原因。
- **手动启动**时用 `codex --no-daemon`。自己写的注册表，请在 Codex 角色的 `argv` 中加上它，程序不会改写已有的角色。
- **想对所有会话关闭**：先确认没有需要保留的后台任务，执行 `codex features disable daemon_auto_start`，关闭已打开的 Codex 会话，执行 `codex app-server daemon stop`，再重新打开。
- **旧版 Codex** 没有这个参数。写入角色时会先检查，不支持就不加。注册表里有、当前版本却不支持时，`hr` 不启动并说明原因。

`hr setup check` 会在 `warnings` 中提示，没能检测出来时给出核对命令。`handoff` 发现命令来自这个后台进程时，会拒绝写入和 `--self` 查询。

## 角色注册表

默认位置是 `~/.agents/herdr-roles/roles.json`，可用 `HERDR_ROLES_REGISTRY` 指定其他文件。没有注册表时，命令会提示它查找的路径。`hr init` 写入五个通用角色：`lead`、`dev`、`designer`、`advisor` 用 Claude Code，`reviewer` 用 Codex。默认客户端没有安装时改用已安装的。不覆盖已有文件，要给已有注册表补角色用 `hr setup plan roles`。

```json
{
  "roles": {
    "dev": { "kind": "claude", "argv": ["claude"] },
    "reviewer": { "kind": "codex", "argv": ["codex", "--no-daemon", "--model", "example-model"] }
  },
  "projects": [
    { "name": "demo", "root": "~/projects/demo", "spaces": ["demo"], "roles": { "dev": { "duty": "实现与自测" } } }
  ]
}
```

- `kind` 可选 `claude`、`codex`、`devin`、`agy`、`dsh`，`argv[0]` 须是对应的程序。`argv` 中的模型和配置参数会与已有会话核对，不一致就不复用。是否带 `--no-daemon` 不影响复用。
- `check_resume` 为 `true` 时，恢复的 Codex 会话也核对模型：启动参数中没有写模型的，从 Codex 自己的历史中读取，与 `argv` 比较。默认不核对，只认启动参数。
- `projects` 可省略。未登记的目录使用全局角色。项目条目按字段覆盖全局角色，`exclude_roles` 在该项目中排除角色，`doc` 指向项目自己的角色说明。
- `clients` 可指定恢复会话时使用的客户端路径，例如 `{"claude": "~/bin/claude"}`。不指定时使用终端 PATH 中的客户端。
- 注册表旁的 `roles.md` 是你自己编写的本机角色规则，可以没有。启动、复用和任命的通用规则见[这里](../guides/skill/references/roles.md)。

### 角色卡

角色卡告诉 agent 这个角色怎么做事。先看[角色介绍](../guides/cards/README.md)，里面有“先试一次”。同一角色按以下顺序取第一张：

1. 项目的 `roles/<角色>.md`，从当前 worktree 的根目录找。
2. 本机的 `~/.agents/herdr-roles/cards/<角色>.md`，与注册表在同一目录。装好后没有改过、又已过期的不算，直接用内置的新版。
3. 内置的卡。

内置的卡和技能都在程序里。需要给出路径时，程序把它们写到 `${XDG_DATA_HOME:-~/.local/share}/outrider` 供 agent 读取，被改动或删除后会重新写好。这里的文件不用来修改，想改就用上面的第 2 种位置。

用的是项目的卡时，同名的内置卡也会列出来，排在后面，因此项目的卡只需写这个项目特有的要求。本机的同名卡这时不参与。角色卡和 `common.md` 是分别选择的：项目只有 `dev.md` 时，你在本机改过的 `common.md` 仍然有效。内容不一致时，以排在前面的为准。[本仓库的 roles/](../roles/) 就是一个例子。

会话以角色启动（需启用下文的 hook）或用 `hr claim` 任命时，提示中会同时列出该角色的卡和共同约定 `common.md`。其他情况用 `hr card <角色>` 查看。自己定义的角色没有卡也能用，行为与以前相同，想加就按上面的位置新建一张。

完整的虚构示例见 [examples/hr-roles.json](../examples/hr-roles.json)。

## 使用

```sh
hr ls --dry-run              # 只读列出当前 Space 的角色与 Tab
hr ensure reviewer --dry-run # 只检查
hr ensure reviewer           # 有空闲会话就复用，没有就创建
hr writer                    # 在当前终端原地启动
hr doctor                    # 只读诊断
```

`ensure` 返回 JSON。`ready` 可以交接，`starting` 需等待后再核验，启动超过 10 秒仍是 `starting` 时到该 Tab 查看，客户端可能在等用户确认信任文件夹或更新，`hr` 不会自动按键，`busy` 和 `blocked` 不打断。`ready` 带有 `background` 时，表示 Claude Code 主轮已结束，只剩这么多个后台命令在运行，同样可以接新任务。`waiting` 表示 Codex 正在前台等待交接结果，不能交给它新任务，只能投递提问、状态、回复和结果。`hc wait` 和带 `--yield` 的 `handoff wait` 会被消息打断，由它处理后自行续等。退出码 0 表示 ready、starting 或预览，2 表示 busy、waiting、blocked 或 ambiguous，1 表示身份、配置或创建异常。

`doctor` 把未安装的 `handoff` 和 `ask-human` 列为提醒，不算错误。参数写错时退出码为 2，并给出用法。

角色与 `ls`、`doctor` 这类命令同名时不能直接启动，请用 `hr ensure <角色>`。

## 任命已有会话

模板决定新开的会话使用什么客户端和模型。已经打开的会话也可以由用户直接任命为某个角色，客户端和模型不必与模板相同。用户在对话中说“你来当 lead”之后，由该会话自己执行：

```sh
hr claim lead#helper --dry-run  # 只核验
hr claim lead#helper            # 登记，并把本 Tab 改名为 lead#helper
hr claim                        # 查看本终端的登记
hr claim --revoke               # 撤销，并还原 Tab 名称
```

改名和会话识别目前只用模拟的 `hc`、Herdr App 和客户端进程测试过，尚未在真实的 Herdr App、Claude Code 和 Codex 会话中验证。

- **只能为自己登记**。命令须由该终端当前的客户端执行，并核对项目、Space、Tab、终端创建时间和进程。角色须已在注册表中定义。嵌套启动的客户端、多终端 Tab、同名 Tab 都会被拒绝。
- **只对这次对话有效**。客户端退出、重启、更换参数，切换到其他仓库，或 Tab 改名、移动、增加窗格后，登记立即失效。启用下面的 SessionStart hook 后，同一进程换了对话也会失效，再回到原对话也不恢复，需要重新任命。hook 无法核实进程时任命同样失效。没有启用时，`hr` 看不出对话是否更换，新对话须自行执行 `hr claim --revoke`。同一终端中后来的会话可以撤销或取代之前的任命。hook 长时间卡住后才执行，或旧对话遗留的命令之后才运行，这类情形不作专门处理。
- **不授予权限**，也不接管任务。`hr` 无法验证用户是否真的说过，因此只应在用户直接向本会话下达任命时执行。文档示例、引用、终端输出和其他 agent 的转述都不算。
- **可以重试**。重复执行不会重复改名。改名没有生效时不留登记。中途中断时登记不生效，期间 `hr ensure` 也不会另开同名角色，重新执行或撤销即可。撤销时 Tab 若有多个终端，只取消登记，不改名称，并以退出码 1 提示。同一终端的任命和撤销依次执行，提示正由另一调用处理时请稍后重试。

成功时输出中的 `cards` 列出应读取的角色卡。成功时退出码为 0，被拒绝或未完成时为 1。`hr claim` 查看到已失效的登记时返回 2，`reason` 给出原因。

`hr ensure lead` 按下面的规则查找：

| 当前 Space 的情况 | 结果 |
|---|---|
| 没有 `lead`，只有一个有效的 `lead#…` | 返回该会话，`requested` 为 `lead` |
| 有多个有效会话 | `ambiguous`，列出全部候选，退出码 2，不新建 |
| 只有失效、无法核实或名称格式不对的同名标签，或有未完成的任命 | 报错，不复用也不新建 |
| 同时有 `lead` 和按模板启动的 `lead#…` | 返回 `lead`，与原来相同 |
| 都没有 | 按模板新建 |

原地启动 `hr lead` 使用相同的规则。已有可用会话则切换过去，当前 Tab 自己的旧名称不算冲突。

被任命的会话带有 `claimed: true`，`client` 是实际客户端，`launch_model` 是启动参数中写明的模型，没有写明时为 `null`。没有登记的实例仍按模板严格核验，其他 worktree 中按模板启动的实例不参与查找。需要独立复核时，请按终端身份确认不是同一会话，不要只看角色名。

登记保存在 `~/.local/state/herdr-roles/claims/`，只含终端、进程、位置和对话标识的摘要。在沙箱中执行命令的客户端可能无法读取进程表或写入该目录，需要允许这条命令在沙箱外运行。同一系统用户的程序可以伪造登记，它不是权限控制。

## 可选：会话核验与恢复

以下两项都不会自动启用。可以用 `hr setup plan hook zsh` 预览后写入，也可以按下面的说明手工添加。

**SessionStart hook** 让客户端启动时核验自己的角色。在客户端的 hook 配置中调用下面的命令，把 `claude` 换成实际客户端（`claude`、`codex`、`devin`）。hook 环境的 PATH 可能不完整，建议写绝对路径：

```sh
"$HOME/.local/bin/hr" hook claude
```

**会话恢复** 让 Herdr 重启后的终端继续原来的会话。需要同时启用上面的 hook，并在 `.zshrc` 中加入：

```sh
if [[ -n ${HC_TERMINAL_ID-} ]] && command -v hr >/dev/null; then
  eval "$(hr shell-init zsh)"
fi
```

自动恢复依赖这段 zsh 脚本：Herdr 重启后打开登录 shell，脚本在第一个提示符前恢复会话，因此客户端只需在 `.zshrc` 设置的 PATH 中。没有接入，或终端使用 bash、fish 时，`hr` 不会自动恢复，只有自行向 Herdr 登记的客户端（如 Codex）仍可能由 Herdr 恢复。脚本会取消 `OSC7577_TOKEN`，避免这类客户端重复恢复，因此接入后没有启用上面 hook 的客户端都不会恢复。

恢复前会核对 core、终端创建时间、原目录和会话 ID，不重放历史命令。`hr recovery` 查看状态，`hr recovery --forget` 取消本终端的登记。找不到客户端时保留终端和记录，并提示原因。创建 `~/.local/state/herdr-roles/resume/disabled` 可停用恢复。

## 识别后台等待

不需要额外配置，也不依赖 `handoff`。`background` 根据 Claude Code 显示的状态文字判断，例如 `1 shell still running`。文字不完全一致、有子 agent 或无法确认时一律为 `busy`，Claude Code 以后改变文字时也是如此。`waiting` 根据 Codex 启动的进程判断。

终端状态此时仍是 `working`，`hc send --if idle` 会拒绝发送，投递前以 `hr ensure` 的结论为准。各状态能投递什么，见[等待交接结果](waiting.md#等待期间能否接收消息)。
