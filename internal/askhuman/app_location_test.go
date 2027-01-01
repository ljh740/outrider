package askhuman

import (
	"encoding/json"
	"testing"
)

func TestAppLocation(t *testing.T) {
	var data map[string]any
	if err := json.Unmarshal([]byte(`{"spaces":[{"id":"s","name":"ROS","tabs":[{"name":"main","id":"b","terminals":[{"terminal":"t1"}]}]}]}`), &data); err != nil {
		t.Fatal(err)
	}
	if s, b := appLocation(data, "t1", "ROS / main"); s != "s" || b != "b" {
		t.Fatal(s, b)
	}
	if s, _ := appLocation(data, "t1", "ROS / other"); s != "" {
		t.Fatal(s)
	}
	space := data["spaces"].([]any)[0]
	data["spaces"] = []any{space, space}
	if s, _ := appLocation(data, "t1", "ROS / main"); s != "" {
		t.Fatal(s)
	}
}
