package txn

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Expand 展开开头的 ~，并消去绝对路径中的 ..。来自用户的路径先用 Check 检查。
func Expand(path string) string {
	path = tilde(path)
	if filepath.IsAbs(path) {
		path, _ = settle(path)
	}
	return path
}

func tilde(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = home + path[1:]
		}
	}
	return path
}

// Absolute 展开 ~ 并补全相对路径，处理其中的 ..，其余链接原样保留。
func Absolute(path string) string {
	path = Expand(path)
	if !filepath.IsAbs(path) {
		if cwd, err := os.Getwd(); err == nil {
			path, _ = settle(cwd + "/" + path)
		}
	}
	return path
}

// Check 确认路径中每个 .. 之前都是存在的目录。否则系统打不开它，也说不清指向哪里，不能用来写入。
func Check(path string) error {
	path = tilde(path)
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		path = cwd + "/" + path
	}
	if _, bad := settle(path); bad != "" {
		return Problemf(textNoParent, bad)
	}
	return nil
}

// settle 按系统打开文件时的规则消去绝对路径中的 ..，之后可以放心拼接。
// 直接用 filepath.Clean 时，link/.. 得到的是链接所在的目录，而不是它指向的目录的上一级。
// bad 是 .. 之前打不开的目录，此时返回的路径留在它里面，同样打不开。
func settle(path string) (settled, bad string) {
	parts := strings.Split(path, "/")
	out := "/"
	for i, part := range parts {
		if !slices.Contains(parts[i:], "..") {
			if i == 0 {
				return path, ""
			}
			return filepath.Join(append([]string{out}, parts[i:]...)...), ""
		}
		if part != ".." {
			out = filepath.Join(out, part)
			continue
		}
		if info, err := os.Stat(out); err != nil || !info.IsDir() {
			rest := slices.DeleteFunc(slices.Clone(parts[i:]), func(p string) bool { return p == ".." })
			return filepath.Join(append([]string{out}, rest...)...), out
		}
		out = filepath.Dir(resolve(out))
	}
	return out, ""
}

// Physical 解析用户给出的路径。先跟随链接再处理 ..，与系统打开文件时一致，不要求路径存在。
//
// 已存在的部分改用磁盘上的实际名称，因此不区分大小写的文件系统上，同一目录只有一种写法。
func Physical(path string) string {
	out := "/"
	for _, part := range strings.Split(resolve(Expand(path)), "/") {
		if part == "" {
			continue
		}
		if names, err := readNames(out); err == nil && !slices.Contains(names, part) {
			if want, err := os.Lstat(filepath.Join(out, part)); err == nil {
				for _, name := range names {
					if info, err := os.Lstat(filepath.Join(out, name)); err == nil && os.SameFile(info, want) {
						part = name
						break
					}
				}
			}
		}
		out = filepath.Join(out, part)
	}
	return out
}

func readNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

// resolve 逐级跟随软链接。不存在或成环的部分保留原样。
func resolve(path string) string {
	if !strings.HasPrefix(path, "/") {
		if cwd, err := os.Getwd(); err == nil {
			path = cwd + "/" + path
		}
	}
	out, rest := "/", strings.Split(path, "/")
	for links := 0; len(rest) > 0; {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			out = filepath.Dir(out)
			continue
		}
		next := filepath.Join(out, part)
		target, err := os.Readlink(next)
		if err != nil || links == 64 {
			out = next
			continue
		}
		links++
		if strings.HasPrefix(target, "/") {
			out = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	return out
}
