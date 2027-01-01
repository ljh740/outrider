package telegram

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestApprovalListIsReadOnlyAndHidesToken(t *testing.T) {
	s := testServer(t)
	r, e := s.create(Input{Title: "列表测试", Detail: "d", Source: "src", TTL: 600})
	if e != nil {
		t.Fatal(e)
	}
	token := s.state.Requests[r.ID].Token
	if e = s.process(callback(t, r, token, 42, 42, r.MessageID, "a")); e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	s.handler(w, httptest.NewRequest("POST", "/list", strings.NewReader(`{}`)))
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, token) || strings.Contains(body, `"token"`) || strings.Contains(body, `"message_id"`) {
		t.Fatalf("%d %s", w.Code, body)
	}
	var out struct {
		Status   string           `json:"status"`
		Note     string           `json:"note"`
		Requests []RequestSummary `json:"requests"`
	}
	if e = json.Unmarshal(w.Body.Bytes(), &out); e != nil || len(out.Requests) != 1 || out.Requests[0].Status != "approved" || !strings.Contains(out.Note, "不代表操作已执行") {
		t.Fatalf("%v %s", e, body)
	}
	// 只读：列表不改变请求状态
	if s.state.Requests[r.ID].Status != "approved" || s.state.Requests[r.ID].Token != token {
		t.Fatal("list mutated state")
	}
	s.fault = true
	w = httptest.NewRecorder()
	s.handler(w, httptest.NewRequest("POST", "/list", strings.NewReader(`{}`)))
	if w.Code != 503 {
		t.Fatal("fault must fail closed")
	}
}
