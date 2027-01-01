package hv

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// 固定的 POSIX 程序。只移动位置参数，每个命令在子进程内 exec，绝不拼接、eval 用户输入。
const batchScript = `
run_one() (
    take=$1
    shift
    skip=$(($# - take))
    while [ "$take" -gt 0 ]; do
        set -- "$@" "$1"
        shift
        take=$((take - 1))
    done
    shift "$skip"
    exec "$@"
)
i=0
while [ "$#" -gt 0 ]; do
    i=$((i + 1))
    run_one "$@" || {
        code=$?
        printf '` + textBatchStopped + `\n' "$i" "$code" >&2
        exit "$code"
    }
    shift "$(($1 + 1))"
done
`

const (
	maxBatchBytes = 64 << 10
	maxBatchJobs  = 100
	maxBatchArgs  = 128
)

// exactText 确认一段合法的 JSON 能原样解析。无效的 UTF-8 和不成对的代理项会被悄悄换成替换字符。
func exactText(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	high := false // 前面紧挨着一个高位代理项
	for i := 0; i < len(data); i++ {
		low := false
		if data[i] == '\\' {
			i++
			if data[i] == 'u' {
				n, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
				i += 4
				if low = n >= 0xdc00 && n < 0xe000; low != high {
					return false
				}
				high = n >= 0xd800 && n < 0xdc00
				continue
			}
		}
		if high {
			return false
		}
	}
	return !high
}

func batchArgs(data []byte) ([]string, error) {
	var raw [][]*string // null 不是参数，不能当成空字符串
	if len(data) > maxBatchBytes || json.Unmarshal(data, &raw) != nil || !exactText(data) || len(raw) < 1 || len(raw) > maxBatchJobs {
		return nil, errors.New(textBatchInput)
	}
	var jobs [][]string
	for _, items := range raw {
		var job []string
		for _, arg := range items {
			if arg == nil {
				return nil, errors.New(textBatchInput)
			}
			job = append(job, *arg)
		}
		jobs = append(jobs, job)
	}
	args := []string{"/bin/sh", "-c", batchScript, "hv-batch"}
	for _, job := range jobs {
		if len(job) < 1 || len(job) > maxBatchArgs || job[0] == "" || job[0][0] == '-' || strings.Contains(strings.Join(job, ""), "\x00") {
			return nil, errors.New(textBatchInput)
		}
		args = append(append(args, strconv.Itoa(len(job))), job...)
	}
	return args, nil
}

// batch 整批只有一次远端调用，适用于没有标准输入的短操作。
func (a *app) batch(host string, once bool) error {
	data, err := a.input(maxBatchBytes + 1)
	if err != nil {
		return err
	}
	args, err := batchArgs(data)
	if err != nil {
		return err
	}
	return a.reuse(host, once, func(l link) error {
		return a.call(nil, "hc", append([]string{"exec", "--on", l.Name, "--"}, args...)...)
	})
}

type execOptions struct {
	cwd           string
	timeout       int
	stdin, json   bool
	outliveParent bool
}

func (a *app) exec(host string, once bool, o execOptions, argv []string) error {
	return a.reuse(host, once, func(l link) error {
		args := []string{"exec", "--on", l.Name}
		if o.cwd != "" {
			args = append(args, "--cwd", o.cwd)
		}
		args = append(args, "--timeout", strconv.Itoa(o.timeout))
		if o.stdin {
			args = append(args, "-i")
		}
		if o.json {
			args = append(args, "--json")
		}
		return a.call(os.Stdin, "hc", append(append(args, "--"), argv...)...)
	})
}

func (a *app) readFile(host string, once bool, path string) error {
	return a.reuse(host, once, func(l link) error {
		return a.call(os.Stdin, "hc", "file", "read", "--on", l.Name, "--", path)
	})
}

// terminalState 是 get 和 wait 输出的字段。
type terminalState struct {
	Address   string          `json:"address"`
	CreatedMS *int64          `json:"created_ms,omitempty"`
	State     string          `json:"state"`
	ExitCode  json.RawMessage `json:"exit_code"`
	Signal    json.RawMessage `json:"signal"`
	Cols      json.RawMessage `json:"cols,omitempty"`
	Rows      json.RawMessage `json:"rows,omitempty"`
}

// start 在远端启动一个终端运行程序，立即返回任务标识。
func (a *app) start(host string, once bool, o execOptions, argv []string) error {
	return a.reuse(host, once, func(l link) error {
		args := []string{"run", "--on", l.Name}
		if o.cwd != "" {
			args = append(args, "--cwd", o.cwd)
		}
		args = append(args, "--bg", "--json")
		if o.outliveParent {
			args = append(args, "--outlive-parent")
		}
		result := map[string]any{}
		if err := a.ask(65*time.Second, &result, "hc", append(append(args, "--"), argv...)...); err != nil {
			return err
		}
		result["host"], result["core_id"] = host, l.CoreID
		address, _ := result["address"].(string)
		var t terminalState
		err := a.ask(10*time.Second, &t, "hc", "get", address, "--json")
		if prefix, bare, _ := strings.Cut(address, "/"); err == nil {
			if prefix != l.Name || t.Address != address || t.CreatedMS == nil {
				err = errors.New(textAddressChanged)
			} else {
				result["job"] = fmt.Sprintf("%s/%s/%s@%d", host, l.CoreID, bare, *t.CreatedMS)
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, textSubmitted+"\n", clean(message(err)))
		}
		return printJSON(result)
	})
}

var jobRE = regexp.MustCompile(`^([a-zA-Z0-9_.-]+)/([a-zA-Z0-9]{8,64})/(t[a-zA-Z0-9]+)@(\d+)$`)

// follow 查看任务。标识含 Core 和创建时间，地址被重新使用时不会转到别的终端。
func (a *app) follow(action, job string, once bool) error {
	m := jobRE.FindStringSubmatch(job)
	if m == nil {
		return errors.New(textJobFormat)
	}
	host, core, address, created := m[1], m[2], m[3], m[4]
	t, _, err := a.target(host)
	if err != nil {
		return err
	}
	if t.CoreID != core {
		return errors.New(textJobCore)
	}
	return a.reuse(host, once, func(l link) error {
		if l.CoreID != core {
			return errors.New(textJobCore)
		}
		target := l.Name + "/" + address
		var t terminalState
		if err := a.ask(10*time.Second, &t, "hc", "get", target, "--json"); err != nil {
			return err
		}
		if t.Address != target || t.CreatedMS == nil || strconv.FormatInt(*t.CreatedMS, 10) != created {
			return errors.New(textJobChanged)
		}
		switch {
		case action == "get":
			return printJSON(t)
		case action == "read":
			return a.call(os.Stdin, "hc", "read", "--lines", "0", target)
		case t.State == "finished":
			t.CreatedMS, t.Cols, t.Rows = nil, nil, nil
			return printJSON(t)
		}
		return a.call(os.Stdin, "hc", "wait", target, "--json")
	})
}

func printJSON(v any) error {
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	return e.Encode(v)
}
