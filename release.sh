#!/bin/sh
# 出版本的三步：准备改动、核对、发布。完整清单见 docs/releasing.md。
# 用法：./release.sh prepare X.Y.Z             把更新记录中的“未发布”转为该版本。只改文件，不提交、不打标签
#       ./release.sh check vX.Y.Z             核对更新记录中有这个版本，不联网
#       ./release.sh publish vX.Y.Z 提交 包目录  由 package.yml 调用：先建草稿，资产核对无误后才公开
# publish 使用 gh，需要 GH_REPO 和有写权限的 GH_TOKEN。不构建，不改标签，不覆盖已有的 Release。
set -eu
cd "$(dirname "$0")"
fail() { echo "没有完成：$*" >&2; exit 1; }
usage() { echo '用法：./release.sh prepare X.Y.Z，./release.sh check vX.Y.Z，或 ./release.sh publish vX.Y.Z 提交 包目录' >&2; exit 2; }
log=CHANGELOG.md
pending='未发布'
valid() { printf '%s\n' "$1" | grep -Eqx '(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*)){2}'; }
# 一个版本的更新内容，去掉首尾空行。
section() { awk -v name="## $1" '/^## / { on = $0 == name; next } on && (NF || text) { text = text $0 "\n" } END { sub(/\n+$/, "\n", text); printf "%s", text }' "$log"; }
# 更新记录中最近的版本。
latest() { sed -n 's/^## \([0-9][0-9.]*\)$/\1/p' "$log" | head -n 1; }
# 每个标题都要认得，版本由新到旧，不重复。否则可能把别的版本的内容发出去。
awk -v pending="## $pending" '
    !/^## / { next }
    !n++ { if ($0 != pending) { bad = 1; exit 1 } next }
    !/^## (0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/ { bad = 1; exit 1 }
    {
        split(substr($0, 4), v, ".")
        if (n > 2) { lower = 0; for (i = 1; i <= 3; i++) if (v[i] + 0 != last[i] + 0) { lower = v[i] + 0 < last[i] + 0; break } if (!lower) { bad = 1; exit 1 } }
        for (i = 1; i <= 3; i++) last[i] = v[i]
    }
    END { exit bad || !n }' "$log" || fail "$log 的第一节应是“## ${pending}”，之后是各个版本，写作“## X.Y.Z”，由新到旧，不能重复"

case "${1-}" in
    prepare)
        [ "$#" -eq 2 ] || usage
        version=${2#v}
        valid "$version" || fail "版本 $2 不是 X.Y.Z"
        changes=$(git status --porcelain --untracked-files=all) || fail '无法确认工作区状态，请在克隆的仓库中运行'
        [ -z "$changes" ] || fail '工作区不干净，请先提交或移走改动'
        old=$(latest)
        if [ -n "$old" ]; then
            awk -v a="$old" -v b="$version" 'BEGIN { split(a, x, "."); split(b, y, "."); for (i = 1; i <= 3; i++) if (x[i] != y[i]) exit !(y[i] + 0 > x[i] + 0); exit 1 }' ||
                fail "$version 没有比上一个版本 $old 更高"
        fi
        [ -n "$(section "$pending")" ] || fail "$log 的“${pending}”中没有内容"
        new=$(mktemp "${TMPDIR:-/tmp}/outrider-release.XXXXXXXX")
        trap 'rm -f "$new"' EXIT
        awk -v pending="## $pending" -v version="## $version" '{ print } $0 == pending { print ""; print version }' "$log" >"$new"
        cat "$new" >"$log"
        echo "已把“${pending}”转为 ${version}。核对 $log 后提交，再按 docs/releasing.md 继续"
        exit 0 ;;
    check) [ "$#" -eq 2 ] || usage ;;
    publish) [ "$#" -eq 4 ] || usage ;;
    *) usage ;;
esac

