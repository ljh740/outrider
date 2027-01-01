package hr

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/ljh740/outrider/guides"
	"github.com/ljh740/outrider/internal/txn"
)

// 角色卡的位置：项目自己的卡优先，其次是用户改过的本机卡，最后是随程序发布的卡。
// 项目卡通常只写项目特有的要求，因此同名的内置卡也一起列出，排在后面。

const commonCard = "common"

// guidesDir 是内置的技能、角色卡和规则在本机的位置。按内容区分，程序更新后换成新目录，已打开的会话仍能读旧的。
var guidesDir = sync.OnceValue(func() string {
	base := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(base) {
		base = filepath.Join(homeDir(), ".local/share")
	}
	base = txn.Expand(base)
	sum := sha256.New()
	fs.WalkDir(guides.Files, ".", func(path string, d fs.DirEntry, _ error) error {
		if !d.IsDir() {
			data := builtin(path)
			fmt.Fprintln(sum, path, len(data))
			sum.Write(data)
		}
		return nil
	})
	return filepath.Join(base, "outrider", "guides-"+hex.EncodeToString(sum.Sum(nil))[:16])
})

func builtin(path string) []byte {
	data, err := guides.Files.ReadFile(path)
	if err != nil {
		panic(err)
	}
	return data
}

// writeGuides 让 guidesDir 中的文件与程序内的一致，返回该目录。需要给出其中的路径时才调用。
// 目录和其中各级都不能是软链接，否则会写到用户自己的文件里。
func writeGuides() (string, error) {
	dir := guidesDir()
	if err := fillGuides(dir); err != nil {
		return "", problemf(textGuides, dir, err)
	}
	return dir, nil
}

func fillGuides(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	// 之后都在打开的目录中操作，目录再被换掉也不会写到别处。
	opened, err := root.Stat(".")
	if err != nil {
		return err
	}
	if now, err := os.Lstat(dir); err != nil || !os.SameFile(now, opened) {
		return problemf(textGuidesLink, dir)
	}
	return fs.WalkDir(guides.Files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		have, err := root.Lstat(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if d.IsDir() {
			if err != nil {
				if err = root.Mkdir(path, 0o755); !errors.Is(err, fs.ErrExist) {
					return err
				}
				have, err = root.Lstat(path) // 另一个 hr 同时写出
			}
			if err != nil || !have.IsDir() {
				return problemf(textGuidesLink, filepath.Join(dir, path))
			}
			return nil
		}
		want := builtin(path)
		if err == nil && have.Mode().IsRegular() {
			if data, err := root.ReadFile(path); err == nil && bytes.Equal(data, want) {
				return nil
			}
		}
		temp := filepath.Join(filepath.Dir(path), ".new-"+rand.Text())
		f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, err = f.Write(want)
		if err = errors.Join(err, f.Chmod(0o644), f.Close()); err == nil {
			err = root.Rename(temp, path)
		}
		if err != nil {
			root.Remove(temp)
		}
		return err
	})
}

// builtinRules 是启动、复用、等待和任命的通用规则，与 outrider 技能中的是同一份。
func builtinRules() string { return filepath.Join(guidesDir(), "skill/references/roles.md") }

// cardNames 列出内置的角色卡，包括共同约定，不含介绍。
func cardNames() (out []string) {
	list, _ := guides.Files.ReadDir("cards")
	for _, e := range list {
		if name := strings.TrimSuffix(e.Name(), ".md"); plainRole.MatchString(name) {
			out = append(out, name)
		}
	}
	return out
}

func builtinCard(name string) []byte { return builtin("cards/" + name + ".md") }

var plainRole = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// 角色卡的来源。
const (
	fromProject = "project"
	fromUser    = "user"
	fromBuiltin = "builtin"
)

type cardPlace struct{ source, dir string }

func cardPlaces(folder string) []cardPlace {
	return []cardPlace{{fromProject, filepath.Join(folder, "roles")}, {fromUser, beside("cards")}, {fromBuiltin, filepath.Join(guidesDir(), "cards")}}
}

