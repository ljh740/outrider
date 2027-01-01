package askhuman

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/bridgewire"
)

// ReceiverRoleEnv 让同一二进制以接收器身份运行（容器内与本地接收器子进程）。
// 宿主 CLI 调用接收器时使用接收器的 argv（/ask-human <cmd> [timeout]），不会递归回到宿主命令。
const ReceiverRoleEnv = "ASK_HUMAN_ROLE"

func (e *Env) telegramDir() string {
	if d := e.Getenv("ASK_HUMAN_TELEGRAM_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(e.home(), ".config/ask-human-telegram")
}

func (e *Env) runtime() (string, error) {
	v := e.Getenv("ASK_HUMAN_RUNTIME")
	if v == "" {
		v = "docker"
	}
	if v != "docker" && v != "local" {
		return "", fail("ASK_HUMAN_RUNTIME 必须为 docker 或 local")
	}
	return v, nil
}

func (e *Env) localBinary() string {
	if b := e.Getenv("ASK_HUMAN_LOCAL_BIN"); b != "" {
		return b
	}
	return e.Exe
}

// localEnvironment 继承当前环境，补齐本地接收器的数据与凭据路径。
func (e *Env) localEnvironment() []string {
	env := map[string]string{}
	var order []string
	for _, kv := range e.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if _, ok := env[k]; !ok {
			order = append(order, k)
		}
		env[k] = v
	}
	set := func(k, v string) {
		if _, ok := env[k]; !ok {
			order = append(order, k)
		}
		env[k] = v
	}
	setDefault := func(k, v string) {
		if env[k] == "" {
			set(k, v)
		}
	}
	dir := e.telegramDir()
	setDefault("ASK_HUMAN_DATA", filepath.Join(e.home(), ".local/share/ask-human-telegram"))
	set("ASK_HUMAN_TOKEN_FILE", filepath.Join(dir, "bot-token"))
	set("ASK_HUMAN_IDENTITY_FILE", filepath.Join(dir, "identity.json"))
	if _, err := os.Stat(filepath.Join(dir, "api-token")); err == nil {
		setDefault("ASK_HUMAN_HTTP_ADDR", "127.0.0.1:18765")
		set("ASK_HUMAN_API_TOKEN_FILE", filepath.Join(dir, "api-token"))
		set("ASK_HUMAN_BRIDGE_TOKEN_FILE", filepath.Join(dir, "bridge-token"))
	}
	set(ReceiverRoleEnv, "receiver")
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+env[k])
	}
	return out
}

// telegramResult 调用接收器；不转发子进程 stderr，避免泄漏宿主环境细节。
func (e *Env) telegramResult(command string, payload any, timeout *int) (any, int, error) {
	mode, err := e.runtime()
	if err != nil {
		return nil, ExitError, err
	}
	var c Cmd
	if mode == "local" {
		c = Cmd{Name: e.localBinary(), Args: []string{command}, Env: e.localEnvironment()}
	} else {
		args := []string{"exec"}
		if payload != nil {
			args = append(args, "-i")
		}
		c = Cmd{Name: "docker", Args: append(args, "ask-human-telegram", "/ask-human", command)}
	}
	t := 0
	if timeout != nil {
		t = *timeout
		c.Args = append(c.Args, strconv.Itoa(t))
	}
	if payload != nil {
		c.Stdin, _ = json.Marshal(payload)
	}
	c.Timeout = time.Duration(t+65) * time.Second
	res, err := e.Run(context.Background(), c)
	if errors.Is(err, errNotFound) {
		if mode == "local" {
			return nil, ExitError, fail("本地程序未构建，请运行 ./build.sh local 或设置 ASK_HUMAN_LOCAL_BIN")
		}
		return nil, ExitError, fail("找不到 docker 命令")
	}
	var out any
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(res.Stdout))
		dec.UseNumber()
		err = dec.Decode(&out)
	}
	if err != nil {
		if mode == "local" {
			return nil, ExitError, fail("本地 Telegram 接收器不可用，请检查 telegram-serve 输出")
		}
		return nil, ExitError, fail("Telegram 容器不可用；请检查 docker compose ps/logs")
	}
	code := res.Code
	if code < 0 || code > 3 {
		code = ExitError
	}
	return out, code, nil
}

func (e *Env) telegramCall(command string, payload any, timeout *int) (int, error) {
	out, code, err := e.telegramResult(command, payload, timeout)
	if err != nil {
		return ExitError, err
	}
	e.printJSON(out)
	return code, nil
}

