# Outrider

让 Herdr 中的 agent 互相协作的一组命令行工具。这个包含有全部六个程序。支持 macOS 和 Linux。

## 安装

这个包中的程序可以直接使用，放到 `PATH` 中的目录即可：

```sh
install -d "$HOME/.local/bin"
install -m 755 handoff ask-human hr hv herdr-mods herdr-prefs "$HOME/.local/bin/"
```

也可以用[安装脚本](https://github.com/ljh740/outrider/blob/main/docs/install.md)代劳，它会下载、核对摘要，并检查已有的同名命令。各命令应使用同一版本。

用浏览器下载的包，macOS 可能拒绝打开其中的程序，因为它们没有经过 Apple 公证。用安装脚本则不会。不要为此关闭系统的安全功能。

各命令的用途：

- `handoff`：[交接记录](https://github.com/ljh740/outrider/blob/main/docs/handoff.md)。
- `hr`：[角色和配置](https://github.com/ljh740/outrider/blob/main/docs/hr.md)。装好后先运行 `hr setup`。
- `hv`：[访问其他设备](https://github.com/ljh740/outrider/blob/main/docs/hv.md)。
- `ask-human`：[手机审批与消息](https://github.com/ljh740/outrider/blob/main/docs/ask-human.md)。
- `herdr-mods`：[Herdr App 面板](https://github.com/ljh740/outrider/blob/main/docs/herdr-mods.md)。
- `herdr-prefs`：[同步 Herdr 偏好](https://github.com/ljh740/outrider/blob/main/docs/herdr-prefs.md)。

更新和卸载见[安装说明](https://github.com/ljh740/outrider/blob/main/docs/install.md)。

本项目采用 MIT 许可，见 `LICENSE`。其中两个面板修改自 Herdr App，采用 Apache-2.0。所含第三方组件的许可见 `THIRD_PARTY_NOTICES.txt`。
