# 安装

写给想自己安装、升级、回退或卸载的用户。也可以让 agent 代劳：对它说“读 https://raw.githubusercontent.com/ljh740/outrider/main/SETUP.md 帮我配置好”。

需要 macOS 或 Linux，以及已安装的 Herdr App。不需要 Go，也不需要登录 GitHub。

## 安装

```sh
curl -fsSL https://raw.githubusercontent.com/ljh740/outrider/main/install.sh | sh
hr setup
```

1. 第一行下载最新版的全部命令，核对后安装到 `~/.local/bin`。任何一个没有通过核对，都不会改动已有的程序。替换到一半失败时会还原。被强制结束（`kill -9`）或断电时，可能有的是新版、有的是旧版，重新执行即可。
2. `hr setup` 打开菜单，配置角色和 agent 规则。写入前会先给你看改动。
3. 新开一个 agent 会话，已打开的会话读不到新规则。

手动启动 Codex 时请用 `codex --no-daemon`，否则交接可能记到别的标签名下，[原因在这里](hr.md#codex-的后台进程)。

安装脚本会停下或提醒的几种情况：

- 安装目录中已有同名文件，又不是本项目的程序，就停下，不改动任何程序。核对并移走它，或换一个目录。
- 安装目录不在 `PATH` 中，会给出要加入 shell 配置的那一行，由你自己添加。
- 直接输入命令时执行的是别处的同名程序，会告诉你它在哪里。

## 只装其中几个

在命令后面写上名称。装到其他目录用 `--dir`：

```sh
curl -fsSL https://raw.githubusercontent.com/ljh740/outrider/main/install.sh | sh -s -- hr handoff
curl -fsSL https://raw.githubusercontent.com/ljh740/outrider/main/install.sh | sh -s -- --dir /path/to/bin hv
```

| 命令 | 用途 | 需要 |
|---|---|---|
| [`handoff`](handoff.md) | 交接记录 | 无 |
| [`ask-human`](ask-human.md) | 手机审批和 agent 消息 | 专用的 Telegram Bot |
| [`hr`](hr.md) | 角色和配置 | 无。交接要用到 `handoff` |
| [`hv`](hv.md) | 访问其他设备 | 无。访问用 `hv add` 登记的设备时要用到 `hc` |
| [`herdr-mods`](herdr-mods.md) | Herdr App 面板 | 无 |
| [`herdr-prefs`](herdr-prefs.md) | 同步 Herdr 偏好 | 无 |

## 更新和回退

重新执行安装命令就是更新。要装指定的版本，包括回退，加上 `--version`：

```sh
curl -fsSL https://raw.githubusercontent.com/ljh740/outrider/main/install.sh | sh -s -- --version X.Y.Z
```

全部命令使用同一个版本号，请一起更新。只更新其中几个时，脚本会列出仍是其他版本的命令，`hr setup check` 也会提示。

- 更新后运行 `hr setup check`，按提示更新规则。
- 更新 `hv` 前，先用 `hv list` 核对，断开或结束正在使用的访问。
- 更新 `ask-human` 不会更新正在运行的接收器，见[升级接收器](ask-human.md#升级接收器)。
- 更新 `herdr-mods` 后，还要[更新已安装的面板](herdr-mods.md#更新面板)。
- 装在其他设备上的命令要在那台设备上更新。

## 自行下载

也可以从[发布页面](https://github.com/ljh740/outrider/releases/latest)下载。`outrider-` 开头的包含全部命令，其他的各含一个。页面上写有核对摘要的方法，摘要只能说明文件完整，不能证明发布者身份。

程序没有经过 Apple 公证。用浏览器下载的文件会带上隔离标记，解压后仍然保留，macOS 会拒绝运行其中的程序。用上面的命令安装时，`curl` 不加这个标记，可以直接运行。不要为此关闭系统的安全功能。

## 卸载

按顺序来，每一步确认成功再做下一步。没有装过的部分跳过。

**1. 停下正在使用的功能**

- `ask-human`：[停掉接收器](ask-human.md#启动接收器)，再从客户端移除 MCP：`codex mcp remove ask-human`、`claude mcp remove ask-human`。
- `hv`：用 `hv list` 查看映射，逐个断开。

**2. 移除写给 agent 的规则**。先预览，这一步不改动任何文件：

```sh
hr setup undo skill prompt hook zsh    # Linux 上去掉 zsh
```

核对列出的文件后，用相同的项目加上预览给出的摘要执行：

```sh
hr setup undo skill prompt hook zsh --digest <摘要>    # Linux 上同样去掉 zsh
```

- 上面的写法保留角色注册表和角色卡。不写项目就是撤销全部，`hr setup` 创建的角色和角色卡也会移除。注册表中没有其他内容时，文件会一并删除。
- 写入后被你改过的部分会保留并列出。手工添加的 hook 和 `.zshrc` 语句需要自行删除。
- 执行成功后再卸载 `hr`，否则没有命令可以撤销。

**3. 移除面板**。先去掉 `--apply` 预览，再执行：

```sh
herdr-mods uninstall --all --apply
```

**4. 卸载程序**。只删除安装目录中能确认属于本项目的程序。`hr` 写入的规则还在，包括你改过而保留下来的，就会停下，按提示处理后再卸载。保留角色不影响卸载：

```sh
curl -fsSL https://raw.githubusercontent.com/ljh740/outrider/main/install.sh | sh -s -- --uninstall
```

只卸载其中几个时，在后面写上名称。装在其他目录时加上 `--dir`。

`~/.local/share/outrider` 中是 `hr` 写出的说明，可以一并删除。台账、设备登记、审批记录、备份和凭据都会保留，确认不再需要后，再自行删除。

## 离线或使用自己改过的代码

见[从源码构建](building.md)。
