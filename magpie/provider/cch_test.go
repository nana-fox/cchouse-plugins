package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/claudecode"
	"github.com/yetone/magpie/internal/plugin"
	"github.com/yetone/magpie/internal/settings"
)

func isolateCCH(t *testing.T) *CCHDirectory {
	t.Helper()
	dir := t.TempDir()
	for _, key := range []string{"XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "COPILOT_HOME", "MAGPIE_NO_ACCOUNTS"} {
		t.Setenv(key, "")
	}
	t.Setenv("HOME", dir)
	if !strings.HasPrefix(Path(), dir+"/") {
		t.Fatal("home not isolated")
	}
	Changed()
	t.Cleanup(Changed)
	return NewCCHDirectory()
}

func putCCH(t *testing.T, name, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
	Changed()
}

func readCCH(t *testing.T, d *CCHDirectory, force bool, complete bool, total int) CCHSnapshot {
	t.Helper()
	s, code := d.Snapshot(force)
	if code != "" || s.Complete != complete || s.Total != total {
		t.Fatalf("complete=%v total=%d code=%s, expected %v %d", s.Complete, s.Total, code, complete, total)
	}
	return s
}

func TestCCHSources(t *testing.T) {
	d := isolateCCH(t)
	s := readCCH(t, d, true, true, 0)
	b, _ := json.Marshal(s)
	if !strings.Contains(string(b), `"providers":[]`) || s.Models != "empty" {
		t.Fatal("empty snapshot")
	}
	for _, path := range []string{claudeCredentialsPath(), codexAuthPath(), filepath.Join(copilotConfigDir(), "github-copilot", "apps.json"), filepath.Join(copilotCLIHome(), "config.json"), filepath.Join(geminiDir(), "oauth_creds.json"), loginsPath(), plugin.ListPath(), settings.Path()} {
		putCCH(t, path, "{")
		readCCH(t, d, true, false, 0)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		Changed()
	}
	putCCH(t, plugin.ListPath(), `{"plugins":[{"spec":"unknown"}]}`)
	readCCH(t, d, true, false, 0)
	putCCH(t, plugin.ListPath(), `{"plugins":[{"spec":"unknown","off":true}]}`)
	readCCH(t, d, true, true, 0)
	putCCH(t, codexAuthPath(), `{"tokens":{"access_token":"fake"}}`)
	putCCH(t, filepath.Join(geminiDir(), "oauth_creds.json"), `{"refresh_token":"fake"}`)
	putCCH(t, filepath.Join(copilotConfigDir(), "github-copilot", "apps.json"), `{"github.com":{"oauth_token":"fake","user":"fixture"}}`)
	got := readCCH(t, d, true, true, 3)
	if got.Revision != s.Revision {
		t.Fatal("discovery changed revision")
	}
	putCCH(t, loginsPath(), "[")
	readCCH(t, d, true, false, 3)
	t.Setenv("MAGPIE_NO_ACCOUNTS", "1")
	readCCH(t, d, true, true, 0)
}

