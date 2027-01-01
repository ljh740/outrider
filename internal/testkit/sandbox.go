package testkit

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Build 编译 dir 中的命令，返回可执行文件。args 是附加的编译参数。
func Build(name, dir string, race bool, args ...string) (string, error) {
	file := filepath.Join(Dir, "build", name)
	args = append([]string{"build", fmt.Sprint("-race=", race), "-o", file}, args...)
	c := exec.Command("go", append(args, dir)...)
	c.Env = append(os.Environ(), Env())
	if !race {
		c.Env = append(c.Env, "CGO_ENABLED=0")
	}
	if out, err := c.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w %s", err, out)
	}
	return file, nil
}

// Sandbox 是一个用例的隔离环境，其中的 HOME、状态目录和临时目录都是空的。
type Sandbox struct {
	*testing.T
	Root, Home string
	Env        []string
}

func NewSandbox(t *testing.T) *Sandbox {
	t.Helper()
	root, mark := NewRoot(t)
	s := &Sandbox{T: t, Root: root, Home: root + "/home"}
	s.OK(os.MkdirAll(s.Home, 0o700))
	s.OK(os.Mkdir(root+"/tmp", 0o700))
	s.Env = []string{"HOME=" + s.Home, "TMPDIR=" + root + "/tmp", "PATH=/usr/bin:/bin", "LC_ALL=en_US.UTF-8", "GORACE=atexit_sleep_ms=0", mark}
	return s
}

func (s *Sandbox) OK(err error) {
	s.Helper()
	if err != nil {
		s.Fatal(err)
	}
}

// Result 是一条命令的结果。
type Result struct {
	Code     int
	Out, Err string
}

// Run 执行命令，不检查退出码。env 覆盖同名的变量。
func (s *Sandbox) Run(env []string, argv ...string) Result {
	s.Helper()
	c := exec.Command(argv[0], argv[1:]...)
	var out, errs bytes.Buffer
	c.Dir, c.Env, c.Stdout, c.Stderr = s.Home, append(s.Env[:len(s.Env):len(s.Env)], env...), &out, &errs
	err := c.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		s.Fatal(err)
	}
	if left, _ := os.ReadDir(s.Root + "/tmp"); len(left) > 0 {
		s.Fatal(argv, " 留下了临时文件 ", left)
	}
	if strings.Contains(errs.String(), "goroutine ") || strings.Contains(errs.String(), "Traceback") {
		s.Fatal(errs.String())
	}
	return Result{c.ProcessState.ExitCode(), out.String(), errs.String()}
}

// Put 写入文件，缺少的目录一并建立。
func (s *Sandbox) Put(path, text string) string {
	s.Helper()
	s.OK(os.MkdirAll(filepath.Dir(path), 0o755))
	s.OK(os.WriteFile(path, []byte(text), 0o644))
	return path
}

func (s *Sandbox) Get(path string) string {
	s.Helper()
	data, err := os.ReadFile(path)
	s.OK(err)
	return string(data)
}

// Files 列出目录中的全部文件及其内容，链接以目标表示。
func (s *Sandbox) Files(dir string) map[string]string {
	s.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.Type()&fs.ModeSymlink != 0 {
			to, err := os.Readlink(path)
			out[rel] = "-> " + to
			return err
		}
		data, err := os.ReadFile(path)
		out[rel] = string(data)
		return err
	})
	if !errors.Is(err, fs.ErrNotExist) {
		s.OK(err)
	}
	return out
}
