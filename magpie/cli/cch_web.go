package cli

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

func cchOptions(args []string) (manage, web, ok bool) {
	switch {
	case len(args) == 0:
		return false, false, true
	case len(args) == 1 && args[0] == "--cch-manage-v1":
		return true, false, true
	case len(args) == 2 && args[0] == "--cch-manage-v1" && args[1] == "--cch-web-v1":
		return true, true, true
	}
	return false, false, false
}

// Optional. An absent web endpoint must never disable the model service.
func openWeb(model string) net.Listener {
	path := filepath.Join(filepath.Dir(model), "web.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil
	}
	if os.Chmod(path, 0600) != nil {
		l.Close()
		return nil
	}
	return l
}

type webSession struct {
	host           string
	page           http.Handler
	mu             sync.Mutex
	expires        time.Time
	ticket, cookie string
}

func newWebSession(host, ticket string, page http.Handler) *webSession {
	return &webSession{host: host, page: page, ticket: ticket, expires: time.Now().Add(30 * time.Second)}
}
func (s *webSession) revoke() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ticket, s.cookie = "", ""
}

// Recheck at the actual write, including a request which entered the
// handler before another opening retired this session.
func (s *webSession) commit(write func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cookie == "" {
		return errors.New("console closed")
	}
	return write()
}

const webCookie = "cch_console"

func (s *webSession) authorize(w http.ResponseWriter, r *http.Request) (allow, redirect bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == "GET" && strings.HasPrefix(r.RequestURI, "/?ticket=") {
		if s.ticket == "" || !time.Now().Before(s.expires) || r.Header.Get("Sec-Fetch-Site") != "none" ||
			subtle.ConstantTimeCompare([]byte(r.RequestURI), []byte("/?ticket="+s.ticket)) != 1 {
			return false, false
		}
		s.ticket = ""
		var secret [32]byte
		rand.Read(secret[:])
		s.cookie = hex.EncodeToString(secret[:])
		http.SetCookie(w, &http.Cookie{Name: webCookie, Value: s.cookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		return true, true
	}
	cookies := r.CookiesNamed(webCookie)
	return s.cookie != "" && len(cookies) == 1 && subtle.ConstantTimeCompare([]byte(cookies[0].Value), []byte(s.cookie)) == 1, false
}

func (s *webSession) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	if !s.ownPage(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	ok, redirect := s.authorize(w, r)
	if !ok {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	if redirect {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Location", "/?view=providers")
		w.WriteHeader(http.StatusSeeOther)
		return
	}
	// Keep version polling and page-presence notifications local. Never
	// ask the feed, fetch notes, stage a download or replace this process.
	path := r.URL.Path
	switch {
	case path == "/api/update" && (r.Method == "GET" || r.Method == "HEAD"):
		r.URL.RawQuery = ""
	case path == "/api/update/using" && r.Method == "POST":
		w.WriteHeader(http.StatusNoContent)
		return
	case path == "/api/restart", path == "/api/update", strings.HasPrefix(path, "/api/update/"),
		strings.HasPrefix(path, "/api/settings/update-"):
		http.Error(w, "请在 cchouse 的扩展管理中重启或更新 Magpie", http.StatusForbidden)
		return
	}
	r.Header.Del("Cookie")
	r.Header.Del("Referer")
	r.Header.Del("Origin")
	s.page.ServeHTTP(w, r)
}

func (s *webSession) ownPage(r *http.Request) bool {
	if r.Host != s.host || r.URL.IsAbs() || !strings.HasPrefix(r.RequestURI, "/") ||
		r.Method == "CONNECT" || len(r.Header.Values("Upgrade")) != 0 {
		return false
	}
	for _, v := range r.Header.Values("Connection") {
		for _, token := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return false
			}
		}
	}
	sites, origins := r.Header.Values("Sec-Fetch-Site"), r.Header.Values("Origin")
	if len(sites) != 1 || len(origins) > 1 || (len(origins) == 1 && origins[0] != "http://"+s.host) {
		return false
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		return sites[0] == "same-origin" || sites[0] == "none"
	}
	return sites[0] == "same-origin" && len(origins) == 1
}

// The launcher sends the first byte itself on every verified Unix connection.
// C + 32 hex digits + big-endian port + 64 hex digits installs an opening.
// D + the opening id permanently selects HTTP, even on keep-alive requests.
type webListener struct {
	net.Listener
	root    func(net.Conn) bool
	page    func() http.Handler
	current *webSession // only accessed by the single Accept loop
	id      string
}
type webConn struct {
	net.Conn
	session *webSession
}
type sessionKey struct{}

func (l *webListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.root(conn) {
			conn.SetDeadline(time.Now().Add(2 * time.Second))
			var prefix [33]byte
			if _, err := io.ReadFull(conn, prefix[:]); err == nil {
				id := string(prefix[1:])
				switch prefix[0] {
				case 'C':
					if l.prepare(conn, id) {
						continue
					}
				case 'D':
					if l.current != nil && id == l.id {
						conn.SetDeadline(time.Time{})
						return &webConn{conn, l.current}, nil
					}
				}
			}
		}
		conn.Close()
	}
}
func (l *webListener) prepare(conn net.Conn, id string) bool {
	var frame [66]byte
	if _, err := io.ReadFull(conn, frame[:]); err != nil {
		return false
	}
	port := int(binary.BigEndian.Uint16(frame[:2]))
	ticket := string(frame[2:])
	if port == 0 || strings.Trim(id+ticket, "0123456789abcdef") != "" {
		return false
	}
	page := l.page()
	if l.current != nil {
		l.current.revoke()
	}
	s := newWebSession(id+".localhost:"+strconv.Itoa(port), ticket, page)
	l.current, l.id = s, id
	if _, err := conn.Write([]byte{'R'}); err != nil {
		s.revoke()
		return false
	}
	conn.SetDeadline(time.Time{})
	go func() {
		defer conn.Close()
		var b [1]byte
		conn.Read(b[:])
		s.revoke()
	}()
	return true
}
func serveWeb(l net.Listener, root func(net.Conn) bool, page func() http.Handler) {
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
		DisableGeneralOptionsHandler: true, ErrorLog: log.New(io.Discard, "", 0),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, sessionKey{}, c.(*webConn).session)
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Context().Value(sessionKey{}).(*webSession).ServeHTTP(w, r)
		}),
	}
	defer srv.Close()
	srv.Serve(&webListener{Listener: l, root: root, page: sync.OnceValue(page)})
}
