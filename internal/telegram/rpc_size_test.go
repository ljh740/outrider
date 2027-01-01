package telegram

import (
	"strings"
	"testing"
)

func TestSummarySizeLimit(t *testing.T) {
	for _, c := range []struct {
		method string
		size   int
		ok     bool
	}{{"list", 90000, true}, {"list", 4<<20 + 1, false}, {"status", 32769, false}, {"health", 32768, true}} {
		out, err := readRPCBody(c.method, strings.NewReader(strings.Repeat("x", c.size)))
		if (err == nil) != c.ok || c.ok && len(out) != c.size {
			t.Fatal(c, err)
		}
	}
}
