package gui

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"os"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/gateway"
)

func TestCCHConsoleGateway(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "PATH"} {
		t.Setenv(name, home)
	}
	for _, name := range []string{"MAGPIE_ADDR", "MAGPIE_WEB_KEY", "MAGPIE_WEB_SIGN_IN", webRunKey} {
		t.Setenv(name, "")
	}
	t.Setenv("MAGPIE_NO_ACCOUNTS", "1")
	t.Setenv("MAGPIE_UPDATE_FEED", "http://127.0.0.1:1/")
	t.Setenv("CCH_PLUGIN_SOCKET", "fixture")
	t.Setenv("CCH_CONSOLE", "1")
	old, version, web := served.Load(), Version, webPage.Load()
	defer func() { served.Store(old); Version = version; webPage.Store(web) }()
	gw := gateway.New()
	page, err := StartWithGateway("127.0.0.1:0", "v0.1.8072", gw)
	if err != nil {
		t.Fatal(err)
	}
	defer page.srv.Close() // no standalone backend to stop
	defer webRunKeys.Delete(page.key)
	if ServedGateway() != gw || os.Getenv("MAGPIE_ADDR") != page.Addr {
		t.Fatal("console and tool callbacks must share the existing gateway")
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	defer client.CloseIdleConnections()
	base := "http://" + page.Addr
	request := func(method, url string, want int) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, url, nil)
		if err != nil {
			t.Fatal("invalid console URL")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("console request failed")
		}
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != want {
			t.Fatalf("expected status %d, got %d", want, resp.StatusCode)
		}
		return resp
	}
	request("GET", base+"/api/update", http.StatusUnauthorized)
	request("POST", base+"/_magpie/claude-mcp/expired", http.StatusNotFound)
	request("GET", page.Link, http.StatusSeeOther)
	resp := request("POST", base+"/api/update/check", http.StatusOK)
	var state updateJSON
	if json.NewDecoder(resp.Body).Decode(&state) != nil || state.State == "checking" || state.Current != Version {
		t.Fatal("unexpected console update status")
	}
}
