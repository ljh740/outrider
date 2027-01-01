package askhuman

import (
	"os"
	"strings"
	"testing"
)

func TestFeatureOffPersistsAndBlocksAllServiceEntryPoints(t *testing.T) {
	te := newTestEnv(t, nil)
	if code := te.main("telegram", "status"); code != 0 || te.outJSON(t)["telegram_enabled"] != true {
		t.Fatalf("default: %s", te.out)
	}
	if _, err := os.Stat(te.featurePath()); !os.IsNotExist(err) {
		t.Fatal("status wrote config")
	}
	if code := te.main("telegram", "off"); code != 0 {
		t.Fatal(te.out.String())
	}
	next := newTestEnv(t, map[string]string{"HOME": te.vars["HOME"]})
	for _, args := range [][]string{
		{"request", "--title", "test"}, {"wait", "tg_123456789abc"}, {"telegram-setup"}, {"messaging-setup"}, {"telegram-health"}, {"telegram-serve"}, {"mcp"}, {"agents"}, {"messages"}, {"approvals"}, {"send", "--target", "x", "--text", "test"}, {"message-status", "m_x"},
	} {
		if code := next.main(args...); code != 3 || !strings.Contains(next.out.String(), "Telegram 功能已关闭") {
			t.Fatalf("%v code=%d out=%s", args, code, next.out)
		}
	}
	if len(next.runner.calls) != 0 {
		t.Fatal("disabled commands ran external tools")
	}
	if _, err := os.Stat(next.telegramDir()); !os.IsNotExist(err) {
		t.Fatal("disabled commands created credentials")
	}
	if next.main("telegram", "on") != 0 {
		t.Fatal(next.out.String())
	}
	if err := next.RequireTelegram(); err != nil {
		t.Fatal(err)
	}
	if next.main("telegram", "invalid") != 3 {
		t.Fatal("invalid toggle accepted")
	}
}

func TestFeatureCorruptFailsClosed(t *testing.T) {
	te := newTestEnv(t, nil)
	writeFile(t, te.featurePath(), `{"telegram_enabled":"yes"}`)
	if err := te.RequireTelegram(); err == nil {
		t.Fatal("corrupt config enabled service")
	}
	if te.main("telegram", "off") != 0 {
		t.Fatal("explicit reset failed")
	}
}

func TestStatusShowsSelectedRuntimeWithoutProbingReceiver(t *testing.T) {
	for _, tc := range []struct{ env, want, source string }{
		{"", "docker", "default"}, {"local", "local", "ASK_HUMAN_RUNTIME"}, {"docker", "docker", "ASK_HUMAN_RUNTIME"},
	} {
		te := newTestEnv(t, map[string]string{"ASK_HUMAN_RUNTIME": tc.env})
		if code := te.main("telegram", "status"); code != 0 {
			t.Fatal(code, te.out.String())
		}
		v := te.outJSON(t)
		if v["runtime"] != tc.want || v["runtime_source"] != tc.source || len(te.runner.calls) != 0 {
			t.Fatal(v, te.runner.calls)
		}
	}
	invalid := newTestEnv(t, map[string]string{"ASK_HUMAN_RUNTIME": "unexpected"})
	if invalid.main("telegram", "status") != 3 || len(invalid.runner.calls) != 0 {
		t.Fatal(invalid.out.String())
	}
}