func TestCCHStorage(t *testing.T) {
	d := isolateCCH(t)
	const good = `{"providers":[{"id":"opaque","chat":"http://localhost","models":["demo"]}]}`
	putCCH(t, Path(), good)
	s := readCCH(t, d, false, true, 1)
	if s.Providers[0].ModelCount == nil || *s.Providers[0].ModelCount != 1 {
		t.Fatal("model count")
	}
	for _, p := range []string{Path() + ".bak", Path()} {
		putCCH(t, p, "bad")
		readCCH(t, d, true, true, 1)
		if b, err := os.ReadFile(p); err != nil || string(b) != good {
			t.Fatal("recovery")
		}
	}
	putCCH(t, Path(), "\xff")
	readCCH(t, d, false, true, 1)
	for _, v := range []string{"bad", "null", `{"providers":null}`, `{"providers":[null]}`} {
		putCCH(t, Path(), v)
		putCCH(t, Path()+".bak", v)
		if _, code := d.Snapshot(false); code != "storage" {
			t.Fatal("silent data loss")
		}
	}
	if err := os.Remove(Path()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(Path()+".bak", Path()); err != nil {
		t.Fatal(err)
	}
	if _, code := d.Snapshot(false); code != "storage" {
		t.Fatal("symlink accepted")
	}
}

func TestCCHRedaction(t *testing.T) {
	d := isolateCCH(t)
	var rows []string
	for i := 0; i < 35; i++ {
		rows = append(rows, fmt.Sprintf(`{"id":"hidden.internal%d","name":"hidden@example.invalid 13812345678","chat":"http://hidden.internal","key":"fake-PRIVATE"}`, i))
	}
	putCCH(t, Path(), `{"providers":[`+strings.Join(rows, ",")+`]}`)
	a := readCCH(t, d, false, true, 35)
	b := readCCH(t, d, true, true, 35)
	if len(a.Providers) != 32 || a.Revision != b.Revision || a.Models != "unknown" {
		t.Fatal("snapshot")
	}
	raw, _ := json.Marshal(a)
	for _, x := range []string{"hidden", "13812345678", "PRIVATE", "http"} {
		if strings.Contains(string(raw), x) {
			t.Fatal("private field")
		}
	}
	ids := map[string]bool{}
	for i, p := range a.Providers {
		if !regexp.MustCompile("^[0-9a-f]{32}$").MatchString(p.ID) || ids[p.ID] || p.ID != b.Providers[i].ID || p.ModelCount != nil {
			t.Fatal("unstable id or count")
		}
		ids[p.ID] = true
	}
	if readCCH(t, NewCCHDirectory(), false, true, 35).Providers[0].ID == a.Providers[0].ID {
		t.Fatal("cross-instance id")
	}
}

func TestCCHLateStatus(t *testing.T) {
	d := isolateCCH(t)
	path := claudeCredentialsPath()
	putCCH(t, path, `{"claudeAiOauth":{"accessToken":"fake-a"}}`)
	started, release := make(chan struct{}), make(chan struct{})
	d.ask = func(context.Context) cchStatus {
		close(started)
		<-release
		return cchStatus{known: true, in: true, user: "old"}
	}
	readCCH(t, d, false, false, 0)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no probe")
	}
	d.ask = func(context.Context) cchStatus { return cchStatus{known: true} }
	readCCH(t, d, true, true, 0)
	close(release)
	time.Sleep(30 * time.Millisecond)
	readCCH(t, d, false, true, 0)
	d.ask = func(context.Context) cchStatus {
		putCCH(t, path, `{"claudeAiOauth":{"accessToken":"fake-b"}}`)
		return cchStatus{known: true}
	}
	readCCH(t, d, true, false, 0)
	d.ask = func(context.Context) cchStatus { return cchStatus{known: true, in: true, user: "new"} }
	a := readCCH(t, d, true, true, 1)
	d.ask = func(context.Context) cchStatus { return cchStatus{} }
	readCCH(t, d, true, false, 1)
	putCCH(t, path, `{"claudeAiOauth":{"accessToken":"fake-c"}}`)
	readCCH(t, d, true, false, 0)
	d.ask = func(context.Context) cchStatus { return cchStatus{known: true, in: true, user: "different"} }
	b := readCCH(t, d, true, true, 1)
	if a.Providers[0].ID != b.Providers[0].ID || d.value.user != "different" {
		t.Fatal("old identity retained")
	}
	if _, err := os.Stat(loginsPath()); !os.IsNotExist(err) {
		t.Fatal("copied credentials")
	}
}

func TestCCHRefreshWindow(t *testing.T) {
	d := isolateCCH(t)
	putCCH(t, claudeCredentialsPath(), `{"claudeAiOauth":{"accessToken":"fake"}}`)
	d.ask = func(context.Context) cchStatus { return cchStatus{known: true, in: true} }
	readCCH(t, d, true, true, 1)
	for i := 0; i < 5; i++ {
		d.mu.Lock()
		d.at = time.Now().Add(-60 * time.Second)
		d.attempt = d.at
		d.mu.Unlock()
		readCCH(t, d, false, true, 1)
		deadline := time.Now().Add(time.Second)
		for {
			d.mu.Lock()
			finished := d.cancel == nil && time.Since(d.at) < time.Second
			d.mu.Unlock()
			if finished {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("background refresh missing")
			}
			time.Sleep(time.Millisecond)
		}
	}
	d.mu.Lock()
	d.at = time.Now().Add(-151 * time.Second)
	d.mu.Unlock()
	readCCH(t, d, false, false, 1)
}

func TestCCHBackupAndRevision(t *testing.T) {
	d := isolateCCH(t)
	const first = `{"providers":[{"id":"main","chat":"http://localhost","preset":"openai"}]}`
	putCCH(t, Path()+".bak", first)
	a := readCCH(t, d, false, true, 1)
	if a.Providers[0].Name != "OpenAI" {
		t.Fatal("preset")
	}
	putCCH(t, Path(), `{"providers":[{"id":"main","chat":"http://localhost","preset":"openai"},{"id":"claude","off":true}]}`)
	putCCH(t, claudeCredentialsPath(), "{")
	b := readCCH(t, d, false, true, 1)
	if b.Revision != a.Revision {
		t.Fatal("discovery settings changed manual revision")
	}
	putCCH(t, Path(), `{"providers":[]}`)
	c := readCCH(t, d, true, false, 0)
	if c.Revision == a.Revision {
		t.Fatal("missed manual change")
	}
	if raw, _ := os.ReadFile(Path() + ".bak"); string(raw) != `{"providers":[]}` {
		t.Fatal("stale backup")
	}
}

