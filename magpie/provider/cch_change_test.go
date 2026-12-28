package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/settings"
)

func addition(s CCHSnapshot) map[string]string {
	return map[string]string{"preset": "anthropic", "revision": s.Revision, "name": "private label", "secret": "fixture-before"}
}

func changeCCH(t *testing.T, d *CCHDirectory, action string, fields map[string]string, want string) CCHSnapshot {
	t.Helper()
	s, code := d.Change(action, fields, func(string, bool) {})
	if code != want {
		t.Fatalf("action %s got code %q want %q", action, code, want)
	}
	b, _ := json.Marshal(s)
	if bytes.Contains(b, []byte("fixture-")) || bytes.Contains(b, []byte("private label")) {
		t.Fatal("private data in response")
	}
	return s
}

func diskCCH(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("file missing")
	}
	return b
}

func TestCCHChange(t *testing.T) {
	d := isolateCCH(t)
	start := readCCH(t, d, false, true, 0)
	add := addition(start)
	for _, key := range []string{"", "  ", "a\r\nb", strings.Repeat("x", 4097)} {
		bad := addition(start)
		bad["secret"] = key
		changeCCH(t, d, "save", bad, "invalid")
	}
	added := changeCCH(t, d, "save", add, "")
	if added.Total != 1 || added.Models != "unknown" || added.Providers[0].ModelCount != nil || added.Providers[0].Name != "Anthropic" || added.Revision == start.Revision {
		t.Fatal("missing new row")
	}
	changeCCH(t, d, "save", add, "stale")
	add["revision"] = added.Revision
	changeCCH(t, d, "save", add, "exists")
	add["id"] = added.Providers[0].ID
	add["name"] = "new label"
	delete(add, "secret")
	renamed := changeCCH(t, d, "save", add, "")
	add["revision"] = renamed.Revision
	add["secret"] = "fixture-after"
	add["base_url"] = cchAnthropic
	putCCH(t, Path()+".bad-20260101-123456", "fixture-before")
	putCCH(t, filepath.Join(filepath.Dir(Path()), ".cch-recover-12345678"), "fixture-before")
	putCCH(t, filepath.Join(filepath.Dir(Path()), ".providers.json.1234"), "fixture-before")
	putCCH(t, filepath.Join(filepath.Dir(Path()), ".providers.json.bak.2345.tmp"), "fixture-before")
	unrelated := filepath.Join(filepath.Dir(Path()), ".providers.json.bak.notes")
	putCCH(t, unrelated, "leave untouched")
	rotated := changeCCH(t, d, "save", add, "")
	if rotated.Providers[0].ID != add["id"] || rotated.Revision == renamed.Revision {
		t.Fatal("rotation")
	}
	if string(diskCCH(t, unrelated)) != "leave untouched" {
		t.Fatal("unrelated artifact")
	}
	files, _ := os.ReadDir(filepath.Dir(Path()))
	for _, f := range files {
		if bytes.Contains(diskCCH(t, filepath.Join(filepath.Dir(Path()), f.Name())), []byte("fixture-before")) {
			t.Fatal("old key retained")
		}
	}
	remove := map[string]string{"id": add["id"], "revision": rotated.Revision}
	changeCCH(t, d, "remove", map[string]string{"id": d.id("discovered", []byte("claude")), "revision": rotated.Revision}, "invalid")
	last := changeCCH(t, d, "remove", remove, "")
	if last.Total != 0 {
		t.Fatal("still present")
	}
	putCCH(t, Path(), "")
	readCCH(t, NewCCHDirectory(), false, true, 0)
}

func TestCCHLegacyAndReset(t *testing.T) {
	d := isolateCCH(t)
	const seed = `{"future":42,"providers":[{"id":"legacy","name":"old","preset":"anthropic","anthropic":"https://api.anthropic.com","headers":{"X":"fixture"}},{"id":"claude","off":true},{"id":"plain","name":"old","preset":"anthropic","anthropic":"https://api.anthropic.com","key":"fixture-old","off":true}]}`
	putCCH(t, Path(), seed)
	s := readCCH(t, d, false, true, 2)
	f := addition(s)
	f["base_url"] = cchAnthropic
	f["id"] = d.id("configured", []byte("legacy"))
	changeCCH(t, d, "save", f, "invalid")
	f["id"] = d.id("configured", []byte("plain"))
	next := changeCCH(t, d, "save", f, "")
	b := diskCCH(t, Path())
	if next.Providers[1].Enabled || !bytes.Contains(b, []byte(`"future":42`)) || !bytes.Contains(b, []byte(`"id":"claude"`)) {
		t.Fatal("unrelated state lost")
	}
	changeCCH(t, d, "reset", nil, "invalid")
	putCCH(t, Path(), "bad")
	changeCCH(t, d, "reset", nil, "invalid")
	putCCH(t, Path()+".bak", "bad")
	if err := os.Chmod(Path(), 0644); err != nil {
		t.Fatal(err)
	}
	changeCCH(t, d, "reset", nil, "storage")
	if err := os.Chmod(Path(), 0600); err != nil {
		t.Fatal(err)
	}
	changeCCH(t, d, "reset", nil, "")
	readCCH(t, d, false, true, 0)
	changeCCH(t, d, "reset", nil, "invalid")
}

