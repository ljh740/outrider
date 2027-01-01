// Package localconfig 只读设备级配置，仓库中的文件不能开启跨机连接。
package localconfig

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/strictjson"
)

func Read(getenv func(string) string, file string, out any) (bool, error) {
	dir := getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		home := getenv("HOME")
		if !filepath.IsAbs(home) {
			return false, apperr.Invalid("absolute HOME or XDG_CONFIG_HOME required")
		}
		dir = filepath.Join(home, ".config")
	}
	path := filepath.Join(dir, "outrider", file)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		return false, apperr.Permission("%s must be an owned regular file not writable by group or others", file)
	}
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !os.SameFile(info, st) {
		return false, apperr.Permission("%s changed while opening", file)
	}
	if err := strictjson.DecodeLimit(f, out, 256<<10); err != nil {
		return false, apperr.Invalid("%s: %s", file, err)
	}
	return true, nil
}
