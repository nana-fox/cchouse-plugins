package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/claudecode"
	"github.com/yetone/magpie/internal/provider"
)

func TestCCHSubscriptionTools(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR", "PATH"} {
		t.Setenv(key, home)
	}
	t.Setenv("MAGPIE_NO_ACCOUNTS", "1")
	// Stop at CLI discovery. Even the positive control cannot start a real agent.
	lookups, downloads := 0, 0
	original, originalFetch := claudeFind, fetchClaudeCode
	defer func() { claudeFind, fetchClaudeCode = original, originalFetch }()
	fetchClaudeCode = func() (bool, error) { downloads++; return true, nil }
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
	if downloads != 0 {
		t.Fatal("refused tool request tried to download")
	}
	for _, console := range []string{"", "1"} {
		t.Setenv("CCH_CONSOLE", console)
		tools := "[]"
		if console == "1" {
			tools = `[{"name":"example","input_schema":{"type":"object"}}]`
		}
		lookups, downloads = 0, 0
		code, rec = ask(tools)
		msg := rec.Body.String()
		if code != 503 || lookups == 0 || downloads != 0 || strings.Contains(msg, "downloading") || !strings.Contains(msg, "install Claude Code in this environment") {
			t.Errorf("console=%q lookups=%d downloads=%d status=%d message=%q", console, lookups, downloads, code, msg)
		}
	}
	claudeFind = func() string { return "/fixture/claude" }
	if cli, err := claudeToRun(); err != nil || cli.path != "/fixture/claude" || downloads != 0 {
		t.Fatalf("existing CLI: path=%q downloads=%d err=%v", cli.path, downloads, err)
	}
	claudeFind = func() string { return "" }
	t.Setenv("CCH_PLUGIN_SOCKET", "")
	downloads = 0
	code, rec = ask("[]")
	if downloads != 1 || code != 503 || !strings.Contains(rec.Body.String(), "downloading") {
		t.Errorf("upstream control: downloads=%d status=%d message=%q", downloads, code, rec.Body.String())
	}
}

func TestCCHSubscriptionTooOld(t *testing.T) {
	originalFetch, originalFind := claudeFetchNewer, claudeForNeed
	defer func() { claudeFetchNewer, claudeForNeed = originalFetch, originalFind }()
	downloads, lookups, local := 0, 0, ""
	claudeFetchNewer = func(context.Context, claudecode.Need) (string, error) {
		downloads++
		return "", claudecode.ErrNewerDownloading
	}
	claudeForNeed = func(claudecode.Need) string { lookups++; return local }
	a := newerAsk{model: "cch-too-old-fixture"}
	defer func() {
		claudeNeeds.Lock()
		delete(claudeNeeds.m, a.model)
		claudeNeeds.Unlock()
	}()
	ask := func(path, version, redo string) (bool, int, string) {
		t.Helper()
		msg := "Claude Code " + version + " does not support this model; version 2.1.990 or newer is required"
		refusal := claudeTooOldIn(400, claudeTooOldCode, msg)
		if refusal == nil || !refusal.need.Set() {
			t.Fatal("expected version refusal")
		}
		return refusal.answer(t.Context(), a, claudeCLI{path: path}, version, msg, redo, false)
	}
	t.Setenv("CCH_PLUGIN_SOCKET", "unused")
	if again, code, msg := ask("old", "2.1.337", ""); again || downloads != 0 || code != 400 || strings.Contains(msg, "downloading") || !strings.Contains(msg, "update Claude Code in this environment") {
		t.Errorf("outdated CLI: downloads=%d status=%d message=%q", downloads, code, msg)
	}
	local = "newer"
	if again, _, msg := ask("old", "2.1.337", ""); !again || downloads != 0 {
		t.Errorf("existing copy: downloads=%d message=%q", downloads, msg)
	}
	lookups = 0
	if again, code, msg := ask(local, "2.1.991", newerCode); again || lookups != 0 || downloads != 0 || code != 400 || !strings.Contains(msg, "update Claude Code in this environment") || strings.Contains(msg, "downloading") {
		t.Errorf("retry refused: lookups=%d downloads=%d status=%d message=%q", lookups, downloads, code, msg)
	}
	t.Setenv("CCH_PLUGIN_SOCKET", "")
	downloads, local = 0, ""
	if again, code, msg := ask("old", "2.1.337", ""); again || downloads != 1 || code != 503 || !strings.Contains(msg, "downloading") {
		t.Errorf("upstream control: downloads=%d status=%d message=%q", downloads, code, msg)
	}
}

func TestCCHCallbackRoundTrip(t *testing.T) {
	t.Setenv("CCH_PLUGIN_SOCKET", "unused")
	t.Setenv("CCH_CONSOLE", "1")
	s := &Server{subscription: newSubscriptionBridge()}
	defer bridges.Delete(s.subscription)
	run := &subscriptionRun{bridge: s.subscription, pending: make(map[string]chan mcpToolResult)}
	s.subscription.runs["fixture-token"] = run
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	run.onCall = func(id, name string, args json.RawMessage) {
		if id != "call-1" || name != "echo" || string(args) != `{"value":"ping"}` || s.subscription.calls[id] != run {
			t.Fatal("callback did not reach the expected run")
		}
		if _, err := run.continueWith(ctx, []Part{{CallID: id, Text: "pong"}}, "", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	body := `{"tool_call_id":"call-1","name":"echo","arguments":{"value":"ping"}}`
	req := httptest.NewRequestWithContext(ctx, "POST", claudeMCPPath+"fixture-token", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.WithCCHCallbacks(http.NotFoundHandler()).ServeHTTP(rec, req)
	var result mcpToolResult
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil || result.IsError ||
		len(result.Content) != 1 || result.Content[0]["text"] != "pong" || len(run.pending) != 0 || len(s.subscription.calls) != 0 {
		t.Fatalf("unexpected callback response: %d %s", rec.Code, rec.Body)
	}
}
