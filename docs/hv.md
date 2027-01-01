# 访问其他设备

写给要访问其他设备的用户。`hv` 可以在 Herdr 终端里按需访问其他设备的 Herdr 终端，也可以在远端执行短命令和后台任务。安装见[安装说明](install.md)，命令一览见 `hv --help`。

有两种访问方式，目标设备都不需要安装 `hv`：

| 方式 | 本机需要 | 目标需要 |
|---|---|---|
| SSH | OpenSSH | `hc` 和运行中的 Herdr App，以及 `sh`、`awk`、`perl` 和 `sha256sum`（或 `shasum`），通常系统自带。Linux 上没有 `perl` 时也可以用 `python3` |
| HC 路由 | `hc`，用 `hv add` 登记过该设备 | Herdr Core |

目标是没有 Herdr App 的服务器时，用 HC 路由，先运行 `hv add <主机>` 登记。

两种方式都不会代为安装或启动目标上的 Herdr，条件不足时说明原因。

## 访问终端

- `hv` 打开设备列表，不连接任何机器。输入名称筛选，也可使用方向键、编号加回车、鼠标点击和滚轮。
- `hv lab` 先选 Space 再选 Tab。可整组接入本机，已连接时可打开、断开或预览同步变化。
- `hv -p lab` 按状态浏览快照。选中后按回车返回，输入 `r` 刷新、`o` 旁观、`i` 交互。加 `-o` 禁用交互。非交互输出或 `--json` 直接返回清单。
- `hv -p lab/demo/main` 读取当前屏幕后退出，不发送输入，不改变尺寸。输出可能含敏感信息。
- `hv lab/demo/main` 默认可输入。重名时用菜单或完整终端地址，含斜杠的 Space 名用 `-s`。加 `-o` 锁定旁观，加 `-n` 把目标加入本机的「临时访问」。
- 交互中 `~.` 或 `Ctrl+\` 脱离，`~?` 脱离并显示菜单，`~~` 输入波浪号。**Ctrl+D 会传给远端**，可能结束程序。旁观按 `q` 返回。
- 映射在后台空闲 300 秒后脱离，用 `--idle 秒数` 调整，0 表示关闭。
- `hv lab/demo -m` 整组映射。`hv list` 查看映射和本地 ID，`hv sync lab/demo` 同步变化，`hv unmount 本地ID` 断开映射并保留远端终端。同步中断后用 `hv recover lab/demo` 恢复。
- 映射的 Tab 经登录 shell 启动，shell 启动较慢时要过几秒才能连接。这期间断开或移除这个 Tab，会先等它就绪再关闭。

## HC 路由

用 SSH 名称登记目标，名称须能直接用于 `ssh`：

```sh
hv add lab --dry-run        # 只连接并显示 Core ID 和类型，不写入
hv add lab --digest <摘要>  # 与预览一致时登记，再执行一次空命令测试连通
hv add lab                  # 也可以不预览，直接登记
hv add lab-host --name lab  # 使用另一个名称
```

- 只连接指定的这一台，不扫描 SSH 配置。主机密钥须已信任，并且不需要输入密码。
- 对方没有 `hc` 或 Core 没有运行时说明原因，不安装也不启动。装有 Herdr App 的设备登记为 `app`，其他登记为 `core`。
- 已登记且身份相同时没有改动。身份不同时拒绝，不覆盖。核对后需自行修改配置。同一台设备换了 SSH 名称时，仍使用原来的登记，也不会用旧名称做连通测试。
- 目标上没有 `perl` 和 `python3` 时，无法确认 Core 是否在运行，会停止并说明。可以手工登记。
- 连通测试需要在 Herdr 终端中运行，条件不足时跳过并说明。测试失败时退出码为 1，登记保留。加 `--json` 输出 JSON。

登记保存在 `${XDG_CONFIG_HOME:-$HOME/.config}/outrider/hv.json`，须为本人所有的普通文件，新建时权限为 `0600`。也可以手工编写，`core_id` 在目标机上用 `hc server status --json` 查看。以下均为虚构值：

```json
{
  "schema": 1,
  "routes": {
    "lab": { "kind": "app", "ssh_host": "lab-host", "core_id": "bbbbbbbbbbbbbbbb" },
    "edge": { "kind": "core", "ssh_host": "edge-host", "core_id": "cccccccccccccccc" }
  }
}
```

`app` 读取远端 App 布局。`core` 按终端目录分组，目标不需要 App。登记后该别名只走 HC 路由，需要在真实的 Herdr 终端中运行。身份不符时停止，不会改走 SSH。

```sh
hv doctor
hv exec edge -- uptime
hv file read edge /etc/os-release
printf '%s\n' '[["uname","-s"],["uptime"]]' | hv batch edge
hv run edge -- /bin/sh -c 'sleep 5 && date'
hv get "$job"
hv wait "$job"
hv read "$job"
hv disconnect edge
```

- `exec`、`batch`、`run`、`get`、`wait`、`read` 和 `file read` 首次使用时自动建立连接，由当前终端在后台持有。同一终端的后续命令直接复用，最后一次操作结束后空闲 300 秒释放。终端结束或执行 `hv disconnect` 时提前释放。执行 `hv disconnect` 时仍在运行的命令不受影响，结束后也不再保留连接。
- 单次持有最长 900 秒，到期不影响正在执行的命令，之后会自动重建。
- 加 `--once` 用完即释放，不留后台连接，例如 `hv exec edge --once -- uptime`。已有的后台连接不受影响。
- 通常不需要先执行 `hv connect edge`。它只用于提前连接，或用 `--idle 秒数` 延长空闲时间，最长 900 秒。对已持有的连接只延长、不缩短。
- 已有的常驻连接只借用、不移除。
- `exec` 默认超时 60 秒，最多 600 秒，`-i` 转发标准输入。`--json` 返回 `hc` 原始回执，程序退出码在 `code` 字段。
- `batch` 读取 1–100 组 argv，共不超过 64 KiB，依次执行，遇到失败即停止。不提供回滚，不自动重试。
- `run` 返回的 `job` 含目标身份和终端创建时间，用于 `get`、`wait` 和 `read`。等待结束后仍须检查退出码。
- `wait` 途中断网时，`hc` 会先等连接恢复，短暂断网可以自动续上。长时间断网时会报错返回，实测约 208 秒（`hc` 0.1.23）。任务本身不受影响，网络恢复后用同一个 `job` 再查。
- 结果不明时先核对原操作，不要直接重做。

## 出错之后

- 断网后，下一条命令会先释放离线的连接再重新连接。主机连不上时，提示中会带上 `hc` 给出的原因。网络恢复后重新执行即可，一分钟内会提示还要等几秒，不需要手工清理。
- 结果不明或清理未确认时，用 `hv doctor` 和 `hc machine ls` 查看。`hv` 被强制结束后留下的连接，下一次使用同一设备时会接续，用完即移除。装有 `handoff` 时，也可以用 `handoff routes list` 和 `handoff routes recover <core-id>` 立即清理。
- 不要按显示名称手工删除未知连接。

映射记录在 `~/.local/state/hv`，连接记录与 `handoff --via` 共用，两者不会互相移除正在使用的连接。
