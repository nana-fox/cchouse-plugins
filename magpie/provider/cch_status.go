package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/yetone/magpie/internal/proc"
	"github.com/yetone/magpie/internal/settings"
)

type cchStatus struct {
	known, in  bool
	user, plan string
}
type cchVersion = [32]byte

type cchIdentity struct {
	mu          sync.Mutex
	generation  uint64
	version     cchVersion
	value       cchStatus
	at, attempt time.Time
	failed      bool
	cancel      context.CancelFunc
	ask         func(context.Context) cchStatus
}

// A file's metadata can survive an account switch. Keep only a digest.
func cchCredential() (cchVersion, cchState) {
	// Check before both reads of a probe, including one that was already
	// running when the provider was isolated.
	if ClaudeIsolated() {
		return cchVersion{}, cchAbsent
	}
	b, err := cchReadFile(claudeCredentialsPath(), false)
	if os.IsNotExist(err) {
		return cchVersion{}, cchAbsent
	}
	var raw map[string]json.RawMessage
	if err != nil || json.Unmarshal(b, &raw) != nil || raw == nil {
		return cchVersion{}, cchUnknown
	}
	if _, exists := raw["claudeAiOauth"]; !exists {
		return cchVersion{}, cchAbsent
	}
	var auth claudeAuth
	if json.Unmarshal(raw["claudeAiOauth"], &auth) != nil {
		return cchVersion{}, cchUnknown
	}
	if strings.TrimSpace(auth.AccessToken) == "" {
		var cleared struct {
			Access  *string `json:"accessToken"`
			Refresh *string `json:"refreshToken"`
		}
		if json.Unmarshal(raw["claudeAiOauth"], &cleared) != nil {
			return cchVersion{}, cchUnknown
		}
		if cleared.Access != nil && cleared.Refresh != nil && *cleared.Access == "" && *cleared.Refresh == "" {
			return cchVersion{}, cchAbsent
		}
		return cchVersion{}, cchUnknown
	}
	return sha256.Sum256(b), cchPresent
}

func (d *CCHDirectory) invalidateLocked() {
	d.generation++
	if d.cancel != nil {
		d.cancel()
		d.cancel = nil
	}
}

func (d *CCHDirectory) status(ctx context.Context, force bool) (cchStatus, cchState) {
	// A concurrent reader can be descheduled between reading the file
	// and entering the lock. It must not roll the version back.
	d.mu.Lock()
	before := d.generation
	d.mu.Unlock()
	version, state := cchCredential()
	d.mu.Lock()
	if !force && before != d.generation {
		defer d.mu.Unlock()
		if version == d.version {
			return d.value, cchUnknown
		}
		return cchStatus{}, cchUnknown
	}
	if d.version != version || state != cchPresent {
		d.invalidateLocked()
		d.version, d.value, d.at, d.attempt = version, cchStatus{}, time.Time{}, time.Time{}
	}
	if state != cchPresent {
		d.mu.Unlock()
		return cchStatus{}, state
	}
	if force || (d.cancel == nil && time.Since(d.attempt) >= 30*time.Second) {
		d.invalidateLocked()
		gen, ask := d.generation, d.ask
		parent := context.Background()
		if force {
			parent = ctx
		}
		probe, cancel := context.WithTimeout(parent, 5*time.Second)
		d.cancel = cancel
		run := func() {
			defer cancel()
			result := ask(probe)
			after, read := cchCredential()
			d.mu.Lock()
			if gen != d.generation {
				d.mu.Unlock()
				return
			}
			d.cancel = nil
			d.attempt = time.Now()
			d.failed = true
			if read != cchPresent || after != version {
				d.value, d.attempt = cchStatus{}, time.Time{}
			} else if result.known && probe.Err() == nil {
				d.value, d.at, d.failed = result, d.attempt, false
			}
			d.mu.Unlock()
			Changed()
		}
		if force {
			d.mu.Unlock()
			run()
			d.mu.Lock()
		} else {
			go run()
		}
	}
	defer d.mu.Unlock()
	if version != d.version {
		return cchStatus{}, cchUnknown
	}
	if !d.value.known || d.failed || time.Since(d.at) >= 150*time.Second {
		return d.value, cchUnknown
	}
	if !d.value.in {
		return d.value, cchAbsent
	}
	return d.value, cchPresent
}

// Inference never waits for a probe, including the first one. It can use
// credentials optimistically until an explicit negative answer arrives.
func (d *CCHDirectory) identity() (string, string, bool) {
	if settings.AccountDiscoveryOff() || leftAlone("claude") {
		return "", "", true
	}
	v, state := d.status(context.Background(), false)
	return v.user, v.plan, state == cchAbsent || (v.known && !v.in)
}

func cchStandIn(ls []savedLogin) string {
	var usable []savedLogin
	for _, l := range ls {
		if l.Agent == "claude" && !l.Held && l.Hidden == "" && claudeSignedOut(l) == "" {
			usable = append(usable, l)
		}
	}
	return claudeStandIn(usable)
}

type cchOutput struct {
	data     bytes.Buffer
	overflow bool
}

func (b *cchOutput) Write(p []byte) (int, error) {
	if len(p)+b.data.Len() > 64<<10 {
		b.overflow = true
		return 0, errCCHStorage
	}
	return b.data.Write(p)
}

func cchAsk(ctx context.Context) cchStatus {
	path, err := exec.LookPath("claude")
	if err != nil {
		return cchStatus{}
	}
	cmd := proc.ProbeContext(ctx, path, "auth", "status", "--json")
	cmd.Env = append(withoutClaudeWiring(os.Environ()), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1")
	cmd.WaitDelay = 500 * time.Millisecond
	var out cchOutput
	cmd.Stdout = &out
	err = cmd.Run()
	code := 0
	if err != nil {
		e, ok := err.(*exec.ExitError)
		if !ok || e.ExitCode() != 1 {
			return cchStatus{}
		}
		code = 1
	}
	if out.overflow || ctx.Err() != nil || !utf8.Valid(out.data.Bytes()) {
		return cchStatus{}
	}
	return cchParseStatus(out.data.Bytes(), code)
}

// A bare false with exit 0 can be the launcher's missing-binary stub.
// Reject conflicting flags and duplicate keys before trusting either exit.
func cchParseStatus(data []byte, code int) cchStatus {
	dec := json.NewDecoder(bytes.NewReader(data))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return cchStatus{}
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		k, err := dec.Token()
		key, ok := k.(string)
		if err != nil || !ok || fields[key] != nil {
			return cchStatus{}
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return cchStatus{}
		}
		fields[key] = raw
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return cchStatus{}
	}
	if _, err := dec.Token(); err != io.EOF || fields["error"] != nil {
		return cchStatus{}
	}
	flag, alt := fields["loggedIn"], fields["logged_in"]
	if flag == nil {
		flag = alt
	} else if alt != nil && !bytes.Equal(flag, alt) {
		return cchStatus{}
	}
	var method, email, plan string
	for k, dst := range map[string]*string{"authMethod": &method, "email": &email, "subscriptionType": &plan} {
		if v := fields[k]; v != nil && json.Unmarshal(v, dst) != nil {
			return cchStatus{}
		}
	}
	switch string(flag) {
	case "false":
		return cchStatus{known: code == 1 || (code == 0 && method == "none")}
	case "true":
		if code == 0 {
			return cchStatus{known: true, in: true, user: strings.TrimSpace(email), plan: strings.TrimSpace(plan)}
		}
	}
	return cchStatus{}
}
