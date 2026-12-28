package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

func TestCCHSubscriptionTools(t *testing.T) {
	h := newReplyHarness(t, "ok") // upstream's local CLI stand-in
	t.Setenv("CCH_PLUGIN_SOCKET", "unused")
	ask := func(tools string) (int, *httptest.ResponseRecorder) {
		body := `{"model":"claude-sonnet-5","max_tokens":16,"tools":` + tools + `,"messages":[{"role":"user","content":"ping"}]}`
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
		code, _ := h.s.serveClaudeSubscription(rec, r, provider.Anthropic, h.p, "claude-sonnet-5", []byte(body), &Usage{})
		return code, rec
	}
	code, rec := ask(`[{"name":"example","input_schema":{"type":"object"}}]`)
	if code != 400 || retryable(code, rec.Body.Bytes()) || len(h.runs()) != 0 {
		t.Fatalf("tool refusal must be final and precede CLI launch, got %d", code)
	}
	if code, _ = ask("[]"); code != 200 || len(h.runs()) != 1 {
		t.Fatalf("plain request should reach the stand-in once, got %d", code)
	}
}
