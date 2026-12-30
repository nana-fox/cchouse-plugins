package gui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestCCHUpdateChecks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	var requests atomic.Int32
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "fixture", http.StatusNotFound)
	}))
	defer feed.Close()
	t.Setenv("MAGPIE_UPDATE_FEED", feed.URL)
	t.Setenv("CCH_PLUGIN_SOCKET", "fixture")
	for _, console := range []string{"", "1"} {
		t.Setenv("CCH_CONSOLE", console)
		u := &updater{}
		u.check()
		if u.begin() || u.download() || u.state != "" || !u.asked.IsZero() {
			t.Fatal("plugin entered the update check")
		}
		u.run() // even a direct call must not ask the feed
		if requests.Load() != 0 || u.state != "" {
			t.Fatal("plugin contacted the feed or changed update status")
		}
	}
	t.Setenv("CCH_PLUGIN_SOCKET", "")
	u := &updater{}
	if !u.begin() || !u.asking() {
		t.Fatal("standalone check did not start")
	}
	u.run()
	if requests.Load() == 0 || u.asking() {
		t.Fatal("standalone check did not reach the test feed and finish")
	}
}

func TestCCHUpdateInstallAndRestart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	old, reexec := updates, webReexec.Load()
	defer func() { updates = old; webReexec.Store(reexec) }()
	for _, restart := range []bool{false, true} {
		// The web restart path only sets a flag. Never relaunch a process.
		webReexec.Store(false)
		dir := t.TempDir()
		exe := filepath.Join(dir, "fixture")
		updates = &updater{exe: exe, staged: exe + ".new"}
		for name, data := range map[string]string{exe: "old", updates.staged: "new"} {
			if err := os.WriteFile(name, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		apply := func() bool {
			if restart {
				return restartAs(true, false, "", false, false)
			}
			return updates.install(true)
		}
		check := func(want string) {
			t.Helper()
			if b, err := os.ReadFile(exe); err != nil || string(b) != want {
				t.Fatalf("restart=%v, expected %s fixture, got %q (%v)", restart, want, b, err)
			}
		}
		t.Setenv("CCH_PLUGIN_SOCKET", "fixture")
		for _, console := range []string{"", "1"} {
			t.Setenv("CCH_CONSOLE", console)
			if apply() || updates.installed || webReexec.Load() {
				t.Fatal("plugin accepted an update")
			}
			check("old")
		}
		t.Setenv("CCH_PLUGIN_SOCKET", "")
		if !apply() || !updates.installed || webReexec.Load() != restart {
			t.Fatalf("standalone update failed, restart=%v: %s", restart, updates.err)
		}
		check("new")
	}
}
