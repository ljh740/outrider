#!/bin/sh
# 输出 code=true 或 code=false：这次改动是否需要完整测试。只用于 CI。
# 用法：ci-scope.sh 事件名。只有 PR 可能少跑，推送和打标签总是完整检查。
# 只列出确定不影响程序、构建和安装的说明文件。编入程序的文字（guides/、prompts/、mods/）、packaging/ 和 SETUP.md 都算代码。
set -eu
cd "$(dirname "$0")/.."
if [ "${1-}" != pull_request ]; then echo code=true; exit; fi
files=$(git diff --name-only --no-renames HEAD^1 HEAD)
[ -n "$files" ] || { echo code=true; exit; }
if printf '%s\n' "$files" | grep -Evq '^(docs/[^/]+\.md|assets/[^/]+\.(svg|png|jpg|gif|webp)|README(\.zh-CN)?\.md|CHANGELOG\.md|SECURITY\.md|AGENTS\.md|LICENSE|\.github/(ISSUE_TEMPLATE/[^/]+\.yml|pull_request_template\.md))$'; then
    echo code=true
else
    echo code=false
fi
