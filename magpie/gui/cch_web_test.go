package gui

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/testenv"
)

func TestCCHSettingsChannel(t *testing.T) {
	root := t.TempDir()
	testenv.SetHome(t, root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, ".config"))
	t.Setenv("APPDATA", filepath.Join(root, "AppData", "Roaming"))
	if err := settings.Save(settings.Settings{UpdateChannel: settings.UpdateStable}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	handler := cchPreferences(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(204)
	}))
	post := func(body string) int {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		return w.Code
	}
	if post(`{"updateChannel":""}`) != 403 || calls != 0 {
		t.Fatal("channel change reached the upstream update trigger")
	}
	if post(`{"lang":"zh","updateChannel":"stable"}`) != 204 || post(`{"lang":"en"}`) != 204 || calls != 2 {
		t.Fatal("ordinary preference changes were filtered")
	}
}