tag=$2
version=${tag#v}
[ "$tag" = "v$version" ] && valid "$version" || fail "标签 $tag 不是 vX.Y.Z"
[ "$(latest)" = "$version" ] || fail "$log 中最近的版本是 $(latest)，不是 ${version}。请先运行 ./release.sh prepare $version"
[ -n "$(section "$version")" ] || fail "$log 中 $version 没有内容"
[ -z "$(section "$pending")" ] || fail "$log 的“${pending}”中还有内容，不属于 $version"
[ "$1" = publish ] || exit 0

commit=$3
name=outrider-$version
[ "$(ls -A "$4")" = "$name" ] || fail "$4 中不是只有 $name"
dir=$(CDPATH='' cd -P -- "$4/$name" && pwd -P)
sums=SHA256SUMS
if command -v sha256sum >/dev/null 2>&1; then sum=sha256sum; else sum='shasum -a 256'; fi
(cd "$dir" && $sum -c "$sums" >/dev/null) || fail '包与摘要表不一致'
want=$( (awk '{ print $2 }' "$dir/$sums"; echo "$sums") | LC_ALL=C sort)
[ "$want" = "$(ls -A "$dir" | LC_ALL=C sort)" ] || fail '包目录中的文件与摘要表不一致'
for field in "\"tag\": \"$tag\"" "\"commit\": \"$commit\""; do
    grep -qF "$field" "$dir/$name.json" || fail "元数据与 $field 不符"
done

: "${GH_REPO:?缺少 GH_REPO}"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/outrider-release.XXXXXXXX")
id=''
finished=''
title="Outrider $version"
: >"$tmp/want.assets"
# 取回 Release 的现状：是否草稿、标签、名称，说明，以及每个资产的编号、名称、大小和状态。任何一步查询失败都算失败。
look() {
    gh api "repos/$GH_REPO/releases/$id" --jq '"\(.draft) \(.tag_name) \(.name)"' >"$tmp/now.head" &&
        gh api "repos/$GH_REPO/releases/$id" --jq .body >"$tmp/now.body" &&
        gh api --paginate "repos/$GH_REPO/releases/$id/assets?per_page=100" --jq '.[] | "\(.id) \(.name) \(.size) \(.state)"' >"$tmp/now.assets"
}
# GitHub 可能改变说明的换行形式，比对前统一。
plain() { printf '%s\n' "$(tr -d '\r' <"$1")"; }
same_body() { [ "$(plain "$tmp/notes.md")" = "$(plain "$tmp/now.body")" ]; }
# 与自己写入的完全一致。$1 为 true 表示应是草稿，false 表示应已公开。
same() {
    look && [ "$(cat "$tmp/now.head")" = "$1 $tag $title" ] && same_body || return 1
    LC_ALL=C sort "$tmp/want.assets" >"$tmp/want.sorted" && LC_ALL=C sort "$tmp/now.assets" | cmp -s "$tmp/want.sorted" -
}
# 草稿中只有自己写入的内容。上传失败时留下的文件不知道是谁的，不算自己的。
ours() {
    [ "$(cat "$tmp/now.head")" = "true $tag $title" ] && same_body &&
        awk 'FILENAME == ARGV[1] { mine[$0] = 1; next } !($0 in mine) { other = 1 } END { exit other }' "$tmp/want.assets" "$tmp/now.assets"
}
tagged() {
    remote=$(gh api "repos/$GH_REPO/commits/tags/$tag" --jq .sha) || fail "无法读取远端标签，$1"
    [ "$remote" = "$commit" ] || fail "远端标签 $tag 指向 ${remote}，不是已验证的 ${commit}，$1"
}
# 没有走完时删除自己建的草稿。已经公开、有别人改动或状态不明时不动它，只说明情况。
cleanup() {
    status=$?
    trap '' HUP INT TERM
    trap - EXIT
    if [ -n "$id" ] && [ -z "$finished" ]; then
        if ! look 2>/dev/null; then
            echo "无法确认 Release $id 的状态，没有改动它，请到网页上核对" >&2
        elif grep -q '^false ' "$tmp/now.head"; then
            echo "Release $id 已经公开。没有改动它，请到网页上核对" >&2
        elif ! ours; then
            echo "草稿 $id 中有无法确认来源的内容，没有删除它，请到网页上核对" >&2
        elif gh api -X DELETE "repos/$GH_REPO/releases/$id" >/dev/null; then
            echo '已删除没有完成的草稿，可以重新运行' >&2
        else
            echo "草稿 $id 没有删除成功，请在网页上删除后再重新运行" >&2
        fi
    fi
    rm -rf "$tmp"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

tagged 没有创建任何内容
# 草稿也会列出。查询失败不能当作不存在。
old=$(gh api --paginate "repos/$GH_REPO/releases?per_page=100" --jq ".[] | select(.tag_name == \"$tag\") | .id") || fail '无法查询已有的 Release，没有创建任何内容'
[ -z "$old" ] || fail "$tag 已有 Release 或草稿（${old}），不覆盖"

page=https://github.com/$GH_REPO
{
    section "$version"
    printf '\n## 安装\n\n支持 macOS 和 Linux。安装或更新全部命令：\n\n```sh\ncurl -fsSL https://raw.githubusercontent.com/%s/%s/install.sh | sh -s -- --version %s\n```\n\n' "$GH_REPO" "$tag" "$version"
    printf '只装其中几个、装到其他目录或卸载，见[安装说明](%s/blob/%s/docs/install.md)。\n\n' "$page" "$tag"
    printf '也可以在下面自行下载。`outrider-` 开头的包含全部命令，其他的各含一个。\n\n'
    printf '## 校验\n\n安装脚本会核对 SHA-256，不一致就不安装。自行下载时，把文件和 `SHA256SUMS` 放在同一目录，在 macOS 上执行 `shasum -a 256 --ignore-missing -c SHA256SUMS`，在 Linux 上把 `shasum -a 256` 换成 `sha256sum`。输出中应有每个下载的文件，并显示 OK。\n\n'
    printf '摘要只能说明文件完整，不能证明发布者身份，请只从本页面下载。程序没有经过 Apple 公证。用浏览器下载时，macOS 可能拒绝打开，用上面的命令安装则不会。不要为此关闭系统的安全功能。\n'
} >"$tmp/notes.md"

gh api "repos/$GH_REPO/releases" -f tag_name="$tag" -f target_commitish="$commit" -f name="$title" \
    -F body=@"$tmp/notes.md" -F draft=true --jq .id >"$tmp/made" || fail '创建草稿的结果不确定，请到网页上核对是否留下了草稿'
id=$(cat "$tmp/made")
case "$id" in ''|*[!0-9]*) id=''; fail '没有得到草稿编号，请到网页上核对是否留下了草稿' ;; esac
# 始终按编号操作。标签可能在期间被移动，或出现另一个同标签的 Release。
mkdir "$tmp/back"
for file in "$dir"/*; do
    name=${file##*/}
    case "$name" in *[!A-Za-z0-9._-]*) fail "文件名 $name 不适合上传" ;; esac
    asset=$(gh api -X POST -H 'Content-Type: application/octet-stream' --input "$file" \
        "https://uploads.github.com/repos/$GH_REPO/releases/$id/assets?name=$name" --jq '"\(.id) \(.name) \(.size) \(.state)"') || fail '上传没有完成'
    # 先记下是自己传的，再核对。信息不符时清理才认得它。
    echo "$asset" >>"$tmp/want.assets"
    case "$asset" in [0-9]*" $name $(wc -c <"$file" | tr -d ' ') uploaded") ;; *) fail "$name 上传后的信息不符：$asset" ;; esac
    gh api -H 'Accept: application/octet-stream' "repos/$GH_REPO/releases/assets/${asset%% *}" >"$tmp/back/$name" || fail '无法回读已上传的文件'
done
diff -r "$dir" "$tmp/back" >/dev/null || fail '已上传的文件与验证过的包不一致'

# 公开前再核对一次标签、说明和资产集合。核对之后的极短时间内仍可能有人改动，因此公开后再看一次。
tagged 没有公开
same true || fail '草稿的说明或资产在期间被改动，没有公开'
gh api -X PATCH "repos/$GH_REPO/releases/$id" -F draft=false -f make_latest=true --jq .id >/dev/null || fail '公开 Release 的结果不确定'
same false || fail '公开后的内容与核对过的不同'
tagged 但已经公开
finished=1
echo "已发布：$page/releases/tag/$tag"
