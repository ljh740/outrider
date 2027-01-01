// Package buildinfo 从当前 Go 可执行文件取得发行标识，不依赖调用目录的 Git 状态。
package buildinfo

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"runtime/debug"
	"strings"
)

const modulePath = "github.com/ljh740/outrider"

// 仅独立发行标签构建时注入。源码开发构建仍显示 Go 自身的伪版本与工作区状态。
var releaseVersion string

type Info struct {
	Component    string `json:"component,omitempty"`
	Version      string `json:"version"`
	Commit       string `json:"commit,omitempty"`
	Dirty        *bool  `json:"dirty"`
	GoVersion    string `json:"go_version,omitempty"`
	Platform     string `json:"platform,omitempty"`
	BinarySHA256 string `json:"binary_sha256,omitempty"`
}

// 正式标签和无标签的伪版本均由 Go 在构建时确定。无 VCS 数据不能声称为干净构建。
func fromBuild(b *debug.BuildInfo) Info {
	v := Info{Version: "dev", GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH}
	if b == nil {
		return v
	}
	switch name := path.Base(b.Path); name {
	case "handoff", "ask-human", "hv", "hr", "herdr-mods", "herdr-prefs":
		v.Component = name
	}
	if s := b.Main.Version; strings.HasPrefix(s, "v") && len(s) > 1 {
		v.Version = s[1:]
	}
	for _, s := range b.Settings {
		switch s.Key {
		case "vcs.revision":
			v.Commit = s.Value
		case "vcs.modified":
			if s.Value == "true" || s.Value == "false" {
				dirty := s.Value == "true"
				v.Dirty = &dirty
			}
		}
	}
	if releaseVersion != "" && v.Component != "" && v.Commit != "" && v.Dirty != nil && !*v.Dirty {
		v.Version = releaseVersion
	}
	return v
}

// VerifyComponent 只读检查 file 是否为本项目编译的指定组件，不执行该文件。
// 脚本和其他组件都会被拒绝。
func VerifyComponent(file, component string) error {
	fi, err := os.Stat(file)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s 不是普通文件", file)
	}
	b, err := buildinfo.ReadFile(file)
	if err != nil {
		return fmt.Errorf("%s 不是独立的 %s 程序：%w", file, component, err)
	}
	if want := modulePath + "/cmd/" + component; b.Path != want {
		return fmt.Errorf("%s 不是独立的 %s 程序（实际为 %s）", file, component, b.Path)
	}
	return nil
}

func Current() Info {
	b, _ := debug.ReadBuildInfo()
	return fromBuild(b)
}

// 仅显式版本查询计算整份二进制的摘要；MCP 握手只取构建标识。
func Fingerprint() (Info, error) {
	info := Current()
	path, err := os.Executable()
	if err != nil {
		return info, err
	}
	f, err := os.Open(path)
	if err != nil {
		return info, err
	}
	defer f.Close()
	// 替换安装后，不能把不同提交或不同工具链的摘要附在旧进程上。
	b, err := buildinfo.Read(f)
	if err != nil {
		return info, err
	}
	disk := fromBuild(b)
	if disk.Component != info.Component || disk.Version != info.Version || disk.Commit != info.Commit || b.GoVersion != info.GoVersion {
		return info, fmt.Errorf("executable changed during version check")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return info, err
	}
	info.BinarySHA256 = hex.EncodeToString(h.Sum(nil))
	return info, nil
}
