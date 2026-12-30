package cli

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCCHWebArgs(t *testing.T) {
	for _, tt := range []struct {
		args                   []string
		management, web, valid bool
	}{
		{nil, false, false, true},
		{[]string{"--cch-manage-v1"}, true, false, true},
		{[]string{"--cch-manage-v1", "--cch-web-v1"}, true, true, true},
		{[]string{"--cch-web-v1"}, false, false, false},
		{[]string{"--cch-manage-v1", "--cch-web-v1", "--cch-web-v1"}, false, false, false},
	} {
		m, w, ok := cchOptions(tt.args)
		if m != tt.management || w != tt.web || ok != tt.valid {
			t.Fatal(tt)
		}
	}
}

func TestCCHWebSession(t *testing.T) {
	var calls atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Error("session forwarded")
		}
		calls.Add(1)
		w.WriteHeader(204)
	})
	host := strings.Repeat("a", 32) + ".localhost:49152"
	ticket := strings.Repeat("b", 64)
	s := newWebSession(host, ticket, handler)
	auth := "/?ticket=" + ticket
	do := func(method, path, site, origin, cookie string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Host = host
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		for _, f := range edit {
			f(r)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if do("GET", auth, "cross-site", "", "").Code != 403 || do("GET", auth, "none", "", "", func(r *http.Request) { r.Host = "localhost" }).Code != 403 {
		t.Fatal("bootstrap origin")
	}
	var wg sync.WaitGroup
	cookies := make(chan *http.Cookie, 8)
	for range 8 {
		wg.Go(func() {
			w := do("GET", auth, "none", "", "")
			if w.Code == 303 && w.Header().Get("Location") == "/?view=providers" {
				cookies <- w.Result().Cookies()[0]
			} else if w.Code != 403 {
				t.Error("ticket response")
			}
		})
	}
	wg.Wait()
	if len(cookies) != 1 {
		t.Fatal("ticket reuse")
	}
	c := <-cookies
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Domain != "" || c.Path != "/" || c.Value == ticket || len(c.Value) != 64 {
		t.Fatal("session scope")
	}
	credential := c.Name + "=" + c.Value
	origin := "http://" + host
	write := func(site, from, raw string, edit ...func(*http.Request)) int {
		return do("POST", "/api/provider/save", site, from, raw, edit...).Code
	}
	if write("same-origin", origin, credential) != 204 || do("GET", "/", "none", "", credential).Code != 204 {
		t.Fatal("own page refused")
	}
	for _, site := range []string{"", "same-site", "none", "cross-site"} {
		if write(site, origin, credential) != 403 {
			t.Fatal("accepted site", site)
		}
	}
	for _, from := range []string{"", "null", "https://" + host, origin + "0"} {
		if write("same-origin", from, credential) != 403 {
			t.Fatal("accepted origin")
		}
	}
	for _, raw := range []string{"", credential + "; " + credential, c.Name + "=" + ticket} {
		if write("same-origin", origin, raw) != 403 {
			t.Fatal("accepted cookie")
		}
	}
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.Host += "0" },
		func(r *http.Request) { r.Header.Add("Origin", origin) },
		func(r *http.Request) { r.Header.Add("Sec-Fetch-Site", "same-origin") },
		func(r *http.Request) { r.Header.Set("Upgrade", "websocket") },
		func(r *http.Request) { r.Header.Set("Connection", "keep-alive, Upgrade") },
	} {
		if write("same-origin", origin, credential, edit) != 403 {
			t.Fatal("accepted invalid header")
		}
	}
	for _, target := range []string{"/api/restart", "/api/update/install", "/api/%72estart", "/api/update/%69nstall",
		"/api/update/check", "/api/update/notes", "/api/settings/update-skip", "/api/settings/update-hook", "/api/settings/update-mirror"} {
		w := do("POST", target, "same-origin", origin, credential)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "扩展管理") {
			t.Fatal(target)
		}
	}
	if do("GET", "/api/update/notes", "same-origin", "", credential).Code != 403 ||
		do("POST", "/api/update/using", "same-origin", origin, credential).Code != 204 {
		t.Fatal("update endpoints")
	}
	s.revoke()
	if write("same-origin", origin, credential) != 403 || calls.Load() != 2 {
		t.Fatal("revocation")
	}
	s = newWebSession(host, ticket, handler)
	s.expires = time.Now().Add(-time.Second)
	if do("GET", auth, "none", "", "").Code != 403 {
		t.Fatal("expired")
	}
}

