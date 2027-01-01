#!/bin/sh
# 独立打包入口，本地与 CI 共用。只写输出目录，不创建标签、不上传、不安装。
set -eu
# 从 Git 钩子等环境调用时，不能被引到其他仓库。
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY
export GIT_NO_REPLACE_OBJECTS=1
root=$(CDPATH='' cd -P -- "$(dirname "$0")" && pwd -P)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/outrider-pack.XXXXXXXX")
pid=''
cleanup() {
    status=$?
    trap '' HUP INT TERM
    trap - EXIT
    rm -rf "$tmp"
    exit "$status"
}
# 转发终止信号，等打包程序自行清理后再退出。
stop() {
    trap '' HUP INT TERM
    if [ -n "$pid" ]; then kill -TERM "$pid" 2>/dev/null || true; wait "$pid" || true; fi
    exit "$1"
}
trap cleanup EXIT
trap 'stop 129' HUP
trap 'stop 130' INT
trap 'stop 143' TERM
fail() { echo "打包失败： $*" >&2; exit 1; }
# 标签校验脚本和打包程序都取自同一个提交，逐个读取普通文件 blob。工作区里被隐藏的改动、
# 提交中的软链接和本地 Git 属性都不能影响它们。打包程序只依赖标准库。
rev=$(git -C "$root" rev-parse --verify HEAD)
git -C "$root" ls-tree -r "$rev" -- go.mod go.sum release-tag.sh tools/pack internal/buildinfo >"$tmp/list"
while read -r mode _ object path; do
    case "$mode" in 100644|100755) ;; *) fail "提交中的 $path 不是普通文件" ;; esac
    case "$path" in */*) mkdir -p "$tmp/tool/${path%/*}" ;; *) mkdir -p "$tmp/tool" ;; esac
    git -C "$root" cat-file blob "$object" >"$tmp/tool/$path"
done <"$tmp/list"
for path in go.mod go.sum release-tag.sh tools/pack/main.go internal/buildinfo/info.go; do
    [ -f "$tmp/tool/$path" ] || fail "提交中缺少普通文件 $path"
done
chmod 755 "$tmp/tool/release-tag.sh"
(CDPATH='' cd -- "$tmp/tool" && CGO_ENABLED=0 GOOS='' GOARCH='' GOWORK=off GOFLAGS=-mod=readonly go build -o "$tmp/pack" ./tools/pack)
# 前三个是固定位置的来源参数，用户参数无法覆盖。
"$tmp/pack" "$root" "$rev" "$tmp/tool/release-tag.sh" "$@" &
pid=$!
wait "$pid"
