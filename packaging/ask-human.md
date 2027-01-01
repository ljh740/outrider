# ask-human

通过 Telegram Bot 请求人工批准的命令行工具，包含 stdio MCP 和 Telegram 接收器。支持 macOS 和 Linux。

## 安装

这个包中的程序可以直接使用，放到 `PATH` 中的目录即可：

```sh
install -d "$HOME/.local/bin"
install -m 755 ask-human "$HOME/.local/bin/"
```

也可以用[安装脚本](https://github.com/ljh740/outrider/blob/main/docs/install.md)代劳，它会下载、核对摘要，并检查已有的同名命令。各命令应使用同一版本。

用浏览器下载的包，macOS 可能拒绝打开其中的程序，因为它们没有经过 Apple 公证。用安装脚本则不会。不要为此关闭系统的安全功能。

- 配置 Telegram 和启动接收器见[手机审批与消息](https://github.com/ljh740/outrider/blob/main/docs/ask-human.md)。
- 本包不含 Docker 镜像。直接运行本机接收器需设置 `ASK_HUMAN_RUNTIME=local`，同一个 Bot 只能有一个接收器。
- 更新后要重新启动接收器。

本项目采用 MIT 许可，见 `LICENSE`。所含第三方组件的许可见 `THIRD_PARTY_NOTICES.txt`。
