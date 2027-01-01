package outrider_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// 测试程序以 gh 为名启动时充当假的 gh。
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "gh" {
		if err := fakeGH(os.Getenv("FAKE"), os.Getenv("FAIL"), os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "fake:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type releaseRow struct {
	ID     int    `json:"id"`
	Tag    string `json:"tag_name"`
	Target string `json:"target_commitish"`
	Name   string `json:"name"`
	Body   string `json:"body"`
	Draft  bool   `json:"draft"`
	Latest string `json:"make_latest"`
}

type assetRow struct {
	ID      int
	Release string
	Name    string
	Size    int
	State   string
}

func (a assetRow) String() string { return fmt.Sprint(a.ID, " ", a.Name, " ", a.Size, " ", a.State) }

// fakeGH 只实现 release.sh 用到的调用，状态放在 dir，fail 指定在哪一步出错。不联网。
func fakeGH(dir, fail string, args []string) error {
	if os.Getenv("GH_REPO") != "ljh740/outrider" || os.Getenv("GH_TOKEN") != "fake" || args[0] != "api" {
		return errors.New("参数或环境不符")
	}
	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	var rows []releaseRow
	var assets []assetRow
	for file, v := range map[string]any{"releases.json": &rows, "assets.json": &assets} {
		if data, err := os.ReadFile(dir + "/" + file); err == nil {
			must(json.Unmarshal(data, v))
		}
	}
	save := func(file string, v any) {
		data, err := json.Marshal(v)
		must(err)
		must(os.WriteFile(dir+"/"+file, data, 0o600))
	}
	flagged := func(name string) bool { _, err := os.Stat(dir + "/" + name); return err == nil }
	flag := func(name string) { must(os.WriteFile(dir+"/"+name, nil, 0o600)) }

	var method, path, source, jq string
	fields := map[string]any{}
	for args = args[1:]; len(args) > 0; args = args[1:] {
		next := func() string { args = args[1:]; return args[0] }
		switch arg := args[0]; arg {
		case "-X":
			method = next()
		case "-H":
			next()
		case "--input":
			source = next()
		case "--jq":
			jq = next()
		case "--paginate":
		case "-f", "-F":
			key, value, _ := strings.Cut(next(), "=")
			fields[key] = value
			if file, ok := strings.CutPrefix(value, "@"); arg == "-F" && ok {
				data, err := os.ReadFile(file)
				must(err)
				fields[key] = string(data)
			} else if arg == "-F" {
				var v any
				must(json.Unmarshal([]byte(value), &v))
				fields[key] = v
			}
		default:
			path = arg
		}
	}
	// update 把收到的字段写入一个 Release。
	update := func(r *releaseRow) {
		data, err := json.Marshal(fields)
		must(err)
		must(json.Unmarshal(data, r))
	}
	one := func(id string) *releaseRow {
		i := slices.IndexFunc(rows, func(r releaseRow) bool { return strconv.Itoa(r.ID) == id })
		return &rows[i]
	}
	path, upload := strings.CutPrefix(path, "https://uploads.github.com/")
	path = strings.TrimPrefix(path, "repos/ljh740/outrider/")
	parts := strings.Split(strings.ReplaceAll(path, "?", "/"), "/")
	switch {
	case strings.HasPrefix(path, "commits/tags/"):
		if fail == "tag" {
			return errors.New("tag")
		}
		if fail == "moved" || flagged("moved") {
			fmt.Println(strings.Repeat("f", 40))
		} else {
			fmt.Println(os.Getenv("COMMIT"))
		}
	case strings.HasPrefix(path, "releases?"):
		if fail == "list" {
			return errors.New("list")
		}
		for _, r := range rows {
			if strings.Contains(jq, strconv.Quote(r.Tag)) {
				fmt.Println(r.ID)
			}
		}
	case path == "releases":
		if fail == "create" {
			return errors.New("create")
		}
		r := releaseRow{ID: 100 + len(rows)}
		update(&r)
		save("releases.json", append(rows, r))
		fmt.Println(r.ID)
	case upload:
		_, name, _ := strings.Cut(path, "name=")
		if fail == "upload" && len(assets) == 1 {
			return errors.New("upload")
		}
		if fail == "upload-partial" && len(assets) == 1 {
			save("assets.json", append(assets, assetRow{600, parts[1], name, 0, "starter"}))
			return errors.New("upload")
		}
		data, err := os.ReadFile(source)
		must(err)
		a := assetRow{500 + len(assets), parts[1], name, len(data), "uploaded"}
		if fail == "corrupt" {
			data = []byte(strings.Repeat("x", len(data)))
		}
		must(os.WriteFile(fmt.Sprint(dir, "/", a.ID), data, 0o600))
		if fail == "short" {
			a.Size--
		}
		// 上传期间别人的改动。
		if assets = append(assets, a); len(assets) == 2 {
			switch fail {
			case "moved-later":
				flag("moved")
			case "body":
				one(parts[1]).Body = "other instructions"
			case "appended":
				assets = append(assets, assetRow{700, parts[1], "maintainer.txt", 1, "uploaded"})
			case "replaced":
				assets[0].ID = 700
			case "renamed":
				r := one(parts[1])
				r.Tag, r.Name = "other", "theirs"
				rows = append(rows, releaseRow{ID: 200, Tag: os.Getenv("TAG"), Name: "mine", Draft: true})
			}
			save("releases.json", rows)
		}
		save("assets.json", assets)
		if fail == "upload-lost" && len(assets) == 2 {
			return errors.New("timeout")
		}
		fmt.Println(a)
	case strings.HasPrefix(path, "releases/assets/"):
		if fail == "download" {
			return errors.New("download")
		}
		data, err := os.ReadFile(dir + "/" + parts[2])
		must(err)
		os.Stdout.Write(data)
		if fail == "removed" && len(assets) == 4 {
			save("assets.json", assets[1:])
		}
	case strings.Contains(path, "/assets?"):
		for _, a := range assets {
			if a.Release == parts[1] {
				fmt.Println(a)
			}
		}
	case method == "PATCH":
		r := one(parts[1])
		if fail == "state" {
			flag("denied")
		}
		if fail == "publish" || fail == "delete" || fail == "state" {
			return errors.New("publish")
		}
		update(r)
		if fail == "body-after" {
			r.Body = "other instructions"
		}
		save("releases.json", rows)
		if fail == "publish-lost" {
			return errors.New("timeout")
		}
		if fail == "after" {
			save("assets.json", assets[1:])
		}
	case method == "DELETE":
		if fail == "delete" {
			return errors.New("delete")
		}
		save("releases.json", slices.DeleteFunc(rows, func(r releaseRow) bool { return strconv.Itoa(r.ID) == parts[1] }))
	case fail == "state" && flagged("denied"):
		return errors.New("state")
	case jq == ".body":
		// GitHub 保存后换行可能变成 CRLF，末尾的空行也可能不同。
		fmt.Println(strings.ReplaceAll(strings.TrimSpace(one(parts[1]).Body), "\n", "\r\n"))
	default:
		r := one(parts[1])
		fmt.Println(r.Draft, r.Tag, r.Name)
	}
	return nil
}
