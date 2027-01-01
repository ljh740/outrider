# handoff

只读查看交接台账、消息和审批。

**需要**：`handoff`。消息和审批页另需 `ask-human`。远端机器须在相同路径提供这些命令。

**会做什么**：运行 `handoff` 和 `ask-human` 的查询命令，跳转到所选 agent。不审批、不发送消息、不写台账。

**配置**：通过打开面板时的 props 指定 `bin`、`serviceBin`、`stateDir`，以及按机器名覆盖的 `serviceBins`、`stateDirs`。

**许可**：MIT，见 `LICENSE`。