// telegramHealth 除连接外还核对接收器与本程序的协议号。
func (e *Env) telegramHealth() (int, error) {
	out, code, err := e.telegramResult("health", nil, nil)
	if err != nil {
		return ExitError, err
	}
	if v := obj(out)["protocol"]; code == 0 && !bridgewire.CurrentProtocol(fmt.Sprint(v)) {
		return ExitError, bridgewire.ErrVersion
	}
	e.printJSON(out)
	return code, nil
}

func (e *Env) printJSON(v any) {
	e.Stdout.Write(append(marshal(v), '\n'))
}

func (e *Env) cmdTelegramServe() (int, error) {
	mode, err := e.runtime()
	if err != nil {
		return ExitError, err
	}
	if mode != "local" {
		return ExitError, fail("本地启动请设置 ASK_HUMAN_RUNTIME=local；Docker 模式请使用 Compose")
	}
	code, err := e.Spawn(Cmd{Name: e.localBinary(), Args: []string{"serve"}, Env: e.localEnvironment()})
	if errors.Is(err, errNotFound) {
		return ExitError, fail("本地程序未构建，请运行 ./build.sh local 或设置 ASK_HUMAN_LOCAL_BIN")
	}
	if err != nil || code != 0 {
		return ExitError, nil
	}
	return 0, nil
}

var botTokenRe = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]+$`)

// writeJSONFile 原子写入 0600 文件。
func writeJSONFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	tmp := strings.TrimSuffix(path, filepath.Ext(path)) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (e *Env) cmdTelegramSetup() (int, error) {
	if e.IsTTY == nil || !e.IsTTY() {
		return ExitError, fail("请在本机交互终端运行 telegram-setup，Token 使用隐藏输入")
	}
	dir := e.telegramDir()
	if _, err := os.Stat(filepath.Join(dir, "bot-token")); err == nil {
		return ExitError, fail("已有 Telegram 凭据；不自动覆盖，请先确认是否需要轮换")
	}
	token, err := e.ReadSecret("Bot Token（隐藏输入）：")
	if err != nil {
		return ExitError, fail(err.Error())
	}
	user, err := e.ReadLine("你的 Telegram 数字 user_id（私聊 ID 相同）：")
	if err != nil {
		return ExitError, fail("无法读取输入")
	}
	token, user = strings.TrimSpace(token), strings.TrimSpace(user)
	uid, convErr := strconv.ParseInt(user, 10, 64)
	if !botTokenRe.MatchString(token) || convErr != nil || uid <= 0 || strings.ContainsAny(user, "+-") {
		return ExitError, fail("Token 格式或数字 user_id 无效")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ExitError, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return ExitError, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "bot-token"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ExitError, err
	}
	_, werr := f.WriteString(token)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return ExitError, werr
	}
	if err := writeJSONFile(filepath.Join(dir, "identity.json"), map[string]int64{"user_id": uid, "chat_id": uid}); err != nil {
		return ExitError, err
	}
	e.Stdout.Write([]byte("凭据已保存。请先私聊 Bot 发送 /start，再启动所选运行模式的接收器并运行 telegram-health。\n"))
	return 0, nil
}

var requestIDRe = regexp.MustCompile(`^tg_[0-9a-f]{12}$`)

func (e *Env) cmdRequest(title, detail, agent string, ttl int) (int, error) {
	src := FormatSource(e.Identity(agent))
	return e.telegramCall("request", map[string]any{"title": title, "detail": detail, "source": src, "ttl": ttl}, nil)
}

func (e *Env) cmdWait(id string, timeout int) (int, error) {
	if !requestIDRe.MatchString(id) || timeout < 0 {
		return ExitError, fail("请求 ID 或 timeout 无效")
	}
	return e.telegramCall("wait", map[string]any{"request_id": id}, &timeout)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// ReadSecretWith 关闭回显后读取一行；无法保存或关闭回显时拒绝读取（不允许明文回显凭据），
// 结束后恢复原终端设置（stty -g 保存的状态），而不是固定打开回显。
func ReadSecretWith(prompt string, stty func(args ...string) (string, error), readLine func(string) (string, error)) (string, error) {
	saved, err := stty("-g")
	saved = strings.TrimSpace(saved)
	if err != nil || saved == "" || strings.ContainsAny(saved, " \t\n") {
		return "", errors.New("无法读取终端设置，拒绝明文输入凭据")
	}
	if _, err := stty("-echo"); err != nil {
		stty(saved)
		return "", errors.New("无法关闭终端回显，拒绝明文输入凭据")
	}
	defer stty(saved)
	return readLine(prompt)
}
