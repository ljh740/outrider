package cmdline

import (
	"errors"
	"testing"
)

func TestTextfKeepsOnlyItsOwnNewlines(t *testing.T) {
	got := Textf("名称 %s\n  %s\n%v %d %q", "a\x1b[31m\nb\u202e\x7f", List([]string{"x\ny", "é"}), errors.Join(errors.New("一\n二\x07"), UsageError("三\n四\x07")), 3, "\x1b")
	want := "名称 a\\x1b[31m\\nb\\u202e\\x7f\n  x\\ny\n  é\n一\\n二\\a\n三\n四\\a 3 \"\\\\x1b\""
	if got != want {
		t.Fatalf("%q\n%q", got, want)
	}
}
