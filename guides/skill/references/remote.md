# 用 hv 访问其他设备

`hv doctor` 列出已登记的设备和连接状态。没有安装 `hv` 时本说明不适用。

## 选择方式

- **已登记的设备用 `hv`。** 短命令自动连接并复用，空闲 300 秒后释放，不需要先执行 `hv connect`。
- **不要用 `hc machine add` 添加常驻连接**，也不要手写临时路由，除非用户明确要求。已有的常驻连接 `hv` 会直接借用，不会移除。
- **没有登记的设备**，先问用户是否登记。用户同意并给出 SSH 名称后执行 `hv add <SSH 名称> --dry-run`，用户确认设备身份后，再用 `hv add <SSH 名称> --digest <摘要>` 登记。不扫描 SSH 配置，不自行猜测设备。
- 用户或项目规定了其他方式时，按其规定执行。

需要在真实的 Herdr 终端中运行。缺少终端身份或设备身份不符时，`hv` 会停止，不会改走 SSH。如实报告原因，不绕过。

## 常用命令

```sh
hv exec lab -- uptime                       # 短命令，默认超时 60 秒，最多 600 秒
hv exec lab -i -- sh -s < script.sh         # 转发标准输入
hv file read lab /etc/os-release
printf '%s\n' '[["uname","-s"],["uptime"]]' | hv batch lab   # 依次执行，失败即停
hv run lab -- make test                     # 长任务，返回 job
hv wait <job>                               # 等它结束，之后检查退出码
hv read <job>                               # 看输出
hv -p lab                                   # 列出对方的终端
hv -p lab/<Space>/<Tab>                     # 读取屏幕，不发送输入
```

- 管道、重定向和变量要放进远端 shell：`hv exec lab -- sh -c 'ps aux | head'`。
- 多条短命令可以并行执行，只登录一次。
- 超过几分钟的任务用 `hv run`，不用 `exec` 加长超时。
- 结果不明时先核对远端现场，不直接重做。
- 只读命令也受用户对该设备的规定约束。修改、重启和删除按用户授权执行。

## 与其他机器上的 agent 交接

台账只有一份，保存在权威机上。用 `handoff --on <机器>` 或 `--via <别名>` 访问，规则见 `handoff.md`，不在本机另建副本。
