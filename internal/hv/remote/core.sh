# 在目标机上确认 hc 可用、Core 正在运行，供其他脚本共用。不满足时调用 refuse <原因>。
# hc 的任何命令都会启动没有运行的 Core，因此先确认它的 socket 可以连接。
# core.lock 的内容是 socket 路径。异常退出会留下 socket，因此必须能连上，不能只看它是否存在。
export PATH="$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
set -f
require_core() {
    command -v hc >/dev/null 2>&1 || refuse no-hc
    sock=$(cat "${XDG_STATE_HOME:-$HOME/.local/state}/herdr-core/${HC_SESSION:-default}/core.lock" 2>/dev/null)
    [ -S "$sock" ] || refuse no-core
    if command -v perl >/dev/null 2>&1; then
        perl -MIO::Socket::UNIX -e 'exit !IO::Socket::UNIX->new(Peer => shift)' "$sock" 2>/dev/null || refuse no-core
    elif [ "$(uname)" != Darwin ] && command -v python3 >/dev/null 2>&1; then
        python3 -I -c 'import socket, sys; socket.socket(socket.AF_UNIX).connect(sys.argv[1])' "$sock" 2>/dev/null || refuse no-core
    else
        refuse no-check
    fi
}
