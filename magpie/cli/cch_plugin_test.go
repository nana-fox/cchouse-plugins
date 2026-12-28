package cli

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCCHRoutes(t *testing.T) {
	for _, target := range []string{
		"/v1/models", "/v1/messages", "/v1/messages?beta=true",
		"/v1/messages/count_tokens", "/v1/messages/count_tokens?beta=true",
		"/v1/chat/completions", "/v1/responses", "/healthz",
		"/v1/responses/compact", "/responses/compact", "/v1/responses/compact/",
		"/v1/responses/compact?", "/v1/responses/compact?beta=true", "/v1/responses/compact?key=x",
		"/v1/responses/%63ompact", "/v1/responses%2Fcompact", "/v1/responses//compact",
		"/v1/responses/./compact", "/v1/responses/compact/extra", "/v1/responses/Compact",
		"/", "/healthz?", "/healthz?beta=true", "/v1/healthz",
		"/v1/models/", "/v1/models/test", "/v1/models?key=x",
		"/v1/messages?beta=true&beta=true", "/v1/messages?%62eta=true",
		"/v1/messages?beta=true#x", "/v1/messages?beta=true&key=x",
		"/v1/magpie/keys", "/v1/magpie/admin", "/v1/magpie/admin/",
		"/_magpie/claude-mcp/example", "/v1/magpie/accounts", "/v1/magpie/restart", "/v1/magpie/usage",
		"/v1/native/vendor/path", "/v1/realtime", "/v1/messages/",
		"/v1/%6dessages", "/%76%31/models", "/v1/%252emodels",
		"/v1/messages%2f..%2fmagpie/keys", "/v1%2Fmodels",
		"/v1/magpie/../models", "/v1/%2e/models", "/v1//models",
		"//v1/models", "/v1/./messages", "http://localhost/v1/models",
	} {
		for _, method := range []string{"GET", "HEAD", "POST", "DELETE", "PUT", "OPTIONS", "get"} {
			t.Run(method+" "+target, func(t *testing.T) {
				called := false
				handler := newCCHPluginHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					called = true
					w.WriteHeader(204)
				}))
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
				want := 404
				switch method + " " + target {
				case "GET /healthz":
					want = 200
				case "GET /v1/models", "POST /v1/messages", "POST /v1/messages?beta=true",
					"POST /v1/messages/count_tokens", "POST /v1/messages/count_tokens?beta=true",
					"POST /v1/chat/completions", "POST /v1/responses", "POST /v1/responses/compact":
					want = 204
				}
				if rec.Code != want || called != (want == 204) || rec.Header().Get("Location") != "" {
					t.Fatalf("status %d, gateway called %t, want %d", rec.Code, called, want)
				}
			})
		}
	}
}

func TestCCHMalformed(t *testing.T) {
	h := newCCHPluginHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("unexpected dispatch")
	}))
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.URL.Path = "/v1/magpie/keys" },
		func(r *http.Request) { r.Header.Set("Upgrade", "websocket") },
		func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
		func(r *http.Request) { r.ContentLength = 8<<20 + 1 },
	} {
		r := httptest.NewRequest("POST", "/v1/messages", nil)
		edit(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code < 400 {
			t.Error(w.Code)
		}
	}
}

func TestCCHLaunch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CCH_PLUGIN_DATA", home)
	t.Setenv("CCH_PLUGIN_ID", "magpie")
	for _, path := range []string{"", "@abstract", "relative", "/dir/../socket", "/"} {
		t.Setenv("CCH_PLUGIN_SOCKET", path)
		if _, err := cchSocket(nil); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	t.Setenv("CCH_PLUGIN_SOCKET", filepath.Join(home, "http.sock"))
	if _, err := cchSocket(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cchSocket([]string{"--port"}); err == nil {
		t.Error("accepted argument")
	}
	for _, name := range []string{"CCH_PLUGIN_DATA", "HOME", "CCH_PLUGIN_ID"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "")
			if _, err := cchSocket(nil); err == nil {
				t.Error("accepted missing variable")
			}
		})
	}
}

func TestCCHStreamCancel(t *testing.T) {
	const clients = 16
	done := make(chan struct{}, clients)
	srv := cchServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		done <- struct{}{}
	}))
	// Relative to keep the socket address short even under a long TMPDIR.
	dir, err := os.MkdirTemp(".", "stream-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(dir)
	path := filepath.Join(dir, "http.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	// A silent stream must outlive the deadline for reading headers.
	srv.ReadHeaderTimeout = 100 * time.Millisecond
	defer srv.Close()
	go srv.Serve(listener)
	var wg sync.WaitGroup
	for range clients {
		wg.Go(func() {
			conn, err := net.DialTimeout("unix", path, 3*time.Second)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			fmt.Fprint(conn, "POST /v1/messages HTTP/1.1\r\nHost: localhost\r\nContent-Length: 0\r\n\r\n")
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Error(err)
				return
			}
			line, err := bufio.NewReader(resp.Body).ReadString('\n')
			if err != nil || strings.TrimSpace(line) != "data: first" {
				t.Error("missing live event", err)
			}
		})
	}
	wg.Wait()
	timeout := time.After(3 * time.Second)
	for range clients {
		select {
		case <-done:
		case <-timeout:
			t.Fatal("disconnect did not cancel handler")
		}
	}
}
