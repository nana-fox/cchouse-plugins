package library

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/agent"
	"github.com/yetone/magpie/internal/claudecode"
	"github.com/yetone/magpie/internal/libc"
	"github.com/yetone/magpie/internal/testenv"
)

// Exercise the real ctxGetClaude through both callers. Serve metadata in
// memory and refuse the binary request before any bytes can be installed.
type cchClaudeFeed struct {
	platform            string
	requests, downloads int
}

func (f *cchClaudeFeed) RoundTrip(r *http.Request) (*http.Response, error) {
	f.requests++
	var body string
	switch r.URL.Path {
	case "/latest":
		body = "2.1.337"
	case "/2.1.337/manifest.json":
		body = fmt.Sprintf(`{"platforms":{"%s":{"binary":"fixture","checksum":"%s","size":1}}}`, f.platform, strings.Repeat("0", 64))
	case "/2.1.337/" + f.platform + "/fixture":
		f.downloads++
		return &http.Response{StatusCode: http.StatusForbidden, Status: "403 fixture download refused", Body: http.NoBody}, nil
	default:
		return nil, fmt.Errorf("unexpected fixture request: %s", r.URL.Path)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestCCHContextModeClaude(t *testing.T) {
	home := t.TempDir()
	for _, key := range []string{testenv.Marker, "HOME", "USERPROFILE", "PATH", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, home)
	}
	t.Setenv("CCH_CONSOLE", "1")
	a := &agent.Agent{ID: "claude#fixture", Dir: home}
	if ctxBin(a) != "" || !strings.HasPrefix(claudecode.Root(), home+"/") {
		t.Fatal("expected an isolated environment without Claude Code")
	}
	if err := os.MkdirAll(filepath.Join(home, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	installed := fmt.Sprintf(`{"plugins":{"%s":[{"scope":"user","version":"1.0.0"}]}}`, ctxPlugin)
	if err := os.WriteFile(filepath.Join(home, "plugins", "installed_plugins.json"), []byte(installed), 0600); err != nil {
		t.Fatal(err)
	}
	platform, err := claudecode.Platform(runtime.GOOS, runtime.GOARCH, libc.Musl())
	if err != nil {
		t.Fatal(err)
	}
	client, base := http.DefaultClient, claudecode.Base
	defer func() { http.DefaultClient, claudecode.Base = client, base }()
	claudecode.Base = "https://fixture.invalid"
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"enable", func() error { return ctxClaudeSet(a, true) }},
		{"disable", func() error { return ctxClaudeSet(a, false) }},
		{"update", func() error { return ctxClaudeUpdate(a) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feed := &cchClaudeFeed{platform: platform}
			http.DefaultClient = &http.Client{Transport: feed}
			t.Setenv("CCH_PLUGIN_SOCKET", "unused")
			if err := tc.run(); err == nil || !strings.Contains(err.Error(), "install Claude Code in this environment") || feed.requests != 0 || feed.downloads != 0 {
				t.Errorf("plugin: requests=%d downloads=%d err=%v", feed.requests, feed.downloads, err)
			}
			t.Setenv("CCH_PLUGIN_SOCKET", "")
			feed.requests, feed.downloads = 0, 0
			if err := tc.run(); err == nil || !strings.Contains(err.Error(), "fixture download refused") || feed.requests != 3 || feed.downloads != 1 {
				t.Errorf("standalone: requests=%d downloads=%d err=%v", feed.requests, feed.downloads, err)
			}
		})
	}
}
