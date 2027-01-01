// Package route 管理显式申请的短期 Herdr 机器连接。既有路由一律只借用。
package route

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/ljh740/outrider/internal/apperr"
	"github.com/ljh740/outrider/internal/hcrun"
	"github.com/ljh740/outrider/internal/localconfig"
)

var (
	nameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)
	coreRE = regexp.MustCompile(`^[a-zA-Z0-9]{8,64}$`)
)

type Target struct {
	CoreID   string   `json:"core_id"`
	SSHHost  string   `json:"ssh_host"`
	Projects []string `json:"projects"`
}

// UnmarshalJSON 只认原样的键名。默认的解析不区分大小写，会让另一组键改变授信的对象。
func (t *Target) UnmarshalJSON(data []byte) error {
	return exact(data, map[string]any{"core_id": &t.CoreID, "ssh_host": &t.SSHHost, "projects": &t.Projects})
}

// exact 把 JSON 对象的各个键写入对应的变量，拒绝其他键。
func exact(data []byte, to map[string]any) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for key, raw := range fields {
		v, ok := to[key]
		if !ok {
			return fmt.Errorf("unknown field %q", key)
		}
		if err := json.Unmarshal(raw, v); err != nil {
			return err
		}
	}
	return nil
}

func Lookup(getenv func(string) string, key, project string) (Target, error) {
	var raw json.RawMessage
	var schema int
	var routes map[string]Target
	ok, err := localconfig.Read(getenv, "routes.json", &raw)
	if err != nil {
		return Target{}, err
	}
	if ok {
		if err := exact(raw, map[string]any{"schema": &schema, "routes": &routes}); err != nil {
			return Target{}, apperr.Invalid("routes.json: %s", err)
		}
	}
	t := routes[key]
	if !ok || schema != 1 || !nameRE.MatchString(key) || !coreRE.MatchString(t.CoreID) || !nameRE.MatchString(t.SSHHost) {
		return Target{}, apperr.Invalid("unknown or invalid alias in routes.json")
	}
	if project != "" && (!nameRE.MatchString(project) || !slices.Contains(t.Projects, project)) {
		return Target{}, apperr.Permission("project is not allowed on this route")
	}
	return t, nil
}

type Machine struct {
	Name      string  `json:"name"`
	ID        string  `json:"id"`
	State     string  `json:"state"`
	Temporary bool    `json:"temporary"`
	Target    string  `json:"target"`
	Via       bool    `json:"via"`
	Session   *string `json:"session"`
}

// Matches 判断是否为目标 SSH 入口在默认会话上的直连，且远端身份一致。
func (m Machine) Matches(t Target) bool {
	return m.ID == t.CoreID && m.Target == t.SSHHost && !m.Via && m.Session == nil
}

func hc(ctx context.Context, r hcrun.Runner, args ...string) ([]byte, error) {
	limited, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := r.Run(limited, "hc", args, nil)
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		return nil, apperr.New(apperr.ExitRemote, "route_interrupted", "interrupted while checking routes")
	}
	if err != nil || res.Code != 0 {
		return nil, apperr.New(apperr.ExitRemote, "route_failed", "hc machine %s failed; recheck route state", args[1])
	}
	return res.Stdout, nil
}

func machines(ctx context.Context, r hcrun.Runner) ([]Machine, error) {
	data, err := hc(ctx, r, "machine", "ls", "--json")
	if err != nil {
		return nil, err
	}
	var res struct {
		Machines []Machine `json:"machines"`
	}
	if json.Unmarshal(data, &res) != nil || res.Machines == nil {
		return nil, apperr.New(apperr.ExitRemote, "invalid_routes", "invalid hc machine list")
	}
	seen := map[string]bool{}
	for _, m := range res.Machines {
		if m.Name == "" || seen[m.Name] {
			return nil, apperr.InvalidState("ambiguous machine names")
		}
		seen[m.Name] = true
	}
	return res.Machines, nil
}

func Connected(ctx context.Context, r hcrun.Runner, name string) (Machine, error) {
	ms, err := machines(ctx, r)
	if err != nil {
		return Machine{}, err
	}
	for _, m := range ms {
		if m.Name == name && coreRE.MatchString(m.ID) && m.State == "connected" {
			return m, nil
		}
	}
	return Machine{}, apperr.New(apperr.ExitRemote, "route_unavailable", "no verified connected route for %s", name)
}
