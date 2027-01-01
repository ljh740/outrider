# hr

在 Herdr App 中按角色启动、复用和检查 agent 会话，并配置 agent 规则。终端操作需要已安装的 Herdr App 与 `hc`。支持 macOS 和 Linux。

## 安装

这个包中的程序可以直接使用，放到 `PATH` 中的目录即可：

```sh
install -d "$HOME/.local/bin"
install -m 755 hr "$HOME/.local/bin/"
```

也可以用[安装脚本](https://github.com/ljh740/outrider/blob/main/docs/install.md)代劳，它会下载、核对摘要，并检查已有的同名命令。各命令应使用同一版本。

用浏览器下载的包，macOS 可能拒绝打开其中的程序，因为它们没有经过 Apple 公证。用安装脚本则不会。不要为此关闭系统的安全功能。

- 使用说明见[角色与配置](https://github.com/ljh740/outrider/blob/main/docs/hr.md)。
- 安装不会写入任何规则。运行 `hr setup`，或让 agent 按 [SETUP.md](https://github.com/ljh740/outrider/blob/main/SETUP.md) 代为配置。
- 卸载前先用 `hr setup undo` 移除写入的规则。

本项目采用 MIT 许可，见 `LICENSE`。所含第三方组件的许可见 `THIRD_PARTY_NOTICES.txt`。
