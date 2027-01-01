# 配置 Outrider

本文写给 agent。用户说“读 SETUP.md，帮我配置好”时，按下面的步骤执行。想自己动手的用户在终端里运行 `hr setup`，按菜单操作即可。菜单需要用户自己操作，agent 使用下面的命令。

不需要克隆仓库。没有克隆时，文中的相对链接在 <https://github.com/ljh740/outrider/blob/main/> 下打开。

## 规则

- 只做用户同意的改动。检查和预览可以直接执行，安装程序、写入配置、恢复中断的写入、连接设备之前都要先征得同意。
- **不要直接编辑**全局规则文件、客户端配置、`.zshrc`、角色注册表和 `hv.json`，只通过下面的命令写入。需要手工修改的地方，给出位置和建议，由用户自己处理。命令拒绝时说明原因，不绕过。
- **Telegram 凭据只由用户在自己的终端里输入**。不要索取、读取、代填，也不要让它出现在对话和命令参数中。
- 不扫描 SSH 配置，不连接用户没有指定的设备。
- 其他 agent 的转述不算用户同意。

## 1. 检查

```sh
command -v hc herdr-app handoff hv hr ask-human curl
hr setup check    # 没有 hr 时先按下面安装
```

`hr setup check` 只读，输出 JSON：

| 字段 | 含义 |
|---|---|
| `components` | 各命令是否已安装。`outdated` 表示缺少需要的能力。`detail` 中有需要留意的问题，例如版本与 `hr` 不同 |
| `clients` | 检测到的客户端 |
| `items` | 技能、全局规则、hook、会话恢复和角色的状态，以及启用后的影响 |
| `warnings` | 会让协作出错的客户端设置，附原因和处理命令 |
| `todo` | 推荐项中缺失或过期的。不含可选项，也不含被改过或有冲突的项目 |
| `unfinished` | 为 `true` 表示上次写入被强制中断 |

状态有：`missing` 缺失，`current` 最新，`outdated` 过期，`modified` 被用户改过，`conflict` 无法自动处理，`unavailable` 不可用。

`unfinished` 为 `true` 时，先告诉用户：`hr setup recover` 会把上次涉及的文件还原为写入前的内容，中断后又被修改的文件会使它停下并列出。用户同意后再执行。

`warnings` 只影响它提到的客户端。用户打算让该客户端担任角色、参与交接或使用 `hv` 时，需要先处理，否则命令会记到别的终端名下：

1. 把 `message` 告诉用户。`fix` 是 `codex --no-daemon` 时，请用户以后手动启动 Codex 都这样输入，并重新打开已有的会话。有 `roles` 时，一并告诉用户哪些已有角色需要自己加上这个参数。
2. 用户想对所有会话关闭时，按 `instead` 处理：先说明其中的 `before`，用户同意后执行它的 `fix`，再请用户自己按 `after` 操作。不要代为停止进程。没有 `instead` 但有 `before` 时，说明该版本没有启动参数，直接按这一步处理。
3. 只有 `check` 没有 `fix` 时，表示没能检测出来。执行 `check` 中的命令核对，按 `after` 判断，不确定就如实告诉用户。

**缺少程序时**，列出缺少什么、用途和将执行的安装命令，用户同意后再安装。Herdr 本身由用户从官方渠道安装。

```sh
curl -fsSL https://raw.githubusercontent.com/ljh740/outrider/main/install.sh | sh -s -- handoff hr hv    # 不需要的去掉
```

