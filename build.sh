#!/bin/sh
# 各自独立的可执行文件。Docker 和本机接收器都使用 ask-human。
set -eu
CDPATH= cd -P -- "$(dirname "$0")"
usage() {
    echo '用法：./build.sh local|release [handoff|ask-human|hv|hr|herdr-mods|herdr-prefs|all] 或 ./build.sh docker' >&2
    exit 2
}
[ "$#" -le 2 ] || usage
mode=${1-local}
component=${2-all}
case "$mode" in
    local|release) ;;
    docker) [ "$#" -eq 1 ] || usage; exec ./telegram/build.sh docker ;;
    *) usage ;;
esac
case "$component" in
    all) targets='handoff ask-human hv hr herdr-mods herdr-prefs' ;;
    handoff|ask-human|hv|hr|herdr-mods|herdr-prefs) targets=$component ;;
    *) usage ;;
esac
fail() { echo "$*" >&2; exit 1; }
# 只替换普通文件或指向文件的链接。mv 遇到目录会写进目录里，造成假成功。
check_outputs() {
    if [ -L dist ]; then fail 'dist 是目录链接，可能改写其他位置的产物，请先检查'; fi
    for name in $targets; do
        path=dist/$name
        if [ -d "$path" ]; then fail "$path 是目录或目录链接，请先检查并移走"; fi
        if [ -e "$path" ] && [ ! -f "$path" ]; then fail "$path 不是普通文件，请先检查并移走"; fi
    done
}
check_outputs
flags='-s -w'
if [ "$mode" = release ]; then
    release=$(./release-tag.sh) || exit 1
    rev=${release%% *}
    version=${release##* }
    flags="$flags -X github.com/ljh740/outrider/internal/buildinfo.releaseVersion=$version"
fi
mkdir -p dist
tmp=$(mktemp -d dist/.build.XXXXXXXX)
changed=''
committed=''
# 未提交时恢复已替换的文件。恢复也失败则保留备份，绝不报告成功。
cleanup() {
    status=$?
    trap '' HUP INT TERM
    trap - EXIT
    set +e
    kept=''
    if [ -z "$committed" ]; then
        [ "$status" -ne 0 ] || status=1
        for name in $changed; do
            path=dist/$name
            if [ -e "$tmp/old/$name" ] || [ -L "$tmp/old/$name" ]; then
                { [ ! -d "$path" ] && mv -f "$tmp/old/$name" "$path"; } || kept=1
            else
                rm -f "$path" || kept=1
            fi
        done
    fi
    if [ -n "$kept" ]; then
        echo "未能恢复全部原文件，备份保留在 $PWD/$tmp/old" >&2
    else
        rm -rf "$tmp"
        if [ -n "$changed" ] && [ -z "$committed" ]; then echo '构建未完成，已恢复原有产物' >&2; fi
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir "$tmp/new" "$tmp/old"
for name in $targets; do
    CGO_ENABLED=0 GOOS="$(go env GOHOSTOS)" GOARCH="$(go env GOHOSTARCH)" \
        go build -trimpath -ldflags="$flags" -o "$tmp/new/$name" "./cmd/$name"
    [ -f "$tmp/new/$name" ] && [ -x "$tmp/new/$name" ] || fail "$name 没有生成可执行文件"
    # 从刚构建的文件回读组件。正式构建再核对版本、提交和工作区状态。
    # 分两步取值，否则管道会掩盖程序自身的失败。
    report=$(unset ASK_HUMAN_ROLE; "$tmp/new/$name" version) || fail "$name 自检失败，版本命令异常退出"
    report=$(printf '%s' "$report" | tr -d '[:space:]')
    case "$report" in
        *"\"component\":\"$name\""*) ;;
        *) fail "$name 自检失败，组件不匹配" ;;
    esac
    if [ "$mode" = release ]; then
        metadata=$(go version -m "$tmp/new/$name")
        if ! printf '%s\n' "$metadata" | grep -Fq "vcs.revision=$rev" ||
           ! printf '%s\n' "$metadata" | grep -Fq 'vcs.modified=false'; then
            echo "$name 的内嵌提交或工作区状态不匹配" >&2
            exit 1
        fi
        for expected in "\"version\":\"$version\"" "\"commit\":\"$rev\"" '"dirty":false'; do
            if ! printf '%s' "$report" | grep -Fq "$expected"; then
                echo "$name 自检失败，缺少 $expected" >&2
                exit 1
            fi
        done
    fi
done
# 全部构建通过后才替换。先备份，替换阶段只剩同一文件系统内的改名。
check_outputs
for name in $targets; do
    path=dist/$name
    if [ -e "$path" ] || [ -L "$path" ]; then cp -pP "$path" "$tmp/old/$name"; fi
done
for name in $targets; do
    # 先登记再改名，中断发生在两步之间也能恢复。
    changed="$changed $name"
    mv -f "$tmp/new/$name" "dist/$name"
done
for name in $targets; do
    path=dist/$name
    if [ -L "$path" ] || [ ! -f "$path" ] || [ ! -x "$path" ]; then fail "$path 替换后校验失败"; fi
done
committed=1
for name in $targets; do echo "已构建 dist/$name"; done
