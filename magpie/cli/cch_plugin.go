package cli

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func cchSocket(args []string) (string, error) {
	home := os.Getenv("HOME")
	path := os.Getenv("CCH_PLUGIN_SOCKET")
	if len(args) != 0 || os.Getenv("CCH_PLUGIN_ID") != "magpie" ||
		!filepath.IsAbs(home) || home != os.Getenv("CCH_PLUGIN_DATA") ||
		!filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return "", errors.New("invalid cch-plugin launch")
	}
	return path, nil
}

// Guard the original target before ServeMux can unescape or redirect it.
// Only the Messages API uses the beta flag. No other query is forwarded.
func cchAllowed(r *http.Request) bool {
	path, query, hasQuery := strings.Cut(r.RequestURI, "?")
	if path != r.URL.Path || r.URL.RawPath != "" || query != r.URL.RawQuery ||
		r.Header.Get("Upgrade") != "" || r.Header.Get("Content-Encoding") != "" {
		return false
	}
	switch r.Method + " " + path {
	case "GET /v1/models", "POST /v1/chat/completions", "POST /v1/responses", "POST /v1/responses/compact":
		return !hasQuery
	case "POST /v1/messages", "POST /v1/messages/count_tokens":
		return !hasQuery || query == "beta=true"
	}
	return false
}

func newCCHPluginHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.RequestURI == "/healthz" && r.Header.Get("Upgrade") == "" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintln(w, `{"ok":true}`)
			return
		}
		if !cchAllowed(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintln(w, `{"error":"not found"}`)
			return
		}
		const limit = 8 << 20
		if r.ContentLength > limit {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			fmt.Fprintln(w, `{"error":"request too large"}`)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

func cchServer(next http.Handler) *http.Server {
	srv := &http.Server{
		Handler:                      newCCHPluginHandler(next),
		DisableGeneralOptionsHandler: true,
		MaxHeaderBytes:               16 << 10,
		ReadHeaderTimeout:            10 * time.Second,
		// Upstream bounds the body read and clears its deadline before streaming.
		// No absolute write deadline on an SSE response.
	}
	srv.SetKeepAlivesEnabled(false)
	return srv
}
