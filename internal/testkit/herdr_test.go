package testkit

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/hc.json 是隔离 Core 的实际输出，路径已换成虚构的。类型表和 HCList 都要与它一致。
func TestShapesMatchRecordedOutput(t *testing.T) {
	data, err := os.ReadFile("testdata/hc.json")
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]any
	if err := json.Unmarshal(data, &all); err != nil {
		t.Fatal(err)
	}
	for kind, v := range all {
		if err := Herdr(kind, v); err != nil {
			t.Error(err)
		}
	}
	rows := all["hc ls"].(map[string]any)["terminals"].([]any)
	got := HCList(all["hc get"].(map[string]any))
	got["agent"] = "demo"
	a, _ := json.Marshal(got)
	if b, _ := json.Marshal(rows[len(rows)-1]); string(a) != string(b) {
		t.Errorf("得到 %s\n应为 %s", a, b)
	}
	for kind, bad := range map[string]any{"hc ls": map[string]any{"terminals": []any{map[string]any{"status": map[string]any{"state": "idle"}}}},
		"hc get": map[string]any{"status": "idle"}, "herdr-app ls": map[string]any{"spaces": []any{map[string]any{"bogus": 1}}}, "hc server status": map[string]any{"pid": 1.5}} {
		if Herdr(kind, bad) == nil {
			t.Error("没有发现类型不同", kind)
		}
	}
}
