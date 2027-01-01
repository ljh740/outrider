#!/bin/sh
# 安装、更新或卸载 Outrider。用法见 usage，或加 --help 运行。
# 主体都在函数里，最后一行才调用，下载中断时不会执行半截。

usage() {
    cat <<'END'
用法：install.sh [选项] [命令...]

安装或更新到 ~/.local/bin。不写命令就是全部：handoff ask-human hv hr herdr-mods herdr-prefs

  --version X.Y.Z   安装指定版本，默认最新版
  --dir 目录        安装到其他目录
  --uninstall       卸载。只删除本项目的程序，不删除配置、台账和凭据
  --help            显示本说明

从网上直接运行时，选项写在 -s -- 之后：
  curl -fsSL https://raw.githubusercontent.com/ljh740/outrider/main/install.sh | sh -s -- hr handoff
END
}

fail() { echo "没有完成：$*" >&2; exit 1; }

# 只认本项目编译的可执行文件：文件开头是本系统的程序格式，并含有编译器写入的程序路径和模块名。不需要执行它。
# 无法确认的都当作不是。
ours() {
    [ -f "$1" ] && [ ! -L "$1" ] || return 1
    case "$(od -An -tx1 -N4 "$1" 2>/dev/null | tr -d ' \n')" in cffaedfe|7f454c46) ;; *) return 1 ;; esac
    LC_ALL=C grep -q "path	github.com/ljh740/outrider/cmd/${1##*/}\$" "$1" && LC_ALL=C grep -q '^mod	github.com/ljh740/outrider	' "$1"
}

# 一个位置现在是什么：none 表示没有，普通文件是编号加内容摘要，用来发现检查之后的改动。其他情况和读不出来时为空，不与任何东西相同。
identity() {
    if [ ! -e "$1" ] && [ ! -L "$1" ]; then echo none
    elif [ -f "$1" ] && [ ! -L "$1" ]; then
        node=$(ls -di "$1" 2>/dev/null | awk '{ print $1; exit }')
        text=$($sum "$1" 2>/dev/null) || return 0
        [ -z "$node" ] || echo "$node-${text%% *}"
    fi
}

# 检查要处理的每个位置，并记下来。$1 为 keep 时跳过不属于本项目的，否则停下。
survey() {
    had='' seen=''
    for tool in $tools; do
        now=$(identity "$dir/$tool")
        if [ "$now" = none ]; then :
        elif [ -n "$now" ] && ours "$dir/$tool"; then had="$had $tool"
        elif [ "$1" = keep ]; then echo "保留 $dir/${tool}：是链接，或无法确认属于本项目"
        else fail "$dir/$tool 已存在，是链接，或无法确认属于本项目。没有改动任何程序。请先核对并移走它，或用 --dir 换一个目录"
        fi
        seen="$seen $tool=$now "
    done
}

# $2 是记下来的一组身份，$1 在安装目录中仍是其中的那个。
is() {
    now=$(identity "$dir/$1")
    [ -n "$now" ] || return 1
    case "$2" in *" $1=$now "*) ;; *) return 1 ;; esac
}

version_of() { "$1" version 2>/dev/null </dev/null | tr -d ' \n' | sed -n 's/.*"version":"\([^"]*\)".*/\1/p'; }

fetch() { curl -fsSL --retry 3 -o "$tmp/$2" "$base/$1/$2" </dev/null || fail "无法下载 $base/$1/$2。没有改动任何程序"; }

clean() {
    [ -z "$tmp" ] || rm -rf "$tmp"
    [ -z "$stage" ] || rm -rf "$stage"
}

# 换到一半时还原已经换掉的程序。换上之后又被别人改动的保留现状。没有还原的，原来的程序留在暂存目录中。
restore() {
    left=''
    for tool in $moved; do
        if ! is "$tool" "$placed"; then left="$left $tool"
        elif [ -e "$stage/old/$tool" ]; then mv -f "$stage/old/$tool" "$dir/$tool" || left="$left $tool"
        else rm -f "$dir/$tool" || left="$left $tool"
        fi
    done
    if [ -n "$left" ]; then
        kept=$stage stage=''
        fail "$1。没有还原：${left}，它们又被改动或无法写入，请自行核对。原来已有的程序保留在 $kept/old"
    fi
    fail "$1。已还原，没有改动任何程序"
}

