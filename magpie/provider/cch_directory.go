package provider

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/yetone/magpie/internal/plugin"
)

type CCHProvider struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Source     string `json:"source"`
	Kind       string `json:"kind"`
	ModelCount *int   `json:"model_count"`
	Enabled    bool   `json:"enabled"`
}
type CCHSnapshot struct {
	Revision  string        `json:"revision"`
	Models    string        `json:"models"`
	Complete  bool          `json:"complete"`
	Total     int           `json:"total"`
	Providers []CCHProvider `json:"providers"`
}
type CCHDirectory struct {
	cchIdentity
	salt [32]byte
	busy atomic.Bool
}

// Set once in the socket entrypoint before serving or creating the gateway.
var cchActive *CCHDirectory

func NewCCHDirectory() *CCHDirectory {
	d := &CCHDirectory{}
	rand.Read(d.salt[:])
	d.ask = cchAsk
	return d
}

func StartCCHDirectory() *CCHDirectory {
	plugin.ListInBackground(false)
	cchActive = NewCCHDirectory()
	_, _, _ = cchRecover()
	return cchActive
}

func (d *CCHDirectory) id(domain string, data []byte) string {
	m := hmac.New(sha256.New, d.salt[:])
	m.Write([]byte(domain + "\x00"))
	m.Write(data)
	return hex.EncodeToString(m.Sum(nil)[:16])
}

func cchLabel(p Provider) (string, string, string) {
	if p.Account == nil {
		name := map[string]string{"anthropic": "Anthropic", "openai": "OpenAI", "google": "Google", "openrouter": "OpenRouter", "deepseek": "DeepSeek"}[p.Preset]
		if name == "" || (p.Preset == "anthropic" && p.Anthropic != cchAnthropic) {
			name = "自定义服务"
		}
		return name, "configured", "api"
	}
	name := map[string]string{"claude": "Claude Code", "codex": "ChatGPT", "gemini": "Gemini CLI", "copilot": "Copilot", ChatGPTAPIID: "OpenAI", "antigravity": "Google"}[p.ID]
	if name == "" || p.IsPlugin() {
		return "其他扩展来源", "discovered", "other"
	}
	if p.ID == ChatGPTAPIID {
		return name, "discovered", "api"
	}
	return name, "discovered", "subscription"
}

// The gateway copies provider names into model labels. Keep user input
// local even on that separate surface. assembleProviders owns the slice.
func cchGatewayProviders(all []Provider) []Provider {
	if cchActive != nil {
		names := map[string]int{}
		for i, p := range all {
			if p.Account != nil {
				continue
			}
			name, _, _ := cchLabel(p)
			names[name]++
			if p.Preset == "anthropic" {
				all[i].Name = name
				if names[name] > 1 {
					all[i].Name += " " + strconv.Itoa(names[name])
				}
			}
		}
	}
	return all
}

func (d *CCHDirectory) render(rev string, all []Provider, complete bool) CCHSnapshot {
	s := CCHSnapshot{Revision: rev, Models: "empty", Complete: complete, Total: len(all), Providers: []CCHProvider{}}
	names := map[string]int{}
	for _, p := range all {
		name, source, kind := cchLabel(p)
		names[name]++
		if names[name] > 1 {
			name += " " + strconv.Itoa(names[name])
		}
		row := CCHProvider{ID: d.id(source, []byte(p.ID)), Name: name, Source: source, Kind: kind, Enabled: !p.Off}
		_, fetched := p.Fetched()
		if p.Account != nil || fetched || len(p.Models) > 0 || p.ServesNone() {
			n := len(p.Exposed())
			row.ModelCount = &n
			if row.Enabled && n > 0 {
				s.Models = "available"
			}
		} else if row.Enabled && s.Models == "empty" {
			s.Models = "unknown"
		}
		if len(s.Providers) < 32 {
			s.Providers = append(s.Providers, row)
		}
	}
	if !complete && s.Models == "empty" {
		s.Models = "unknown"
	}
	return s
}

// One slow filesystem operation must not create a new blocked worker for
// each poll. Publish the manual snapshot first, before probing agents.
func (d *CCHDirectory) Snapshot(force bool) (CCHSnapshot, string) {
	if !d.busy.CompareAndSwap(false, true) {
		return CCHSnapshot{}, "unavailable"
	}
	limit := 3500 * time.Millisecond
	if force {
		limit = 7 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	type result struct {
		s    CCHSnapshot
		code string
	}
	done := make(chan result, 1)
	partial := make(chan CCHSnapshot, 1)
	go func() {
		s, code := d.collect(ctx, force, partial, "")
		d.busy.Store(false)
		done <- result{s, code}
	}()
	select {
	case r := <-done:
		// Completion and cancellation can both be ready before select.
		if ctx.Err() == nil {
			return r.s, r.code
		}
	case <-ctx.Done():
	}
	d.mu.Lock()
	d.invalidateLocked()
	d.failed = true
	d.mu.Unlock()
	select {
	case s := <-partial:
		return s, ""
	default:
		return CCHSnapshot{}, "unavailable"
	}
}

func (d *CCHDirectory) collect(ctx context.Context, force bool, partial chan<- CCHSnapshot, expected string) (CCHSnapshot, string) {
	if force {
		Changed()
	}
	f, complete, err := cchRecover()
	if err != nil {
		return CCHSnapshot{}, "storage"
	}
	manual, picks := ownOf(f)
	own := ownFile{manual, picks, f.Order, keysTimed(manual)}
	raw, err := json.Marshal(manual)
	if err != nil {
		return CCHSnapshot{}, "storage"
	}
	rev := d.id("manual", raw)
	if expected != "" && expected != rev {
		return CCHSnapshot{}, "uncertain"
	}
	partial <- d.render(rev, assembleProviders(own, nil), false)
	accounts, known := d.discover(ctx, own, force)
	if force {
		Changed()
	}
	return d.render(rev, assembleProviders(own, accounts), complete && known), ""
}
