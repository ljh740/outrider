# 登记前的检查：输出一行 HV-ADD/1 <结果>。登录脚本可能输出其他内容，只有这一行有效。
say() { printf '%s\n' "HV-ADD/1 $*"; exit 0; }
refuse() { say "$1"; }
require_core
info=$(hc server status --json 2>/dev/null) || say no-status
kind=core
if command -v herdr-app >/dev/null 2>&1; then
    kind=app-closed
    herdr-app ls >/dev/null 2>&1 && kind=app
fi
say ok "$kind" "$info"
