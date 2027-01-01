# 接入一个终端。核对与接入在同一个会话中进行，中间没有网络往返。
# 参数：终端地址、本机所见身份的 SHA-256、访问方式。身份不符时退出，绝不按名称另找。
refuse() { printf '%s\n' "HV/1 $1" >&2; exit 1; }
# flat 把 JSON 展开为各层的键和原始值，字符串保留引号和转义，因此不同的值不会混淆。
# 随后按 want 输出：core 为 Core 的 ID，place 为终端所在的窗格，term 为终端的身份，size 为尺寸。
flat() {
    LC_ALL=C awk -v want="$1" -v address="\"$address\"" '
    function path(  i, p) {
        p = ""
        for (i = 1; i <= depth; i++) p = p "/" (kind[i] == "{" ? key[i] : count[i])
        return p
    }
    {
        s = $0
        while (s != "") {
            c = substr(s, 1, 1)
            if (c == "\"") {
                if (!match(s, /^"([^"\\]|\\.)*"/)) exit 1
            } else if (!match(s, /^[^][{},: \t\r"]+/)) {
                s = substr(s, 2)
                if (c == "{" || c == "[") { depth++; kind[depth] = c; key[depth] = ""; count[depth] = 0 }
                else if (c == "}" || c == "]") depth--
                else if (c == ",") { key[depth] = ""; count[depth]++ }
                continue
            }
            token = substr(s, 1, RLENGTH)
            s = substr(s, RLENGTH + 1)
            if (kind[depth] == "{" && key[depth] == "") key[depth] = token
            else value[path()] = token
        }
    }
    function place(  i, j, k, sp, tb, at) {
        for (i = 0; (sp = "/\"spaces\"/" i) "/\"id\"" in value; i++)
            for (j = 0; (tb = sp "/\"tabs\"/" j) "/\"id\"" in value; j++)
                for (k = 0; (at = tb "/\"terminals\"/" k) "/\"pane\"" in value; k++)
                    if (value[at "/\"terminal\""] == address) {
                        m = value[sp "/\"machine\""]
                        print (m == "" || m == "null" || m == "\"\"" ? "" : "elsewhere ") value[sp "/\"id\""], value[tb "/\"id\""], value[at "/\"pane\""]
                    }
    }
    END {
        if (want == "core") print value["/\"core\"/\"id\""]
        if (want == "place") place()
        if (want == "size") print value["/\"cols\""] ";" value["/\"rows\""]
        if (want == "term") {
            n = split("address state created_ms labels/herdr.space labels/herdr.tab foreground/pid foreground/name status/app", names, " ")
            for (i = 1; i <= n; i++) {
                p = names[i]
                sub("/", "\"/\"", p)
                print value["/\"" p "\""]
            }
            state = value["/\"status\"/\"state\""]
            print (state == "" || state == "null" || state == "\"\"" ? "idle" : "agent")
            for (i = 0; (p = "/\"foreground\"/\"argv\"/" i) in value; i++) print value[p]
        }
    }'
}
digest() {
    if command -v sha256sum >/dev/null 2>&1; then sha256sum
    elif command -v shasum >/dev/null 2>&1; then shasum -a 256
    else refuse no-hash; fi
}
address=$1
require_core
core=$(hc server status --json 2>/dev/null) || refuse no-status
app=$(herdr-app ls 2>/dev/null) || refuse no-app
term=$(hc get "$address" --json 2>/dev/null) || refuse changed
got=$(printf '%s\n' "$core" | flat core; printf '%s\n' "$app" | flat place; printf '%s\n' "$term" | flat term)
sum=$(printf %s "$got" | digest) || exit 1
[ "${sum%% *}" = "$2" ] || refuse changed
case $3 in
peek) exec hc read "$address" --lines 0 --json ;;
interact)
    printf '\036HV/1;%s\037' "$(printf '%s\n' "$term" | flat size)"
    exec hc attach "$address"
    ;;
observe)
    # 画面走标准输出，尺寸变化走标准错误。连接断开时标准输入结束，随即结束整组进程。
    printf '\036HV/1;%s\037' "$(printf '%s\n' "$term" | flat size)"
    exec 3<&0
    { hc events --terminal "$address" --json 2>/dev/null; echo 'HV/1 lost'; } >&2 </dev/null &
    { cat <&3 >/dev/null; kill 0; } >/dev/null 2>&1 &
    hc attach --observe "$address" </dev/null 2>/dev/null
    code=$?
    trap '' TERM
    kill 0
    exit "$code"
    ;;
esac
