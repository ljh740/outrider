# 仅在 Herdr 的交互式终端生效。绝不重放历史命令。
# 用条件块而不是 return，避免经 eval 加载时中止用户的 .zshrc。
if [[ -o interactive && -n ${HC_TERMINAL_ID-} && $HC_TERMINAL_ID =~ "^t[0-9a-z]+$" ]]; then
# Codex 会用它向 Core 登记自己的恢复命令，与这里重复，正常退出后会再被恢复一次。统一由本脚本恢复。
unset OSC7577_TOKEN
autoload -Uz add-zsh-hook

_herdr_recovery_flags() {
    emulate -L zsh
    local -a words
    local arg name value
    words=(${(z)3})
    [[ $#words -gt 0 ]] || return 0
    case ${words[1]:t} in
        claude|codex|devin) export HR_RECOVERY_CLI=${words[1]:t} ;;
        *) return 0 ;;
    esac
    shift words
    while (( $#words )); do
        arg=${(Q)words[1]}
        shift words
        name=${arg%%=*}
        case "$HR_RECOVERY_CLI:$name" in
            claude:-p|claude:--print|codex:exec|codex:e|codex:review|devin:-p|devin:--print)
                export HR_RECOVERY_NONINTERACTIVE=$HR_RECOVERY_CLI
                return 0 ;;
        esac
        case $name in
            --no-daemon) [[ $HR_RECOVERY_CLI == codex ]] && export HR_RECOVERY_NO_DAEMON=1 ;;
            --settings|--model|-m|-c|--config)
                if [[ $arg == *=* ]]; then
                    value=${arg#*=}
                elif (( $#words )); then
                    value=${(Q)words[1]}
                    shift words
                else
                    break
                fi
                case $name in
                    --settings)
                        case $value in
                            '~/'*|'$HOME/'*) value="$HOME/${value#*/}" ;;
                        esac
                        if [[ $HR_RECOVERY_CLI == claude && $value == "$HOME"/.claude/profiles/*.json ]]; then
                            export HR_RECOVERY_SETTINGS="$value"
                        fi ;;
                    --model|-m) export HR_RECOVERY_MODEL="$value" ;;
                    -c|--config) [[ $value == model_reasoning_effort=* ]] && export HR_RECOVERY_EFFORT="${(Q)${value#*=}}" ;;
                esac ;;
            --) break ;;
        esac
    done
    return 0
}

_herdr_recovery_prompt() {
    emulate -L zsh
    local mode=clear
    unset HR_RECOVERY_CLI HR_RECOVERY_MODEL HR_RECOVERY_SETTINGS HR_RECOVERY_EFFORT HR_RECOVERY_NO_DAEMON HR_RECOVERY_NONINTERACTIVE
    if [[ -z ${_herdr_recovery_seen-} ]]; then
        typeset -g _herdr_recovery_seen=1
        mode=startup
    fi
    local base=$HOME/.local/state/herdr-roles/resume
    local -a pending
    pending=("$base"/"$HC_TERMINAL_ID"-*.json(N))
    if (( $#pending )) && [[ ! -e "$base/disabled" && -x @HR@ ]]; then
        @HR@ _resume "$mode"
        # 启动的客户端正常结束后，清除其 SessionStart 新登记的记录。
        if [[ $mode == startup ]]; then
            @HR@ _resume clear
        fi
    fi
    return 0
}

add-zsh-hook precmd _herdr_recovery_prompt
add-zsh-hook preexec _herdr_recovery_flags
fi
