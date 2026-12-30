package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

func TestCCHSubscriptionTools(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR", "PATH"} {
		t.Setenv(key, home)
	}
	t.Setenv("MAGPIE_NO_ACCOUNTS", "1")
	// Stop at CLI discovery. Even the positive control cannot start a real agent.
	lookups := 0
	original := claudeFind
	defer func() { claudeFind = original }()
	claudeFind = func() string { lookups++; return "" }
	s := New()
	t.Setenv("CCH_PLUGIN_SOCKET", "unused")
	t.Setenv("CCH_CONSOLE", "")
	ask := func(tools string) (int, *httptest.ResponseRecorder) {
		body := `{"model":"claude-sonnet-5","max_tokens":16,"tools":` + tools + `,"messages":[{"role":"user","content":"ping"}]}`
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
		code, _ := s.serveClaudeSubscription(rec, r, provider.Anthropic, provider.Provider{ID: "fixture"}, "claude-sonnet-5", []byte(body), &Usage{})
		return code, rec
	}
	code, rec := ask(`[{"name":"example","input_schema":{"type":"object"}}]`)
	if code != 400 || retryable(code, rec.Body.Bytes()) || lookups != 0 {
		t.Fatalf("tool refusal must be final and precede CLI launch, got %d", code)
	}
	if code, _ = ask("[]"); code == 400 || lookups == 0 {
		t.Fatalf("plain request should reach CLI discovery, got %d", code)
	}
	lookups = 0
	t.Setenv("CCH_CONSOLE", "1")
	if code, _ = ask(`[{"name":"example","input_schema":{"type":"object"}}]`); code == 400 || lookups == 0 {
		t.Fatalf("console request with tools should reach CLI discovery, got %d", code)
	}
}
