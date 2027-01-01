package hr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ljh740/outrider/internal/hcrun"
)

// 本机首个 Tab 中执行 hr 时，把 Space 的创建目录同步为该终端当前所在的目录。

// document 读写 core 中保存的 App 布局。
func document(method string, params map[string]any) (map[string]any, error) {
	params["name"] = "herdr-app"
	request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	res, err := hcrun.Exec{Timeout: 5 * time.Second}.Run(context.Background(), "hc", []string{"connect"}, append(request, '\n'))
	if err != nil {
		return nil, err
	}
	var reply struct {
		ID     int             `json:"id"`
		Error  json.RawMessage `json:"error"`
		Result map[string]any  `json:"result"`
	}
	d := json.NewDecoder(bytes.NewReader(prune(res.Stdout, reflect.TypeOf(reply))))
	d.UseNumber() // 原样保留布局中的数字
	if res.Code != 0 || d.Decode(&reply) != nil || reply.ID != 1 || reply.Error != nil || reply.Result == nil {
		return nil, problemf(textDocFailed, method)
	}
	return reply.Result, nil
}

// syncCaller 是需要同步的调用者，全部字段相同才算没有变化。
type syncCaller struct {
	space, tab, address string
	createdMS           int64
	old, cwd            string
}

// firstCaller 返回首个 Tab 的调用者。不需要同步时为空。
func firstCaller() (syncCaller, error) {
	p, err := locate("")
	if err != nil {
		return syncCaller{}, err
	}
	// 终端的 cwd 是启动目录，只信任前台进程当前所在的目录。
	cwd := p.actor.Foreground.Cwd
	if p.space.remote() || strings.Contains(p.actor.Address, "/") || p.space.Tabs[0].ID != p.tab.ID || len(p.tab.Terminals) != 1 ||
		!filepath.IsAbs(cwd) || !isDir(cwd) || p.space.Folder == cwd {
		return syncCaller{}, nil
	}
	return syncCaller{p.space.ID, p.tab.ID, p.actor.Address, p.actor.CreatedMS, p.space.Folder, cwd}, nil
}

// leaves 列出布局节点中的终端。
func leaves(node any) (out []string) {
	m, _ := node.(map[string]any)
	if content, ok := m["content"].(map[string]any); ok {
		if t, ok := content["terminal"].(string); ok {
			out = append(out, t)
		}
	}
	children, _ := m["children"].([]any)
	for _, c := range children {
		out = append(out, leaves(c)...)
	}
	return out
}

func syncFolder() error {
	c, err := firstCaller()
	if err != nil || c.space == "" {
		return err
	}
	snapshot, err := document("doc.get", map[string]any{})
	if err != nil {
		return err
	}
	value, _ := snapshot["value"].(map[string]any)
	number, _ := snapshot["version"].(json.Number)
	version, err := number.Int64()
	spaces, _ := value["spaces"].([]any)
	var target map[string]any
	for _, s := range spaces {
		if m, _ := s.(map[string]any); text(m, "id") == c.space {
			if target != nil {
				target = nil
				break
			}
			target = m
		}
	}
	if err != nil || target == nil {
		return problem(textDocUnsure)
	}
	tabs, _ := target["tabs"].([]any)
	var first map[string]any
	if len(tabs) > 0 {
		first, _ = tabs[0].(map[string]any)
	}
	again, err := firstCaller()
	if err != nil {
		return err
	}
	if text(first, "id") != c.tab || !slices.Equal(leaves(first["root"]), []string{c.address}) || text(target, "folder") != c.old || again != c {
		return problem(textDocMoved)
	}
	if err := backupFolder(c, version); err != nil {
		return err
	}
	target["folder"] = c.cwd
	saved, err := document("doc.set", map[string]any{"version": version, "value": value})
	if err != nil {
		return err
	}
	if got, _ := saved["version"].(json.Number); got != json.Number(sprintf("%d", version+1)) {
		return problem(textDocUnknown)
	}
	// App 异步接收 core 的文档事件，只轮询回读，不重发写入。
	for _, delay := range []time.Duration{0, 50, 150, 300, 500} {
		time.Sleep(delay * time.Millisecond)
		spaces, err := listSpaces()
		if err != nil {
			return err
		}
		if slices.ContainsFunc(spaces, func(s *space) bool { return s.ID == c.space && s.Folder == c.cwd }) {
			return nil
		}
	}
	return problem(textDocUnread)
}

// backupFolder 仅保存回滚单个字段所需的数据，不落盘其他会话的布局或参数。
func backupFolder(c syncCaller, version int64) error {
	dir := filepath.Join(stateDir(), "folders")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, sprintf("%d-*.json", version))
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(map[string]any{"space": c.space, "before": c.old, "after": c.cwd, "version": version})
	return errors.Join(err, f.Sync(), f.Close())
}

// autoSync 在本机的普通调用前同步。失败只提醒，不影响后续操作。
func autoSync() {
	if err := syncFolder(); err != nil {
		warn(textSyncFailed, err)
	}
}