func TestCCHInterrupted(t *testing.T) {
	for _, step := range []string{"backup", "main", "verify"} {
		t.Run(step, func(t *testing.T) {
			d := isolateCCH(t)
			s := changeCCH(t, d, "save", addition(readCCH(t, d, false, true, 0)), "")
			fields := map[string]string{"id": s.Providers[0].ID, "revision": s.Revision}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tx := cchMutation{before: func(label string) error {
				if label == step {
					cancel()
				}
				return nil
			}}
			_, code := d.commit(ctx, "remove", fields, tx)
			if code == "" || (step != "backup" && code != "uncertain") {
				t.Fatal("wrong interruption status")
			}
			n := 1
			if step == "verify" {
				n = 0
			}
			readCCH(t, NewCCHDirectory(), false, true, n)
			if !bytes.Equal(diskCCH(t, Path()), diskCCH(t, Path()+".bak")) {
				t.Fatal("mismatched generation")
			}
			putCCH(t, Path(), "")
			readCCH(t, NewCCHDirectory(), false, true, n)
		})
	}
}

func TestCCHLateCommit(t *testing.T) {
	for _, stage := range []string{"backup", "main"} {
		t.Run(stage, func(t *testing.T) { delayedChange(t, stage) })
	}
}

func delayedChange(t *testing.T, block string) {
	d := isolateCCH(t)
	putCCH(t, Path(), `{"providers":[]}`)
	s := readCCH(t, d, false, true, 0)
	hold := make(chan struct{})
	entered := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tx := cchMutation{before: func(stage string) error {
		if stage == block {
			close(entered)
			<-hold
		}
		return nil
	}}
	done := make(chan string, 1)
	go func() { _, code := d.runChange(ctx, "save", addition(s), tx); done <- code }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("did not reach commit")
	}
	cancel()
	if <-done != "uncertain" {
		t.Fatal("timeout")
	}
	if _, code := d.Snapshot(false); code != "unavailable" {
		t.Fatal("snapshot passed pending write")
	}
	changeCCH(t, d, "save", addition(s), "unavailable")
	close(hold)
	for i := 0; i < 100 && d.busy.Load(); i++ {
		time.Sleep(time.Millisecond * 10)
	}
	readCCH(t, d, false, true, 0)
	if !bytes.Equal(diskCCH(t, Path()), diskCCH(t, Path()+".bak")) {
		t.Fatal("late backup escaped inspection")
	}
	readCCH(t, NewCCHDirectory(), false, true, 0)
	tx.before = func(string) error { return errors.New("disk") }
	if _, code := d.commit(context.Background(), "save", addition(s), tx); code != "storage" {
		t.Fatal("pre-commit error")
	}
}

func TestCCHCommitFence(t *testing.T) {
	d := isolateCCH(t)
	s := readCCH(t, d, false, true, 0)
	fields := addition(s)
	tx := cchMutation{before: func(stage string) error {
		if stage == "backup" {
			putCCH(t, Path(), `{"providers":[],"external":1}`)
		}
		return nil
	}}
	if _, code := d.commit(context.Background(), "save", fields, tx); code != "stale" || !bytes.Contains(diskCCH(t, Path()), []byte("external")) {
		t.Fatal("external edit overwritten")
	}
	backup := Path() + ".bak"
	if err := os.Symlink(Path(), backup); err != nil {
		t.Fatal(err)
	}
	changeCCH(t, d, "save", fields, "storage")
	if !bytes.Contains(diskCCH(t, Path()), []byte("external")) {
		t.Fatal("unsafe backup followed")
	}
}

func TestCCHResetInterruptions(t *testing.T) {
	for _, stage := range []string{"providers.json.bak", "providers.json"} {
		d := isolateCCH(t)
		putCCH(t, Path(), "malformed")
		putCCH(t, Path()+".bak", "malformed")
		putCCH(t, Path()+".bad-20261114-151515", "malformed")
		tx := cchMutation{before: func(label string) error {
			if stage == label {
				return errors.New("interrupt")
			}
			return nil
		}}
		if _, code := d.commit(context.Background(), "reset", nil, tx); code != "uncertain" {
			t.Fatal("reset interruption")
		}
		if _, code := d.Snapshot(false); code != "storage" {
			t.Fatal("partial reset reported empty")
		}
		changeCCH(t, d, "reset", nil, "")
		if files, _ := os.ReadDir(filepath.Dir(Path())); len(files) != 0 {
			t.Fatal("reset artifacts")
		}
	}
}