install_tools() {
    command -v curl >/dev/null 2>&1 || fail '需要 curl'
    case "$(uname -s)" in Darwin) os=darwin ;; Linux) os=linux ;; *) fail '只支持 macOS 和 Linux' ;; esac
    case "$(uname -m)" in arm64|aarch64) arch=arm64 ;; x86_64|amd64) arch=amd64 ;; *) fail "不支持的处理器 $(uname -m)" ;; esac
    # 终端经 Rosetta 运行时，uname 报告的是 x86_64。
    if [ "$os" = darwin ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = 1 ]; then arch=arm64; fi

    survey stop
    tmp=$(mktemp -d "${TMPDIR:-/tmp}/outrider-install.XXXXXXXX")
    # 先取摘要表，再从它写明的版本下载，期间发布了新版也不会混在一起。
    if [ -n "$version" ]; then fetch "download/v$version" SHA256SUMS; else fetch latest/download SHA256SUMS; fi
    found=$(sed -n 's/^[0-9a-f]\{64\}  outrider-\([0-9]*\.[0-9]*\.[0-9]*\)\.json$/\1/p' "$tmp/SHA256SUMS")
    case "$found" in ''|*[!0-9.]*) fail '摘要表中没有版本。没有改动任何程序' ;; esac
    [ "${version:-$found}" = "$found" ] || fail "要求 ${version}，摘要表却是 ${found}。没有改动任何程序"
    version=$found

    for tool in $tools; do
        name=$tool-$version-$os-$arch
        want=$(awk -v f="$name.tar.gz" '$2 == f { print $1 }' "$tmp/SHA256SUMS")
        [ -n "$want" ] || fail "$version 中没有 $name.tar.gz。没有改动任何程序"
        echo "下载 $tool $version"
        fetch "download/v$version" "$name.tar.gz"
        got=$($sum "$tmp/$name.tar.gz")
        [ "${got%% *}" = "$want" ] || fail "$name.tar.gz 校验失败。没有改动任何程序"
        tar -xzf "$tmp/$name.tar.gz" -C "$tmp" "$name/$tool" || fail "$name.tar.gz 无法解开。没有改动任何程序"
        new=$tmp/$name/$tool
        ours "$new" && [ "$(version_of "$new")" = "$version" ] || fail "$tool 无法在本机运行，或不是 ${version}。没有改动任何程序"
    done

    # 先把新旧程序都放进安装目录中本次专用的目录，再逐个改名。程序总是完整的，中途失败时全部还原。
    # 强制结束（kill -9）时可能一部分是新版、一部分是旧版，重新执行即可。
    mkdir -p "$dir" || fail "无法建立 $dir"
    stage=$(mktemp -d "$dir/.outrider-install.XXXXXXXX") || fail "无法写入 ${dir}。没有改动任何程序"
    mkdir "$stage/new" "$stage/old"
    placed=''
    for tool in $tools; do
        cp "$tmp/$tool-$version-$os-$arch/$tool" "$stage/new/$tool" && chmod 755 "$stage/new/$tool" || fail "无法写入 ${dir}。没有改动任何程序"
        placed="$placed $tool=$(identity "$stage/new/$tool") " # 改名后编号不变
    done
    for tool in $tools; do
        is "$tool" "$seen" || fail "$dir/$tool 在安装期间被改动。没有改动任何程序"
    done
    for tool in $had; do
        cp -p "$dir/$tool" "$stage/old/$tool" || fail "无法备份 $dir/${tool}。没有改动任何程序"
    done
    trap '' HUP INT TERM
    moved=''
    for tool in $tools; do
        is "$tool" "$seen" || restore "$dir/$tool 在安装期间被改动"
        mv -f "$stage/new/$tool" "$dir/$tool" || restore "$dir/$tool 没有替换成功"
        moved="$moved $tool"
    done
    echo "已安装到 ${dir}：${tools}（${version}）"

    for tool in $all; do
        case " $tools " in *" $tool "*) continue ;; esac
        if ours "$dir/$tool"; then
            old=$(version_of "$dir/$tool")
            [ "$old" = "$version" ] || echo "注意：$tool 还是 ${old:-未知版本}。各命令应使用同一版本，请一起更新"
        fi
    done
    case " $had " in *' ask-human '*) echo '注意：正在运行的手机审批接收器仍是旧版，请重新启动它' ;; esac
    case " $had " in *' herdr-mods '*) echo '注意：已安装的面板没有更新，用 herdr-mods status 查看' ;; esac
    case ":$PATH:" in
        *":$dir:"*)
            for tool in $tools; do
                at=$(command -v "$tool" || true)
                [ "$at" = "$dir/$tool" ] || echo "注意：直接输入 $tool 时执行的是 ${at}，不是刚安装的"
            done ;;
        *) echo "注意：$dir 不在 PATH 中。请把下面这行加入 shell 配置，再重新打开终端："
           echo "  export PATH=\"$dir:\$PATH\"" ;;
    esac
    case " $tools " in *' hr '*) echo '下一步：运行 hr setup，按菜单配置角色和 agent 规则' ;; esac
}

