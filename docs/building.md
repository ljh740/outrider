# 从源码构建

写给想自己编译或改代码的人。只想使用时，[下载安装](install.md)更省事。

需要 Go 1.26 以上。macOS 和 Linux 都可以。

```sh
./build.sh local handoff       # 只构建 dist/handoff
./build.sh local ask-human     # 只构建 dist/ask-human
./build.sh local hv            # 只构建 dist/hv
./build.sh local hr            # 只构建 dist/hr
./build.sh local herdr-mods    # 只构建 dist/herdr-mods
./build.sh local herdr-prefs   # 只构建 dist/herdr-prefs
./build.sh local               # 全部构建
./dist/handoff version         # 其他程序相同
```

`build.sh local` 只生成本机使用的程序，装到自己的目录：

```sh
install -d "$HOME/.local/bin"
install -m 755 dist/handoff dist/ask-human dist/hv dist/hr dist/herdr-mods dist/herdr-prefs "$HOME/.local/bin/"
```

已有同名命令时，先核对来源并备份，再替换。

## 构建时会发生什么

- 脚本先完成全部构建和组件自检，再替换产物。中途失败或被终止信号中断时恢复原有文件并返回非零退出码，恢复也失败时会提示备份位置。
- `dist` 是目录链接，或产物路径已是目录时，脚本拒绝执行且不改动文件。
- 单独构建一个组件不会改动其他组件。
- 强制结束（`kill -9`）或断电无法自动恢复，可在 `dist/.build.*/old` 查看备份。
- 不要在同一目录同时运行多个构建。

## 版本与兼容性

全部程序使用同一个项目版本，一起发布。台账格式、写入格式和转发协议各有自己的版本，不随项目版本变化。

```sh
ask-human version
handoff version
```

- 混用不同版本时，先比较 `schema_version`（台账）和 `input_schema`（写入 JSON）。两项都相同，才表示对同一份台账的理解一致。缺少某一项表示未知，不能当作兼容。
- `component` 是程序名，`capabilities` 是能力。MCP 的 `serverInfo.version` 属于 `ask-human`。
- 日常开发使用 `./build.sh local`。Go 为没有正式标签的提交生成伪版本，改动未提交时带 `+dirty`。源码归档缺少构建信息时返回 `dev`，未知的 `dirty` 返回 `null`。
- 通过 `commit`、`dirty` 和 `binary_sha256` 区分同一提交上的不同构建。不同平台和工具链也会产生不同摘要。判断兼容性查能力与协议，判断相同文件查摘要。

## 打包

`build.sh` 只生成本机程序。`package.sh` 从带版本标签的干净提交生成可分发的包，规则与 `build.sh release` 共用 `release-tag.sh`：工作区干净，并且 HEAD 上只有一个 `vX.Y.Z` 标签。

```sh
./package.sh                                   # 输出到 dist/packages/outrider-X.Y.Z/
./package.sh -platforms darwin/arm64 -out /path/to/output
./package.sh -verify dist/packages/outrider-X.Y.Z            # 只静态校验
./package.sh -execute -verify dist/packages/outrider-X.Y.Z   # 仅限自己构建的产物
```

- 默认支持 macOS 和 Linux 的 arm64、amd64。每个平台有六个单独的包，以及一个包含全部程序的 `outrider-X.Y.Z-系统-处理器.tar.gz`。每个包只含程序、[说明](../packaging/)、本项目许可和第三方许可原文。版本目录另有 `SHA256SUMS` 和 JSON 元数据。
- 构建使用该提交的临时副本，忽略工作区内被隐藏的改动和个人 Go、Git 设置。依赖按 `go.sum` 校验后解到临时目录，不使用本机模块目录里的文件。同一提交、同一平台列表和同一 Go 版本的结果逐字节相同。
- 全部包回读校验通过后，版本目录才会出现。目录已存在时，内容一致即成功，不同则报错，不覆盖。`kill -9` 或断电可能留下 `.pack-*` 临时目录，确认没有打包在运行后可删除。
- 打包时会执行刚构建的本机程序，核对版本报告。其他平台是交叉编译，只静态核对程序名、提交和平台，不代表已在该系统运行。
- `-verify` 默认不执行目录中的程序，并列出无法确认的内容。`-execute` 会运行包内程序，只能用于自己构建或同一次 CI 产生的可信产物。
- 下载的源码包没有 Git 信息，仍可使用 `./build.sh local` 和各项测试，打包相关的测试会自动跳过。

### 在本机演练安装

`install.sh` 的下载地址可以用环境变量 `OUTRIDER_RELEASES` 换成本机目录或 HTTP 服务，目录结构与 GitHub 相同：

```sh
# 在克隆的副本中打好标签并打包之后。X.Y.Z 换成标签中的版本。
web=$(mktemp -d)
mkdir -p "$web/download" "$web/latest"
cp -R dist/packages/outrider-X.Y.Z "$web/download/vX.Y.Z"
ln -s ../download/vX.Y.Z "$web/latest/download"
OUTRIDER_RELEASES="file://$web" ./install.sh --dir "$web/bin"
```

## 发布

版本规则和完整清单见[发布新版本](releasing.md)。

## 检查

```bash
go test -count=1 -race ./...
go vet ./...
```

全量测试很占 CPU。本机同时还有其他工作时，降低优先级并限制并行，例如 `GOMAXPROCS=5 nice -n 15 go test -count=1 -p 2 -race ./...`，一次只跑一组。

其他测试命令见 [AGENTS.md](../AGENTS.md#怎么测)。测试只使用临时目录与 mock Telegram，不使用真实 token 或真实审批。Docker 构建默认使用 `ask-human-telegram:local` 标签，验证时应使用独立标签，避免覆盖正在使用的镜像。
