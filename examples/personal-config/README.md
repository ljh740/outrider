# 个人配置仓示例

内容均为虚构。复制到你自己的私有仓库后修改，不要在公开仓库中保存个人配置。

```text
common/             所有设备共用
  settings.json     字体、主题名、声音开关等
  keys.json         只含绑定命令的快捷键
  themes/           只含颜色的主题
  panels.json       要安装的面板
hosts/laptop/       某台设备的差异，覆盖 common 中的同名项
```

在已安装 `herdr-mods` 和 `herdr-prefs` 的设备上应用。两个工具都不联网，不加 `--apply` 时只预览：

```sh
herdr-mods install --selection common/panels.json --apply
herdr-prefs import --from common --from hosts/laptop --apply
```

更新仓库后重复上面的命令。本机没有改过的项会随仓库更新，改过的项会被列出，两者都不变，由你决定保留还是用 `--replace` 替换。

把本机的改动写回仓库：

```sh
herdr-prefs export --to common --theme example-night --replace --apply
git diff
```

导出的是本机当前的完整结果，包含 `hosts/` 中的差异，例如示例中的字号 16。提交前用 `git diff` 把这些项从 `common/` 移回对应设备的目录。

机器列表、SSH 目标、凭据、台账、会话、背景图片和布局不会被导出，请在每台设备上单独配置。
