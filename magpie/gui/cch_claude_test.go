package gui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/agent"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/testenv"
)

func TestCCHAddClaudeAccount(t *testing.T) {
	testenv.Offline()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "COPILOT_HOME", "PATH"} {
		t.Setenv(key, home)
	}
	t.Setenv("MAGPIE_NO_ACCOUNTS", "")
	defer provider.ClaudeExecutableForTest(func() string { return "" })()
	if !strings.HasPrefix(provider.Path(), home+"/") {
		t.Fatal("expected a temporary account store")
	}
	t.Setenv("CCH_CONSOLE", "1")
	t.Setenv("CCH_PLUGIN_SOCKET", "unused")
	original := fetchClaudeCode
	defer func() { fetchClaudeCode = original }()
	downloads := 0
	fetchClaudeCode = func() (bool, error) { downloads++; return true, nil }
	mux := http.NewServeMux()
	providerRoutes(mux, nil)
	post := func(path, body string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
		agent.SyncCatalogSettled()
		if rec.Code != 200 {
			t.Fatalf("%s returned %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	post("/api/signin/claude-token", `{"token":"sk-ant-oat01-fixture-abcdefghijklmnopqrstuvwxyz0123456789"}`)
	got := post("/api/signin/import", `{"agent":"claude","files":["sk-ant-oat01-import-abcdefghijklmnopqrstuvwxyz0123456789"]}`)
	if !strings.Contains(got, `"status":"added"`) || downloads != 0 {
		t.Fatalf("expected a successful import and no automatic download, got %d downloads", downloads)
	}
	t.Setenv("CCH_PLUGIN_SOCKET", "")
	post("/api/signin/claude-token", `{"token":"sk-ant-oat01-control-abcdefghijklmnopqrstuvwxyz0123456789"}`)
	if downloads != 1 {
		t.Fatalf("standalone control: got %d download attempts", downloads)
	}
}
