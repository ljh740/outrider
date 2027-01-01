package cli

import (
	"strings"

	"github.com/ljh740/outrider/internal/apperr"
)

// 可带值的参数与布尔参数；未知参数一律拒绝。
var valueFlags = map[string]bool{
	"via":   true,
	"after": true, "max-wait": true, "stall": true,
	"core-id": true,
	"require": true, "optional": true,
	"state-dir": true, "project": true, "root": true, "on": true, "actor": true, "input-file": true,
	"status": true, "limit": true, "remote-bin": true, "timeout": true, "terminal": true,
}

var boolFlags = map[string]bool{"human": true, "json": true, "open": true, "self": true,
	"once": true, "yield": true, "ledger-only": true}

type parsed struct {
	pos   []string
	vals  map[string]string
	bools map[string]bool
	order []string // 出现顺序（用于转发时重建 argv）
	alias string   // --via 换成实际路由名之前的别名
}

func parseArgs(args []string) (*parsed, error) {
	p := &parsed{vals: map[string]string{}, bools: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			p.pos = append(p.pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "--") || a == "-" {
			p.pos = append(p.pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(a[2:], "=")
		switch {
		case valueFlags[name]:
			if !hasVal {
				if i+1 >= len(args) {
					return nil, apperr.Usage("--%s needs a value", name)
				}
				i++
				val = args[i]
			}
			if _, dup := p.vals[name]; dup {
				return nil, apperr.Usage("--%s given more than once", name)
			}
			p.vals[name] = val
		case boolFlags[name]:
			if hasVal {
				return nil, apperr.Usage("--%s takes no value", name)
			}
			p.bools[name] = true
		default:
			return nil, apperr.Usage("unknown option --%s", name)
		}
		p.order = append(p.order, name)
	}
	return p, nil
}

func (p *parsed) has(name string) bool {
	_, ok := p.vals[name]
	return ok || p.bools[name]
}

// argv 重建参数列表（参数在前，"--" 后为位置参数），跳过 drop 中的参数；
// 值始终作为独立元素，不拼接 shell。
func (p *parsed) argv(drop map[string]bool) []string {
	out := []string{}
	for _, name := range p.order {
		if drop[name] {
			continue
		}
		if v, ok := p.vals[name]; ok {
			out = append(out, "--"+name, v)
		} else {
			out = append(out, "--"+name)
		}
	}
	return append(append(out, "--"), p.pos...)
}
