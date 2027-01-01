# 一次会话读取清单：Core 的身份和终端，然后是 App 的布局。核对和筛选都在本机进行。
# 参数：发给 hc connect 的请求。
refuse() { printf '%s\n' "HV/1 $1" >&2; exit 1; }
require_core
printf '%s\n' "$1" | hc connect 2>/dev/null || refuse no-status
command -v herdr-app >/dev/null 2>&1 || refuse no-app
printf 'HV/1\n'
herdr-app ls 2>/dev/null || refuse no-app
