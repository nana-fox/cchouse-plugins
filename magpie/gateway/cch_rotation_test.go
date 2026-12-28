package gateway

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

func TestCCHRotateCreditRest(t *testing.T) {
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("PATH", h)
	t.Setenv("MAGPIE_NO_ACCOUNTS", "1")
	provider.Changed()
	defer provider.Changed()
	const pair = `{"providers":[{"id":"one","name":"first","key":"fixture-old","anthropic":"https://api.anthropic.com","preset":"anthropic","models":["demo"]},{"id":"two","name":"second","key":"fixture-other","anthropic":"https://api.anthropic.com","preset":"anthropic","models":["demo"]}]}`
	if os.MkdirAll(filepath.Dir(provider.Path()), 0700) != nil || os.WriteFile(provider.Path(), []byte(pair), 0600) != nil {
		t.Fatal("fixture")
	}
	d := provider.NewCCHDirectory()
	s := New()
	initial, code := d.Snapshot(false)
	if code != "" || initial.Total != 2 {
		t.Fatal("snapshot")
	}
	c := candidate{p: provider.Provider{ID: "one", Name: "first", Key: "fixture-old", Anthropic: "https://api.anthropic.com"}, model: "demo", rest: "one"}
	pairOrder := []candidate{c, {p: provider.Provider{ID: "two"}, rest: "two", model: "demo"}}
	assertFirst := func(want string) {
		t.Helper()
		if firstAwake(pairOrder).rest != want {
			t.Fatal("unexpected first available provider")
		}
	}
	assertFirst("one")
	r := s.restAfter(c, http.StatusPaymentRequired, http.Header{}, []byte(`{"error":{"message":"Your organization has no prepaid credits remaining.","type":"insufficient_quota","code":"credit_balance_exhausted"}}`))
	if !keptRest(r) {
		t.Fatal("credit refusal did not persist")
	}
	assertFirst("two")
	fields := map[string]string{"revision": initial.Revision, "id": initial.Providers[0].ID, "preset": "anthropic", "name": "changed"}
	next, code := d.Change("save", fields, s.CCHCredentialChanged)
	if _, ok := RestOf("one"); !ok || code != "" {
		t.Fatal("rename cleared cooldown")
	}
	assertFirst("two")
	fields["revision"] = next.Revision
	fields["secret"] = "fixture-new"
	fields["base_url"] = "https://relay.invalid/tenant"
	s.markUnfit("one", "demo", provider.Anthropic)
	s.markNoChannel("one", "other", provider.Anthropic)
	s.markUnfit("two", "demo", provider.Anthropic)
	_, code = d.Change("save", fields, s.CCHCredentialChanged)
	if _, ok := RestOf("one"); ok || code != "" {
		t.Fatal("credential rotation did not clear cooldown")
	}
	assertFirst("one")
	if !s.fits("one", "demo", provider.Anthropic) || !s.fits("one", "other", provider.Anthropic) || s.fits("two", "demo", provider.Anthropic) {
		t.Fatal("protocol state not scoped to the changed endpoint")
	}
	restingUntil.Lock()
	restingUntil.m, restingUntil.note = map[string]time.Time{}, map[string]Rest{}
	restingUntil.Unlock()
	restsLoaded.Lock()
	delete(restsLoaded.from, restsPath())
	restsLoaded.Unlock()
	loadRests()
	assertFirst("one")
	if _, ok := RestOf("one"); ok {
		t.Fatal("cooldown returned on reload")
	}
}