func TestCCHSaved(t *testing.T) {
	d := isolateCCH(t)
	putCCH(t, loginsPath(), `[{"agent":"claude","user":"fixture","held":true,"auth":{"claudeAiOauth":{"accessToken":"fake"}}},{"agent":"gemini","user":"local","auth":{"refresh_token":"fake"}}]`)
	s := readCCH(t, d, true, true, 1)
	if s.Providers[0].Name != "Gemini CLI" {
		t.Fatal("wrong saved provider")
	}
	putCCH(t, loginsPath(), `[{"agent":"claude","user":"fixture","on":false,"lapsed":"expired","auth":{"claudeAiOauth":{"accessToken":"fake"}}}]`)
	readCCH(t, d, true, true, 0)
}

func TestCCHStatusFlags(t *testing.T) {
	for _, tc := range []struct {
		raw       string
		code      int
		known, in bool
	}{
		{`{"loggedIn":false}`, 0, false, false},
		{`{"loggedIn":false}`, 1, true, false},
		{`{"loggedIn":false,"authMethod":"none"}`, 0, true, false},
		{`{"loggedIn":true,"logged_in":false}`, 0, false, false},
		{`{"loggedIn":true,"loggedIn":false}`, 1, false, false},
		{`{"loggedIn":true}`, 1, false, false},
		{`{"loggedIn":true}`, 0, true, true},
		{`{"logged_in":true}`, 0, true, true},
		{`{"loggedIn":false,"error":"fake"}`, 1, false, false},
		{`{"LOGGEDIN":false}`, 1, false, false},
		{`{"loggedIn":false}{}`, 1, false, false},
	} {
		v := cchParseStatus([]byte(tc.raw), tc.code)
		if v.known != tc.known || v.in != tc.in {
			t.Error("ambiguous status")
		}
	}
}

func TestCCHDamagedBackup(t *testing.T) {
	d := isolateCCH(t)
	const good = `{"providers":[{"id":"fixture","chat":"http://localhost"}]}`
	bak := Path() + ".bak"
	putCCH(t, bak, good)
	putCCH(t, Path(), "{\"name\":\"\xe4\xb8")
	readCCH(t, d, false, true, 1)
	putCCH(t, bak, "\xff")
	readCCH(t, d, true, true, 1)
	if b, _ := os.ReadFile(bak); string(b) != good {
		t.Fatal("backup was not rebuilt")
	}
	if err := os.Chmod(bak, 0644); err != nil {
		t.Fatal(err)
	}
	readCCH(t, d, false, false, 1)
	if err := os.Remove(bak); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(Path(), bak); err != nil {
		t.Fatal(err)
	}
	readCCH(t, d, false, false, 1)
	if _, err := os.Readlink(bak); err != nil {
		t.Fatal("unsafe backup touched")
	}
}

func TestCCHClearedAndRetired(t *testing.T) {
	d := isolateCCH(t)
	putCCH(t, loginsPath(), `[{"agent":"antigravity","user":"fixture","auth":{"refresh_token":"fake"}}]`)
	putCCH(t, codexAuthPath(), `{"OPENAI_API_KEY":"fake"}`)
	putCCH(t, claudeCredentialsPath(), `{"claudeAiOauth":{"accessToken":"","refreshToken":""}}`)
	readCCH(t, d, true, true, 0)
	putCCH(t, claudeCredentialsPath(), `{"claudeAiOauth":{"refreshToken":""}}`)
	readCCH(t, d, true, false, 0)
}

