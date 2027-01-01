# hv

在 Herdr 终端里访问其他设备的命令行工具。支持 macOS 和 Linux。

## 安装

这个包中的程序可以直接使用，放到 `PATH` 中的目录即可：

```sh
install -d "$HOME/.local/bin"
install -m 755 hv "$HOME/.local/bin/"
```

也可以用[安装脚本](https://github.com/ljh740/outrider/blob/main/docs/install.md)代劳，它会下载、核对摘要，并检查已有的同名命令。各命令应使用同一版本。

用浏览器下载的包，macOS 可能拒绝打开其中的程序，因为它们没有经过 Apple 公证。用安装脚本则不会。不要为此关闭系统的安全功能。

- 使用说明见[访问其他设备](https://github.com/ljh740/outrider/blob/main/docs/hv.md)。
- 安装不会登记设备，不会写入 `hv.json`，也不会改动运行中的服务。
- 更新或卸载前，先用 `hv list` 核对映射，断开或结束正在使用的访问。

本项目采用 MIT 许可，见 `LICENSE`。所含第三方组件的许可见 `THIRD_PARTY_NOTICES.txt`。
