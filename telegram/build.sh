#!/bin/sh
# Telegram 接收器构建：二进制来自审批程序的 Go 入口 ./cmd/ask-human。
set -eu
CDPATH= cd -P -- "$(dirname "$0")"
mode=${1:-docker}
case "$mode" in
    local)
        exec ../build.sh local ask-human
        ;;
    docker) ;;
    *) echo '用法：./telegram/build.sh [docker|local]' >&2; exit 1 ;;
esac
fail() { echo "$*" >&2; exit 1; }
if [ -L build ] || { [ -e build ] && [ ! -d build ]; }; then fail 'telegram/build 必须是普通目录，请先检查并移走'; fi
for name in ask-human ca-certificates.crt; do
    if [ -d "build/$name" ]; then fail "telegram/build/$name 是目录或目录链接，请先检查并移走"; fi
done
arch=$(docker info --format '{{.Architecture}}')
case "$arch" in
    aarch64|arm64) target_arch=arm64 ;;
    x86_64|amd64) target_arch=amd64 ;;
    *) echo "不支持的 Docker 架构：$arch" >&2; exit 1 ;;
esac
mkdir -p build
# 两份输入都备好后再替换，失败时不留下半份构建上下文。
stage=$(mktemp -d build/.stage.XXXXXXXX)
changed=''
committed=''
cleanup() {
    status=$?
    trap '' HUP INT TERM
    trap - EXIT
    set +e
    kept=''
    if [ -z "$committed" ]; then
        [ "$status" -ne 0 ] || status=1
        for name in $changed; do
            if [ -e "$stage/old/$name" ] || [ -L "$stage/old/$name" ]; then
                { [ ! -d "build/$name" ] && mv -f "$stage/old/$name" "build/$name"; } || kept=1
            else
                rm -f "build/$name" || kept=1
            fi
        done
    fi
    if [ -n "$kept" ]; then
        echo "未能恢复全部原文件，备份保留在 $PWD/$stage/old" >&2
    else
        rm -rf "$stage"
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir "$stage/old"
(cd .. && CGO_ENABLED=0 GOOS=linux GOARCH="$target_arch" go build -trimpath -ldflags='-s -w' -o "telegram/$stage/ask-human" ./cmd/ask-human)
# 只复制公共信任根，不读取任何应用凭据。
if [ -f /etc/ssl/cert.pem ]; then
    cp /etc/ssl/cert.pem "$stage/ca-certificates.crt"
elif [ -f /etc/ssl/certs/ca-certificates.crt ]; then
    cp /etc/ssl/certs/ca-certificates.crt "$stage/ca-certificates.crt"
else
    echo '找不到系统 CA 证书包' >&2; exit 1
fi
for name in ca-certificates.crt ask-human; do
    if [ -e "build/$name" ] || [ -L "build/$name" ]; then cp -pP "build/$name" "$stage/old/$name"; fi
done
for name in ca-certificates.crt ask-human; do
    changed="$changed $name"
    mv -f "$stage/$name" "build/$name"
done
committed=1
docker compose build
