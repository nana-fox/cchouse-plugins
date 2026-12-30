package provider

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestCCHConsoleProviderWrites(t *testing.T) {
	d := isolateCCH(t)
	cchActive = d
	t.Cleanup(func() { cchActive = nil })
	d.ask = func(context.Context) cchStatus { return cchStatus{known: true, in: true, user: "test"} }
	putCCH(t, claudeCredentialsPath(), `{"claudeAiOauth":{"accessToken":"fake"}}`)
	putCCH(t, Path(), `{"providers":[]}`)
	p := Provider{ID: "sample", Name: "Sample", Chat: "http://127.0.0.1:18881/v1", Key: "fake", Models: []string{"demo"}}
	before := func() string {
		b, err := os.ReadFile(Path())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	empty := before()
	if Save(p) == nil || SavePicks(p) == nil || CCHConsole(context.Background()).SavePicks(p) == nil || before() != empty {
		t.Fatal("unprivileged write")
	}
	allowed := true
	ctx := CCHWithConsole(context.Background(), func(save func() error) error {
		if !allowed {
			return errors.New("revoked")
		}
		return save()
	})
	editor := CCHConsole(ctx)
	if _, err := Add(p); err == nil || before() != empty {
		t.Fatal("ordinary add must stay read-only")
	}
	if id, err := editor.Add(p, ""); err != nil || id != p.ID {
		t.Fatal("new provider", id, err)
	}
	if id, err := editor.Add(p, p.ID); err != nil || id == p.ID {
		t.Fatal("copy", id, err)
	} else if err := editor.Delete(id); err != nil {
		t.Fatal(err)
	}
	stored := before()
	if !strings.Contains(stored, "sample") || strings.Contains(stored, "claude") || strings.Contains(stored, "accessToken") {
		t.Fatal("unexpected persisted source")
	}
	snapshot := readCCH(t, d, true, true, 2)
	if snapshot.Providers[0].Kind != "subscription" && snapshot.Providers[1].Kind != "subscription" {
		t.Fatal("subscription disappeared")
	}
	if Delete("sample") == nil || SetOff("sample", true) == nil || editor.Delete("claude") == nil || editor.SetOff("claude", true) == nil || before() != stored {
		t.Fatal("other writers or subscription changed")
	}
	p.Name = "Edited"
	allowed = false
	if editor.SavePicks(p) == nil || before() != stored {
		t.Fatal("interrupted save changed main file")
	}
	allowed = true
	if err := editor.SavePicks(p); err != nil {
		t.Fatal(err)
	}
	Changed()
	if f, ok, err := cchRecover(); err != nil || !ok || len(f.Providers) != 1 || f.Providers[0].Name != "Edited" {
		t.Fatal("saved state could not be reloaded")
	}
	if err := editor.SetOff(p.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := editor.Delete(p.ID); err != nil {
		t.Fatal(err)
	}
	if got := readCCH(t, d, true, true, 1); got.Providers[0].Kind != "subscription" {
		t.Fatal("deletion lost subscription")
	}
}