func TestCCHExpiredAccessOnly(t *testing.T) {
	d := isolateCCH(t)
	expiry := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1}`))
	putCCH(t, loginsPath(), fmt.Sprintf(`[{"agent":"codex","user":"fixture","on":true,"accessOnly":true,"auth":{"tokens":{"access_token":"fake.%s.fake"}}}]`, expiry))
	readCCH(t, d, true, true, 0)
}

func TestCCHConflictingIDs(t *testing.T) {
	d := isolateCCH(t)
	const main = `{"providers":[{"id":"a","chat":"http://localhost"},{"id":"A","chat":"http://localhost"}]}`
	const bak = `{"providers":[]}`
	putCCH(t, Path(), main)
	putCCH(t, Path()+".bak", bak)
	if _, code := d.Snapshot(false); code != "storage" {
		t.Fatal("conflicting IDs")
	}
	for path, want := range map[string]string{Path(): main, Path() + ".bak": bak} {
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Fatal("configuration rolled back")
		}
	}
}

func TestCCHExpiredDiscovery(t *testing.T) {
	d := isolateCCH(t)
	putCCH(t, claudeCredentialsPath(), `{"claudeAiOauth":{"accessToken":"fake"}}`)
	d.ask = func(context.Context) cchStatus {
		t.Fatal("expired discovery must not probe")
		return cchStatus{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Reproduce the completed-worker branch with both channels ready.
	// Never rely on a random select or on a real filesystem delay.
	partial := make(chan CCHSnapshot, 1)
	done := make(chan CCHSnapshot, 1)
	got, code := d.collect(ctx, true, partial)
	if code != "" {
		t.Fatal(code)
	}
	done <- got
	<-ctx.Done()
	s := <-done
	if s.Complete || s.Models != "unknown" || s.Total != 0 {
		t.Fatalf("expired discovery: complete=%v models=%s total=%d", s.Complete, s.Models, s.Total)
	}
}

func TestCCHStoreRequiresConsole(t *testing.T) {
	d := isolateCCH(t)
	save := cchActive
	cchActive = d
	defer func() { cchActive = save }()
	t.Setenv("CCH_CONSOLE", "")
	if err := store(file{}); err == nil || err.Error() != "read-only extension" {
		t.Fatal("legacy mode allowed a write")
	}
	if _, err := os.Stat(Path()); !os.IsNotExist(err) {
		t.Fatal("legacy mode touched the catalog")
	}
	t.Setenv("CCH_CONSOLE", "1")
	if err := store(file{}); err != nil {
		t.Fatal(err)
	}
}

func TestCCHClaudeIsolated(t *testing.T) {
	d := isolateCCH(t)
	putCCH(t, claudeCredentialsPath(), `{"claudeAiOauth":{"accessToken":"fake"}}`)
	calls := 0
	d.ask = func(context.Context) cchStatus {
		calls++
		return cchStatus{known: true, in: true, user: "fixture"}
	}
	readCCH(t, d, true, true, 1)
	putCCH(t, Path(), `{"providers":[{"id":"claude","isolated":true}]}`)
	readCCH(t, d, true, true, 0)
	if _, _, out := d.identity(); !out || calls != 1 {
		t.Fatal("isolated account must not probe or reuse the previous CLI identity")
	}
	// A damaged CLI file would make the snapshot incomplete if it were read.
	putCCH(t, claudeCredentialsPath(), "{")
	readCCH(t, d, true, true, 0)
	putCCH(t, Path(), `{"providers":[]}`)
	readCCH(t, d, true, false, 0)
	putCCH(t, claudeCredentialsPath(), `{"claudeAiOauth":{"accessToken":"fake"}}`)
	d.ask = func(context.Context) cchStatus {
		putCCH(t, Path(), `{"providers":[{"id":"claude","isolated":true}]}`)
		return cchStatus{known: true, in: true, user: "late"}
	}
	if v, state := d.status(context.Background(), true); v.in || state != cchUnknown {
		t.Fatal("published CLI status after isolation was enabled")
	}
	readCCH(t, d, true, true, 0)
}

func TestCCHProviderTimer(t *testing.T) {
	d := isolateCCH(t)
	const config = `{"providers":[{"id":"fixture","chat":"http://localhost","off":true,"offUntil":"2000-01-01T00:00:00Z"}]}`
	putCCH(t, Path(), config)
	s := readCCH(t, d, true, true, 1)
	if !s.Providers[0].Enabled {
		t.Fatal("expired timer should match the gateway's provider list")
	}
	if b, err := os.ReadFile(Path()); err != nil || string(b) != config {
		t.Fatal("recheck rewrote the timed provider")
	}
}

func TestCCHClaudeRefusalWritesRequireConsole(t *testing.T) {
	d := isolateCCH(t)
	save, keychain := cchActive, claudeKeychain
	cchActive, claudeKeychain = d, false
	defer func() { cchActive, claudeKeychain = save, keychain }()
	const auth = `{"claudeAiOauth":{"accessToken":"fixture","refreshToken":"fixture-refresh"}}`
	putCCH(t, claudeCredentialsPath(), auth)
	l := savedLogin{Agent: "claude", User: "fixture", Held: true, Auth: json.RawMessage(auth)}
	version := claudeLoginVersion(l)
	if !doubtClaudeLogin(&l, version, time.Now().Add(-24*time.Hour)) || !claudeRetryDue(l, time.Now()) {
		t.Fatal("fixture must be due for retry")
	}
	raw, err := json.Marshal([]savedLogin{l})
	if err != nil {
		t.Fatal(err)
	}
	putCCH(t, loginsPath(), string(raw))
	check := func() savedLogin {
		t.Helper()
		ls, err := readLoginsFile()
		if err != nil || len(ls) != 1 {
			t.Fatal("unreadable fixture")
		}
		return ls[0]
	}
	t.Setenv("CCH_CONSOLE", "")
	if claudeOwnRefused(l.User) == "" {
		t.Fatal("read-only mode claimed a retry")
	}
	NoteClaudeSignInWorked(l.User, version, false)
	if b, err := os.ReadFile(loginsPath()); err != nil || string(b) != string(raw) {
		t.Fatal("read-only mode rewrote the saved refusal")
	}
	t.Setenv("CCH_CONSOLE", "1")
	if claudeOwnRefused(l.User) != "" || check().Retries != 1 {
		t.Fatal("console did not claim a retry")
	}
	NoteClaudeSignInWorked(l.User, version, false)
	if check().Lapsed != "" {
		t.Fatal("console did not clear refusal")
	}
	t.Setenv("CCH_CONSOLE", "")
	NoteClaudeSignInFailure(l.User, version, claudeAuthLapse)
	if check().Lapsed != "" {
		t.Fatal("read-only mode saved a refusal")
	}
	t.Setenv("CCH_CONSOLE", "1")
	NoteClaudeSignInFailure(l.User, version, claudeAuthLapse)
	if check().Lapsed == "" {
		t.Fatal("console did not save a refusal")
	}
}

func TestCCHReadOnlyLoginMetadata(t *testing.T) {
	d := isolateCCH(t)
	save := cchActive
	cchActive = d
	defer func() { cchActive = save }()
	const saved = `[{"agent":"plugin:fixture","user":"fixture","home":"first"}]`
	const legacy = `{"uid":"fixture","token":"fake","machine_id":"fixture"}`
	path := filepath.Join(filepath.Dir(Path()), "qoder.json")
	putCCH(t, path, legacy)
	putCCH(t, loginsPath(), saved)
	change := func() {
		keepPluginPlan(plugin.Provider{ID: "fixture"}, "first", "paid")
		notePluginLapseOf("plugin:fixture", "first", 401, toldNow, func(string) string { return "expired" })
		if err := migrateQoder(); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CCH_CONSOLE", "")
	change()
	for name, want := range map[string]string{path: legacy, loginsPath(): saved} {
		if b, err := os.ReadFile(name); err != nil || string(b) != want {
			t.Fatal("read-only mode changed login metadata")
		}
	}
	t.Setenv("CCH_CONSOLE", "1")
	change()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("console did not migrate legacy file")
	}
	ls, err := readLoginsFile()
	if err != nil || len(ls) != 2 {
		t.Fatal("console did not retain both logins")
	}
	for _, l := range ls {
		if l.Agent == "plugin:fixture" && l.Plan == "paid" && l.Lapsed == "expired" {
			return
		}
	}
	t.Fatal("console did not keep plugin status")
}

func TestCCHClaudeDownloadPolicy(t *testing.T) {
	isolateCCH(t)
	t.Setenv("CCH_PLUGIN_SOCKET", "unused")
	defer ClaudeExecutableForTest(func() string { return "" })()
	original, previous := downloadClaudeCode, claudeCodeFetch.run
	claudeCodeFetch.run = nil
	defer func() { downloadClaudeCode, claudeCodeFetch.run = original, previous }()
	var installs atomic.Int32
	downloadClaudeCode = func(context.Context) error { installs.Add(1); return nil }
	if started, err := FetchClaudeCode(); started || err != claudecode.ErrDownloadOff || claudeCodeFetch.run != nil {
		t.Fatal("automatic fetch must be refused before starting an installer")
	}
	// As in 6072, the explicit sign-in installer is a separate choice.
	cli, missing := missingCLI("claude")
	if !missing || cli.native == nil {
		t.Fatal("expected the sign-in installer to remain available")
	}
	if err := cli.native(t.Context()); err != nil || installs.Load() != 1 {
		t.Fatalf("sign-in installer: calls=%d err=%v", installs.Load(), err)
	}
}
