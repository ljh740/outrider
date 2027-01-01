package askhuman

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

type featureConfig struct {
	TelegramEnabled *bool `json:"telegram_enabled"`
}

func (e *Env) featurePath() string {
	root := e.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(root) {
		root = filepath.Join(e.home(), ".config")
	}
	return filepath.Join(root, "outrider", "config.json")
}

// TelegramEnabled 仅读取功能配置，不接触 Telegram 凭据或网络。
// 没有配置文件时视为开启；损坏配置拒绝启动服务，不能自动当作开启。
func (e *Env) TelegramEnabled() (bool, error) {
	b, err := os.ReadFile(e.featurePath())
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var c featureConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return false, fail("Outrider 功能配置损坏，请检查 config.json")
	}
	if c.TelegramEnabled == nil {
		return false, fail("功能配置缺少 telegram_enabled")
	}
	return *c.TelegramEnabled, nil
}

func (e *Env) RequireTelegram() error {
	on, err := e.TelegramEnabled()
	if err != nil {
		return err
	}
	if !on {
		return fail("Telegram 功能已关闭；handoff 台账可独立使用。需用户确认时在当前会话询问；启用命令：ask-human telegram on")
	}
	return nil
}

func (e *Env) cmdTelegramFeature(action string) (int, error) {
	if action != "on" && action != "off" && action != "status" {
		return ExitError, fail("用法：ask-human telegram on|off|status")
	}
	if action != "status" {
		path := e.featurePath()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return ExitError, err
		}
		on := action == "on"
		b, _ := json.MarshalIndent(featureConfig{TelegramEnabled: &on}, "", "  ")
		f, err := os.CreateTemp(filepath.Dir(path), ".config-*")
		if err != nil {
			return ExitError, err
		}
		defer os.Remove(f.Name())
		_, err = f.Write(append(b, '\n'))
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(f.Name(), path)
		}
		if err != nil {
			return ExitError, err
		}
	}
	on, err := e.TelegramEnabled()
	if err != nil {
		return ExitError, err
	}
	// 仅报告此入口选择的接收器路径。运行状态由 telegram-health 独立确认。
	result := map[string]any{"status": "ok", "telegram_enabled": on, "config": e.featurePath(), "handoff_enabled": true}
	if action == "status" {
		mode, err := e.runtime()
		if err != nil {
			return ExitError, err
		}
		result["runtime"] = mode
		result["runtime_source"] = "default"
		if e.Getenv("ASK_HUMAN_RUNTIME") != "" {
			result["runtime_source"] = "ASK_HUMAN_RUNTIME"
		}
	}
	e.printJSON(result)
	return 0, nil
}
