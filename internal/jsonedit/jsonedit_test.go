package jsonedit

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func parse(t *testing.T, text string) (v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatal(err, text)
	}
	return v
}

// 插入后移除，得到与原来相同的内容。插入只增加一段，不改动其他文字。
func TestInsertAndRemoveAreInverse(t *testing.T) {
	value := map[string]any{"k": "值\n"}
	path := []string{"hooks", "S"}
	for _, text := range []string{`{}`, "{ }\n", `{"a": [1, {"b": "]}"}]}`, "{\n\t\"hooks\": {}\n}", `{"hooks": {"S": []}}`, `{"hooks": {"S": [ 1, 2 ]}, "z": 1e100}`, "{\n  \"hooks\": {\n    \"S\": [\n      1\n    ]\n  }\n}\n"} {
		out, piece, made, err := Insert(text, path, "", value)
		if err != nil {
			t.Fatal(err)
		}
		all := parse(t, out).(map[string]any)["hooks"].(map[string]any)["S"].([]any)
		if !reflect.DeepEqual(all[len(all)-1], any(value)) || strings.Replace(out, piece, "", 1) != text {
			t.Fatal(out, piece)
		}
		left, ok := Remove(out, path, "", value)
		if !ok || !reflect.DeepEqual(parse(t, Prune(left, made)), parse(t, text)) {
			t.Fatal(left, made)
		}
	}
	for n := range 3 {
		left, ok := Remove(`{"a": [0, 1 ,2]}`, []string{"a"}, "", float64(n))
		want := strings.ReplaceAll(strings.ReplaceAll(fmt.Sprint([]int{(n + 1) % 3, (n + 2) % 3}), "[", ""), "]", "")
		if got := parse(t, left).(map[string]any)["a"].([]any); !ok || len(got) != 2 || !strings.Contains(want, fmt.Sprint(got[0])) || !strings.Contains(want, fmt.Sprint(got[1])) {
			t.Fatal(n, left)
		}
	}
	if out, ok := Remove(`{"a": [0]}`, []string{"a"}, "", float64(9)); ok {
		t.Fatal(out)
	}
}

// 只换掉这一项的值，其余字节不变。没有时加入。
func TestSet(t *testing.T) {
	for _, c := range []struct {
		text  string
		path  []string
		value any
		want  string
	}{
		{`{"a":1.0 , "b":[1e3]}`, []string{"a"}, 2, `{"a":2 , "b":[1e3]}`},
		{`{"a": {"x": {"y": 1}}, "b": "\ud83d"}`, []string{"a", "x"}, "<值>", `{"a": {"x": "<值>"}, "b": "\ud83d"}`},
		{"{\n\t\"a\": {\n\t\t\"x\": 1\n\t}\n}\n", []string{"a", "x"}, map[string]any{"k": 1}, "{\n\t\"a\": {\n\t\t\"x\": {\n\t\t\t\"k\": 1\n\t\t}\n\t}\n}\n"},
		{"{}\n", []string{"a", "x"}, nil, "{\n  \"a\": {\n    \"x\": null\n  }\n}\n"},
		{`{"a": {}}`, []string{"a", "x"}, true, "{\"a\": {\n    \"x\": true\n  }}"},
	} {
		if got, err := Set(c.text, c.path, c.value); err != nil || got != c.want {
			t.Errorf("%v\n%s\n%s", err, got, c.want)
		}
	}
	for _, text := range []string{"[]", `{"a": 1}`, `{"a": {"x": 1, "x": 1}}`, `{"a": {}, "a": {}}`, "{"} {
		if _, err := Set(text, []string{"a", "x"}, 1); err == nil {
			t.Error(text)
		} else if _, ok := errors.AsType[Mismatch](err); !ok {
			t.Error(text, err)
		}
	}
}

func TestUnexpectedStructure(t *testing.T) {
	for _, text := range []string{"[]", `{"hooks": []}`, `{"hooks": {"S": {}}}`, `{"hooks": {}, "hooks": {}}`} {
		if _, _, _, err := Insert(text, []string{"hooks", "S"}, "", 1); err == nil {
			t.Fatal(text)
		} else if _, ok := errors.AsType[Mismatch](err); !ok {
			t.Fatal(text, err)
		}
	}
}