// borrowed 在通用角色的卡实际是另一个通用角色的卡时，返回那张的文件名，读了会当成别的角色。
//
// 链接指向以另一张卡命名的文件、任一位置的另一张卡，或内容就是另一张内置卡，都算。自定义角色沿用某张卡不算。
func borrowed(path, folder string) string {
	real, err := filepath.EvalSymlinks(path)
	own := filepath.Base(path)
	if err != nil || filepath.Base(real) == own {
		return ""
	}
	names := cardNames()
	if !slices.Contains(names, strings.TrimSuffix(own, ".md")) {
		return ""
	}
	data, _ := os.ReadFile(real) // 读不到时由实际采用这张卡的一方报告
	for _, name := range names {
		file := name + ".md"
		if file == own {
			continue
		}
		if filepath.Base(real) == file || bytes.Equal(data, builtinCard(name)) ||
			slices.ContainsFunc(cardPlaces(folder), func(p cardPlace) bool { return realPath(filepath.Join(p.dir, file)) == real }) {
			return file
		}
	}
	return ""
}

// findCard 返回采用的卡，没有时来源为空。因指向别的卡而没有采用的文件记入 ignored，需要告诉用户。
// 排在已采用的卡后面的位置本来就用不到，不检查。
func findCard(name, folder string) (source, path string, ignored []string) {
	for _, p := range cardPlaces(folder) {
		path := filepath.Join(p.dir, name+".md")
		if p.source == fromBuiltin {
			if !slices.Contains(cardNames(), name) {
				break
			}
		} else if !isFile(path) {
			continue
		} else if other := borrowed(path, folder); other != "" {
			ignored = append(ignored, sprintf(textCardIgnored, path, other))
			continue
		} else if p.source == fromUser && cardSuperseded(name, path) {
			continue // 安装后没有改过、又已过期的卡，不挡住随程序更新的内置卡
		}
		return p.source, path, ignored
	}
	return "", "", ignored
}

type cardSet struct {
	source  string
	paths   []string
	ignored []string
}

// cardsFor 返回该角色的卡和共同约定，排在前面的优先。没有卡的自定义角色为空，沿用原有规则。
func cardsFor(target, folder string) (cardSet, error) {
	name := baseName(target)
	if name == commonCard || !plainRole.MatchString(name) {
		return cardSet{}, nil
	}
	source, path, ignored := findCard(name, folder)
	if source == "" {
		return cardSet{}, nil
	}
	commonSource, commonPath, more := findCard(commonCard, folder)
	out := cardSet{source: source, paths: []string{path, commonPath}, ignored: append(ignored, more...)}
	for _, used := range []struct{ source, name string }{{source, name}, {commonSource, commonCard}} {
		if used.source == fromProject && slices.Contains(cardNames(), used.name) {
			out.paths = append(out.paths, filepath.Join(guidesDir(), "cards", used.name+".md"))
		}
	}
	_, err := writeGuides()
	return out, err
}

func cardCommand(args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return fail(problem(textCardUsage))
	}
	// 角色卡随代码走，因此用当前 worktree，不换成主仓库。
	cwd, err := os.Getwd()
	if err != nil {
		return fail(err)
	}
	found, err := cardsFor(args[0], worktree(cwd))
	if err != nil {
		return fail(err)
	}
	if len(found.paths) == 0 {
		names := slices.DeleteFunc(cardNames(), func(n string) bool { return n == commonCard })
		return fail(problemf(textNoCard, args[0], strings.Join(names, "、"), baseName(args[0])))
	}
	printJSON(struct {
		Role    string   `json:"role"`
		Source  string   `json:"source"`
		Cards   []string `json:"cards"`
		Ignored []string `json:"ignored,omitempty"`
		Next    string   `json:"next"`
	}{args[0], found.source, found.paths, found.ignored, textCardNext})
	return 0
}

// cardSuperseded 报告本机的卡没有改过，但已落后于随程序发布的卡。无法判断时按用户自己的卡处理。
func cardSuperseded(name, path string) bool {
	data, err := os.ReadFile(path)
	saved, _, loadErr := loadSetup(setupStore())
	if err != nil || loadErr != nil {
		return false
	}
	r := saved.Records.get(cardKey(name, txn.Physical(path)))
	return r != nil && txn.Digest(data) == r.New && !bytes.Equal(data, builtinCard(name))
}