uninstall_tools() {
    survey keep
    # 删掉 hr 之后，它写入的规则、hook 和会话恢复就会指向不存在的命令。角色和角色卡不受影响，不要求撤销。
    case " $had " in *' hr '*)
        set -- skill prompt hook
        [ "$(uname -s)" != Darwin ] || set -- "$@" zsh
        is hr "$seen" || fail "$dir/hr 刚刚被改动。没有删除任何程序"
        rules=$("$dir/hr" setup undo "$@" </dev/null 2>&1) || rules="$rules
"
        # 只有明确列出为空才算没有残留。被用户改过而保留的、读不出来的，都要先处理。
        case "$rules" in
            '{'*'"items": []'*'}') ;;
            *) fail "hr 写入的规则还在，或无法确认。没有删除任何程序。请先运行下面的命令查看，做法见 https://github.com/ljh740/outrider/blob/main/docs/install.md#卸载
  hr setup undo $*" ;;
        esac ;;
    esac
    for tool in $had; do
        is "$tool" "$seen" || fail "$dir/$tool 刚刚被改动，没有删除它"
        rm -f "$dir/$tool" || fail "无法删除 $dir/$tool"
        echo "已删除 $dir/$tool"
    done
    [ -n "$had" ] || echo "$dir 中没有要卸载的程序"
    echo '配置、台账、设备登记和凭据都没有删除'
}

main() {
    set -eu
    all='handoff ask-human hv hr herdr-mods herdr-prefs'
    base=${OUTRIDER_RELEASES:-https://github.com/ljh740/outrider/releases} # 演练时可以改成本机地址
    dir=${HOME:?缺少 HOME}/.local/bin
    version='' tools='' remove='' tmp='' stage=''
    while [ "$#" -gt 0 ]; do
        case "$1" in
            --version|--dir)
                [ -n "${2-}" ] || { echo "$1 缺少值" >&2; exit 2; }
                if [ "$1" = --dir ]; then dir=$2; else
                    version=${2#v}
                    printf '%s\n' "$version" | grep -Eqx '(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*)){2}' || { echo "版本 $2 不是 X.Y.Z" >&2; exit 2; }
                fi
                shift ;;
            --uninstall) remove=1 ;;
            --help|-h) usage; exit 0 ;;
            *)
                case " $all " in *" $1 "*) ;; *) echo "不认识 $1" >&2; usage >&2; exit 2 ;; esac
                case " $tools " in *" $1 "*) ;; *) tools="$tools${tools:+ }$1" ;; esac ;;
        esac
        shift
    done
    tools=${tools:-$all}
    [ -z "$version" ] || [ -z "$remove" ] || { echo '--uninstall 不能与 --version 同时使用' >&2; exit 2; }
    case "$dir" in /*) ;; *) dir=$PWD/$dir ;; esac
    if command -v sha256sum >/dev/null 2>&1; then sum=sha256sum
    elif command -v shasum >/dev/null 2>&1; then sum='shasum -a 256'
    else fail '需要 sha256sum 或 shasum'; fi
    trap clean EXIT
    trap 'exit 129' HUP
    trap 'exit 130' INT
    trap 'exit 143' TERM
    if [ -n "$remove" ]; then uninstall_tools; else install_tools; fi
}

{ main "$@"; }
