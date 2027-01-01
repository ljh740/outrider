# herdr-mods

一组 Herdr App 面板，以及安装、更新和移除它们的命令。需要已启动过一次的 Herdr App，运行时不联网。支持 macOS 和 Linux。

## 安装

这个包中的程序可以直接使用，放到 `PATH` 中的目录即可：

```sh
install -d "$HOME/.local/bin"
install -m 755 herdr-mods "$HOME/.local/bin/"
```

也可以用[安装脚本](https://github.com/ljh740/outrider/blob/main/docs/install.md)代劳，它会下载、核对摘要，并检查已有的同名命令。各命令应使用同一版本。

用浏览器下载的包，macOS 可能拒绝打开其中的程序，因为它们没有经过 Apple 公证。用安装脚本则不会。不要为此关闭系统的安全功能。

- 安装命令不改动 App。安装面板见[使用说明](https://github.com/ljh740/outrider/blob/main/docs/herdr-mods.md)。
- 卸载前先运行 `herdr-mods uninstall --all --apply` 移除面板。

本项目采用 MIT 许可，见 `LICENSE`。其中两个面板修改自 Herdr App，采用 Apache-2.0。所含第三方组件的许可见 `THIRD_PARTY_NOTICES.txt`。