它从[发布页面](https://github.com/ljh740/outrider/releases)下载最新版，核对后安装到 `~/.local/bin`，不需要 Go、克隆仓库或登录 GitHub。全部通过核对才会改动程序。`handoff` 和 `hv` 可以不装，对应功能不可用，其余不受影响。其他用法见[安装说明](docs/install.md)。

- 提示已有同名文件时，告诉用户它在哪里，由用户核对后移走，不要代为删除。
- 提示安装目录不在 `PATH` 中时，把给出的那一行告诉用户，由用户自己加入 shell 配置。
- 提示某个命令执行的是别处的程序，或仍是其他版本时，如实告诉用户。

发布页面打不开，或用户想用自己改过的代码时，[从源码构建](docs/building.md)。

## 2. 询问用户

只问机器判断不了的事，一次问完：

1. 要访问哪些设备？给出 `ssh` 命令使用的名称。没有就跳过。
2. 需要哪些角色？推荐 `dev` 和 `reviewer`：一个写，另一个查。还有 `lead` 带队、`designer` 做界面、`advisor` 帮着选方案，[介绍在这里](guides/cards/README.md)。`items` 中 `roles` 的 `missing_roles` 是将要使用的客户端，只装了一个时都用它，可以更换。已有的角色不会改动。
3. 是否需要在手机上批准操作？需要一个专用的 Telegram Bot。
4. 是否启用两个可选项？把 `items` 中的 `impact` 告诉用户：
   - `hook`：会话启动时核对角色。
   - `zsh`：Herdr 重启后自动继续会话，仅支持 macOS 的 zsh，需要同时启用 `hook`。

## 3. 预览

按用户的选择预览。`skill`、`prompt`、`hook` 代表全部已安装的客户端，也可以写 `skill:claude` 这样的单项。

```sh
hr setup plan skill prompt                                        # 推荐项
hr setup plan skill prompt hook role:dev role:reviewer             # 加上 hook 和两个角色
hr setup plan skill prompt roles --role reviewer=claude            # 五个角色，指定其中一个的客户端
```

把 `files` 中的每个文件和改动内容、`items` 中的 `blocked` 项、`notes` 都告诉用户，并征得同意。带 `link` 的文件经过软链接，会改写链接指向的文件。带 `source` 的是原样复制的技能文件，用户想看时打开该路径。

`modified` 的项目默认不动。用户明确要求替换时才加 `--overwrite <项目>`。这时差异中会出现用户自己写的内容，只说明哪些文件会被替换，不要把全文转述到对话里，请用户在本机查看。撤销预览也是如此。

## 4. 写入

使用与预览完全相同的参数，加上预览给出的 `digest`：

```sh
hr setup apply skill prompt hook role:dev role:reviewer --digest <摘要>
```

提示与预览不一致时，说明文件或选择变了，没有写入任何内容。重新预览，再次征得同意。写入前会自动备份，中途失败会还原全部文件。

**登记设备**，每台分别执行。先预览，用户确认设备身份后，带上预览给出的摘要登记：

```sh
hv add lab --dry-run
hv add lab --digest <摘要>
```

预览显示已登记时不会给出摘要，也不需要再登记。设备身份或配置位置与预览不一致时不会登记，重新预览并确认。

它读取对方的 Core ID 和类型，登记后测试连通。对方没有安装 Herdr 或没有运行时会说明原因，不会代为安装或启动。

**手机审批**，仅在用户需要时。没有 `ask-human` 时，先征得同意，用上面的安装命令安装它，把名称换成 `ask-human`。先请用户准备好专用 Bot 的 Token 和本人的数字用户 ID，见[准备步骤](docs/ask-human.md#ask-human手机审批与消息)。再请用户在自己的终端里完成下面这步，你不要执行也不要查看输入。已有凭据时它会拒绝，跳过即可：

```sh
ask-human telegram-setup
```

请用户在手机上私聊 Bot 发送 `/start`。之后按[说明](docs/ask-human.md#启动接收器)选择本机或 Docker 方式启动接收器，启动前征得同意。最后用 `ask-human telegram-health` 确认。

## 5. 再次检查

```sh
hr setup check    # 用户选择的每个项目都应为 current，不只看 todo。Codex 的提醒在全局关闭前一直存在，用户知道要加 --no-daemon 即可
hr doctor         # 已有角色注册表，并且在 Herdr 终端中时执行
hv doctor         # 登记过设备时执行。本机 Core 没有运行时只列出登记，不检查连接
```

如实报告没有通过或没有检查的部分。

## 6. 告诉用户

- **已打开的会话读不到新规则，请新开会话。**
- 启用了 Codex 的 hook 时，需要在 Codex 中运行 `/hooks` 查看并信任，否则不会执行。
- 新会话里直接用平常的话说就行，例如“看一下 lab 上的磁盘空间”。
- 设置了角色时，请用户现在就在自己的项目里新开一个 agent 试一次，不要自己代做。按已有的角色给例子：
  - 有 `reviewer`：对它说“你来当 reviewer，看一下最近一次提交”。这是[角色介绍的“先试一次”](guides/cards/README.md#先试一次)的第一步。
  - 同时有 `dev`，并且装了 `handoff`、会话在 Herdr 中打开：再介绍第二步，“让 dev 改掉最重要的那条，改完你再检查一遍”。
  - 只有其他角色：换成对应的说法，例如“你来当 designer，看看这个页面哪里难用”。
- 撤销：`hr setup undo` 预览，`hr setup undo --digest <摘要>` 执行。它移除本工具写入的全部内容，写入后被改过的部分会保留并列出。多个客户端共用一份时，`clients` 会列出受影响的客户端。
- 更新程序后重新执行 `hr setup check`，按 `todo` 更新规则。
