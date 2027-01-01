#!/bin/sh
# 校验正式构建的来源，输出「提交 标签 版本」。build.sh release 与 package.sh 共用。
# 用法：./release-tag.sh [仓库]
# 默认检查脚本所在仓库。package.sh 执行的是从提交取出的副本，因此须传入仓库。
set -eu
CDPATH='' cd -P -- "${1:-$(dirname "$0")}"
changes=$(git --no-optional-locks status --porcelain=v1 --untracked-files=all)
if [ -n "$changes" ]; then
    echo '正式构建要求工作区、暂存区均干净且没有未跟踪文件' >&2
    exit 1
fi
rev=$(git rev-parse --verify HEAD)
tags=$(git tag --points-at "$rev")
tag=$(printf '%s\n' "$tags" | awk '/^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/')
if [ -z "$tag" ] || [ "$(printf '%s\n' "$tag" | awk 'END{print NR}')" != 1 ]; then
    echo "正式构建要求 HEAD 上有且仅有一个 vX.Y.Z 标签" >&2
    exit 1
fi
printf '%s %s %s\n' "$rev" "$tag" "${tag#v}"