func TestCCHWebFraming(t *testing.T) {
	dir, err := os.MkdirTemp(".", "web-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", dir+"/web.sock")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var started atomic.Int32
	go serveWeb(l, func(net.Conn) bool { return true }, func() http.Handler { started.Add(1); return http.NotFoundHandler() })
	dial := func() net.Conn {
		c, e := net.Dial("unix", l.Addr().String())
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(2 * time.Second))
		return c
	}
	id := strings.Repeat("a", 32)
	ticket := strings.Repeat("b", 64)
	control := binary.BigEndian.AppendUint16([]byte("C"+id), 49152)
	control = append(control, ticket...)
	// The guest always prefixes browser bytes with D plus the opening id.
	fake := dial()
	fake.Write(append([]byte("D"+id), control...))
	var b [1]byte
	if n, _ := fake.Read(b[:]); n != 0 || started.Load() != 0 {
		t.Fatal("data issued session")
	}
	for _, id := range []string{id, strings.Repeat("e", 32)} {
		copy(control[1:33], id)
		c := dial()
		c.Write(control)
		if _, err := io.ReadFull(c, b[:]); err != nil || b[0] != 'R' {
			t.Fatal("not ready", err)
		}
		fake = dial()
		fake.Write(append([]byte("D"+id), control...))
		fake.(*net.UnixConn).CloseWrite()
		if n, _ := fake.Read(b[:]); n == 1 && b[0] == 'R' {
			t.Fatal("nested control")
		}
		d := dial()
		fmt.Fprintf(d, "D%sGET /?ticket=%s HTTP/1.1\r\nHost: %s.localhost:49152\r\nSec-Fetch-Site: none\r\nConnection: close\r\n\r\n", id, ticket, id)
		response, err := io.ReadAll(d)
		if err != nil || !bytes.Contains(response, []byte("303 See Other")) || bytes.Contains(response, []byte(ticket)) {
			t.Fatal("handoff", err)
		}
		c.Close()
	}
	if started.Load() != 1 {
		t.Fatal("duplicate page")
	}
}

func TestCCHWebSeparateEnvironments(t *testing.T) {
	var sessions [2]*webSession
	var cookies [2]*http.Cookie
	var tickets [2]string
	var calls [2]int
	request := func(i int, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = sessions[i].host
		r.Header.Set("Sec-Fetch-Site", "none")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		sessions[i].ServeHTTP(w, r)
		return w
	}
	for i, label := range []string{"a", "b"} {
		tickets[i] = strings.Repeat(label, 64)
		sessions[i] = newWebSession(strings.Repeat(label, 32)+".localhost:49152", tickets[i],
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls[i]++
				w.WriteHeader(204)
			}))
	}
	for i := range sessions {
		if request(i, "/?ticket="+tickets[1-i], nil).Code != 403 {
			t.Fatal("foreign ticket")
		}
		w := request(i, "/?ticket="+tickets[i], nil)
		if w.Code != 303 {
			t.Fatal("own ticket refused")
		}
		cookies[i] = w.Result().Cookies()[0]
	}
	for i := range sessions {
		if request(i, "/", cookies[1-i]).Code != 403 || request(i, "/", nil).Code != 403 {
			t.Fatal("foreign or absent session")
		}
	}
	sessions[0].revoke()
	if request(0, "/", cookies[0]).Code != 403 || request(1, "/", cookies[1]).Code != 204 || calls != [2]int{0, 1} {
		t.Fatal("incorrect revocation scope")
	}
}

func TestCCHWebWriteRequiresLiveSession(t *testing.T) {
	commits := 0
	write := func() error { commits++; return nil }
	host := strings.Repeat("a", 32) + ".localhost:49152"
	ticket := strings.Repeat("f", 64)
	s := newWebSession(host, ticket, http.NotFoundHandler())
	if s.commit(write) == nil {
		t.Fatal("unexchanged ticket authorized a write")
	}
	r := httptest.NewRequest("GET", "/?ticket="+ticket, nil)
	r.Host = host
	r.Header.Set("Sec-Fetch-Site", "none")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 303 || s.commit(write) != nil {
		t.Fatal("authorized edit could not commit")
	}
	s.revoke()
	if s.commit(write) == nil || commits != 1 {
		t.Fatal("retired session could commit")
	}
}
