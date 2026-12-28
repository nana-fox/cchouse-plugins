package provider

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCCHEndpoint(t *testing.T) {
	for _, good := range []string{cchAnthropic, "https://relay.invalid:8443/tenant/api", "https://[::1]", "https://127.0.0.1:8080", "https://xn--bcher-kva.example"} {
		if !cchEndpoint(good) {
			t.Fatal("canonical endpoint rejected")
		}
	}
	for _, bad := range []string{"", "http://host", "https:host", "https://", "https://:42", "https://@host", "https://user:pass@host", "https://host?", "https://host?q=x", "https://host#", "https://host#x", "https://a/b/../c", "https://a//b", "https://a/%2e", "https://a/b\\c", "https://a.", "https://[::1%25lo]", "https://1.2.3.999", "https://127.1", "https://0x7f000001", "https://0177.0.0.1", "https://2130706433", "https://host:0", "https://host:65536", "https://host:443", "https://host:0444", "https://Host", "https://a/v1", "https://a/b/v1/messages", "https://a/", "https://a/\n", "https://a/" + strings.Repeat("x", 2048)} {
		if cchEndpoint(bad) {
			t.Fatal("unsafe endpoint accepted")
		}
	}
	d := isolateCCH(t)
	f := addition(readCCH(t, d, false, true, 0))
	f["base_url"] = "https://relay.invalid/private-prefix"
	added := changeCCH(t, d, "save", f, "")
	b, _ := json.Marshal(added)
	if added.Providers[0].Name != "自定义服务" || bytes.Contains(b, []byte("relay.invalid")) || bytes.Contains(b, []byte("private-prefix")) {
		t.Fatal("address in snapshot")
	}
	f["id"], f["revision"] = added.Providers[0].ID, added.Revision
	f["base_url"] = cchAnthropic
	changeCCH(t, d, "save", f, "invalid")
	delete(f, "secret")
	changeCCH(t, d, "save", f, "invalid")
	f["secret"] = "fixture-next"
	delete(f, "base_url")
	changeCCH(t, d, "save", f, "invalid")
	f["base_url"] = cchAnthropic
	next := changeCCH(t, d, "save", f, "")
	if next.Providers[0].ID != added.Providers[0].ID || next.Providers[0].Name != "Anthropic" {
		t.Fatal("wrong destination or id")
	}
	for _, path := range []string{Path(), Path() + ".bak"} {
		if bytes.Contains(diskCCH(t, path), []byte("relay.invalid")) {
			t.Fatal("obsolete destination")
		}
	}
	readCCH(t, NewCCHDirectory(), false, true, 1)
}

func TestCCHRecipient(t *testing.T) {
	d := isolateCCH(t)
	old := cchActive
	cchActive = d
	defer func() { cchActive = old }()
	var elsewhere, received atomic.Int32
	second := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { elsewhere.Add(1) }))
	defer second.Close()
	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/private-prefix/") {
			elsewhere.Add(1)
			w.WriteHeader(403)
			return
		}
		if r.Header.Get("x-api-key") != "fixture-key" {
			t.Error("missing test header")
		}
		received.Add(1)
		switch r.Header.Get("Test-Case") {
		case "redirect":
			http.Redirect(w, r, second.URL+"/private-target", 307)
		case "tenant":
			http.Redirect(w, r, "/private-target", 308)
		case "downgrade":
			http.Redirect(w, r, "http://"+r.Host+"/private-target", 302)
		case "moved":
			http.Redirect(w, r, "/private-target", 301)
		case "wrong":
			w.Header().Set("Retry-After", "12")
			http.Error(w, "does not support this protocol private-target", 400)
		default:
			io.WriteString(w, `{"ok":true}`)
		}
	}))
	defer first.Close()
	p := Provider{ID: "one", Preset: "anthropic", Key: "fixture-key", Anthropic: first.URL + "/private-prefix"}
	if p.Where() != "" {
		t.Fatal("address in usage")
	}
	for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
		for _, tc := range []string{"success", "wrong", "redirect", "tenant", "moved", "downgrade", "other", "certificate", "connection"} {
			at := p.Anthropic + path
			c := first.Client()
			if tc == "other" {
				at = second.URL + path
			}
			if tc == "certificate" {
				c = &http.Client{}
			}
			if tc == "connection" {
				c = &http.Client{Transport: cchNoRoute{}}
			}
			req, err := http.NewRequest("POST", at, strings.NewReader("{}"))
			if err != nil {
				t.Fatal("request")
			}
			req.Header.Set("Test-Case", tc)
			req.Header.Set("x-api-key", p.Key)
			res, err := p.Do(c, req)
			if tc == "other" || tc == "certificate" || tc == "connection" {
				if err == nil || strings.Contains(err.Error(), "private-") || strings.Contains(err.Error(), "127.0.0.1") {
					t.Fatal("network diagnostic")
				}
				continue
			}
			if err != nil || res == nil {
				t.Fatal("no answer")
			}
			b, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.Header.Get("Location") != "" || bytes.Contains(b, []byte("private-")) || bytes.Contains(b, []byte("127.0.0.1")) {
				t.Fatal("response leak")
			}
			switch tc {
			case "redirect", "tenant", "downgrade", "moved":
				if res.StatusCode != 502 {
					t.Fatal("redirect not refused")
				}
			case "wrong":
				if res.StatusCode != 400 || res.Header.Get("Retry-After") != "12" || !bytes.Contains(b, []byte("does not support this protocol")) {
					t.Fatal("lost error class")
				}
			default:
				if string(b) != `{"ok":true}` {
					t.Fatal("success changed")
				}
			}
		}
	}
	for _, what := range []string{"host", "path", "opaque", "raw"} {
		req, _ := http.NewRequest("POST", p.Anthropic+"/v1/messages", nil)
		switch what {
		case "host":
			req.Host = "other.invalid"
		case "path":
			req.URL.Path = "/private-prefix/../escape"
		case "opaque":
			req.URL.Opaque = "//other.invalid"
		case "raw":
			req.URL.RawPath = "/private-prefix/%76%31/messages"
		}
		if _, err := p.Do(first.Client(), req); err == nil {
			t.Fatal("ambiguous route")
		}
	}
	if elsewhere.Load() != 0 || received.Load() != 12 {
		t.Fatal("unexpected destination")
	}
}

type cchNoRoute struct{}

func (cchNoRoute) RoundTrip(*http.Request) (*http.Response, error) { return nil, io.ErrClosedPipe }

func TestCCHFailureClass(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{401, "x-api-key and authorization cannot both be set", "authentication_error"},
		{402, "", "insufficient_quota"}, {400, "credit balance is too low", "insufficient_quota"},
		{403, "", "permission_error"}, {429, "", "rate_limit_error"}, {529, "", "overloaded_error"}, {500, "", "api_error"},
		{400, "prompt is too long", "invalid_request_error"},
	} {
		msg, kind := cchFailure(tc.status, []byte(tc.body+" private-target"))
		if kind != tc.want || strings.Contains(msg, "private-target") {
			t.Fatal("error class")
		}
	}
}