func TestCCHQueuedTimeout(t *testing.T) {
	d := isolateCCH(t)
	fields := addition(readCCH(t, d, false, true, 0))
	cchStorage.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, code := d.runChange(ctx, "save", fields, cchMutation{})
	_, readCode := d.Snapshot(false)
	cchStorage.Unlock()
	if code != "uncertain" || readCode != "unavailable" {
		t.Fatal("queued timeout")
	}
	for i := 0; i < 100 && d.busy.Load(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	readCCH(t, d, false, true, 0)
	if _, err := os.Stat(Path()); !os.IsNotExist(err) {
		t.Fatal("late write")
	}
}

func TestCCHNoLateLearning(t *testing.T) {
	d := isolateCCH(t)
	old := cchActive
	cchActive = d
	defer func() { cchActive = old }()
	added := changeCCH(t, d, "save", addition(readCCH(t, d, false, true, 0)), "")
	// Pause at the point where LearnAuthHeader has read the old generation.
	before, err := read()
	if err != nil || len(before.Providers) != 1 {
		t.Fatal("fixture")
	}
	before.Providers[0].AuthHeader = AuthBearer
	changeCCH(t, d, "remove", map[string]string{"revision": added.Revision, "id": added.Providers[0].ID}, "")
	if store(before) == nil {
		t.Fatal("old write allowed")
	}
	putCCH(t, Path(), "")
	// Even identical empty files cannot transfer a revision between instances.
	other := readCCH(t, NewCCHDirectory(), false, true, 0)
	changeCCH(t, d, "save", addition(other), "stale")
	empty := readCCH(t, d, false, true, 0)
	changeCCH(t, d, "save", addition(empty), "")
	readCCH(t, d, false, true, 1)
}

func TestCCHLegacyID(t *testing.T) {
	d := isolateCCH(t)
	putCCH(t, Path(), `{"providers":[{"id":" Mixed ","preset":"anthropic","anthropic":"https://api.anthropic.com","key":"fixture-key","keys":[{"off":true,"key":"fixture-before"}]}]}`)
	s := readCCH(t, d, false, true, 1)
	changeCCH(t, d, "save", addition(s), "exists")
	changeCCH(t, d, "remove", map[string]string{"revision": s.Revision, "id": s.Providers[0].ID}, "")
}

func TestCCHFollowFixture(t *testing.T) {
	isolateCCH(t)
	const prefs = `{"picksJoin":["claude"],"pickedModels":{"claude":["first/gpt-5"]}}`
	putCCH(t, settings.Path(), prefs)
	p := Provider{ID: "first", Models: []string{"gpt-5"}}
	add := p
	add.Models = []string{"gpt-5", "added"}
	changed, err := JoinPicks(add, &p)
	if err != nil || len(changed) != 1 || changed[0] != "claude" || !bytes.Contains(diskCCH(t, settings.Path()), []byte("first/added")) {
		t.Fatal("positive control did not change the follow list")
	}
}

func TestCCHUnsafeArtifacts(t *testing.T) {
	for _, action := range []string{"save", "remove", "reset"} {
		for _, kind := range []string{"perms", "symlink", "hardlink"} {
			t.Run(action+"/"+kind, func(t *testing.T) {
				d := isolateCCH(t)
				s := changeCCH(t, d, "save", addition(readCCH(t, d, false, true, 0)), "")
				fields := map[string]string{"revision": s.Revision, "id": s.Providers[0].ID}
				if action == "save" {
					fields["name"] = "changed"
					fields["preset"] = "anthropic"
				}
				if action == "reset" {
					putCCH(t, Path(), "bad")
					putCCH(t, Path()+".bak", "bad")
					fields = nil
				}
				original := diskCCH(t, Path())
				path := Path() + ".bad-20261012-095544"
				target := filepath.Join(filepath.Dir(Path()), "keep")
				putCCH(t, target, "fixture")
				var err error
				switch kind {
				case "perms":
					putCCH(t, path, "fixture")
					err = os.Chmod(path, 0644)
				case "symlink":
					err = os.Symlink(target, path)
				case "hardlink":
					err = os.Link(target, path)
				}
				if err != nil {
					t.Fatal("fixture")
				}
				changeCCH(t, d, action, fields, "storage")
				for _, name := range []string{Path(), Path() + ".bak"} {
					if !bytes.Equal(original, diskCCH(t, name)) {
						t.Fatal("partial mutation")
					}
				}
				if _, err := os.Lstat(path); err != nil || string(diskCCH(t, target)) != "fixture" {
					t.Fatal("removed unsafe artifact")
				}
			})
		}
	}
}

func TestCCHExpiredWriteResult(t *testing.T) {
	d := isolateCCH(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 32; i++ {
		done := make(chan cchChangeResult, 1)
		done <- cchChangeResult{CCHSnapshot{Complete: true, Models: "empty"}, ""}
		known := make(chan CCHSnapshot, 1)
		known <- CCHSnapshot{Revision: "verified", Total: 1, Models: "unknown"}
		s, code := d.awaitChange(ctx, done, known)
		if code != "" || s.Complete || s.Revision != "verified" || s.Total != 1 || s.Models != "unknown" {
			t.Fatal("late complete write result")
		}
		if _, code := d.awaitChange(ctx, nil, nil); code != "uncertain" {
			t.Fatal("unconfirmed commit")
		}
	}
}
