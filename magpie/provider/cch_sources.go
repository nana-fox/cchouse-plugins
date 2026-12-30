package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/jsonc"
	"github.com/yetone/magpie/internal/appdir"
	"github.com/yetone/magpie/internal/plugin"
	"github.com/yetone/magpie/internal/settings"
)

type cchState byte

const (
	cchUnknown cchState = iota
	cchAbsent
	cchPresent
	cchSkipped
)

func cchJSON(path string, dst any) cchState {
	b, err := cchReadFile(path, false)
	if os.IsNotExist(err) {
		return cchAbsent
	}
	if path == filepath.Join(copilotCLIHome(), "config.json") {
		b = jsonc.ToJSON(b)
	}
	if err != nil || strings.TrimSpace(string(b)) == "null" || json.Unmarshal(b, dst) != nil {
		return cchUnknown
	}
	return cchPresent
}

func cchPlugins() cchState {
	var list plugin.List
	state := cchJSON(plugin.ListPath(), &list)
	if state != cchPresent {
		return state
	}
	for _, entry := range list.Plugins {
		if !entry.Off {
			return cchUnknown
		}
	}
	return cchSkipped
}

func cchCodex() (Provider, cchState) {
	home := appdir.CodexHome()
	if _, err := readCodexStoreSetting(home); err != nil {
		return Provider{}, cchUnknown
	}
	b, _, err := readCodexLogin(home, true)
	if os.IsNotExist(err) {
		return Provider{}, cchAbsent
	}
	var a codexAuth
	if err != nil || json.Unmarshal(b, &a) != nil {
		return Provider{}, cchUnknown
	}
	if a.AuthMode == "apikey" {
		return Provider{}, cchAbsent
	}
	if a.Tokens.AccessToken == "" {
		var key struct {
			Key string `json:"OPENAI_API_KEY"`
		}
		if json.Unmarshal(b, &key) == nil && key.Key != "" && a.AuthMode == "" {
			return Provider{}, cchAbsent
		}
		return Provider{}, cchUnknown
	}
	return codexProvider(&Account{Agent: "codex", Stream: true, User: codexUser(jwtClaims(a.Tokens.IDToken))}), cchPresent
}

func cchCopilot() (Provider, cchState) {
	cfg := copilotConfigDir()
	uncertain := false
	for _, name := range []string{"apps.json", "hosts.json"} {
		var apps map[string]copilotApp
		switch cchJSON(filepath.Join(cfg, "github-copilot", name), &apps) {
		case cchUnknown:
			uncertain = true
		case cchPresent:
			for _, app := range apps {
				if app.Token == "" {
					uncertain = true
				}
			}
		}
	}
	var cli struct {
		Last   *copilotCLIUser   `json:"lastLoggedInUser"`
		Users  []copilotCLIUser  `json:"loggedInUsers"`
		Tokens map[string]string `json:"copilotTokens"`
	}
	state := cchJSON(filepath.Join(copilotCLIHome(), "config.json"), &cli)
	if state == cchUnknown {
		uncertain = true
	}
	gh, ghe := copilotEditorLogins(cfg)
	app, ok := copilotCLILoginIn(copilotCLIHome(), nil)
	if !ok && (cli.Last != nil || len(cli.Users) > 0 || len(cli.Tokens) > 0) {
		uncertain = true
	}
	if gh != nil {
		app, ok = *gh, true
	} else if !ok && ghe != nil {
		app, ok = *ghe, true
	}
	var p Provider
	if ok {
		p = copilotProvider(app, "")
	}
	if uncertain {
		return p, cchUnknown
	}
	if ok {
		return p, cchPresent
	}
	return p, cchAbsent
}

func cchGemini() (Provider, cchState) {
	var auth googleAuth
	state := cchJSON(filepath.Join(geminiDir(), "oauth_creds.json"), &auth)
	if state != cchPresent {
		return Provider{}, state
	}
	if auth.RefreshToken == "" {
		return Provider{}, cchUnknown
	}
	acct, ok := geminiOwnLogin()
	if !ok {
		return Provider{}, cchUnknown
	}
	var names struct{ Active string }
	p := googleProvider(acct, "")
	if cchJSON(filepath.Join(geminiDir(), "google_accounts.json"), &names) == cchUnknown {
		return p, cchUnknown
	}
	return p, cchPresent
}

func cchSaved(l savedLogin) (Provider, bool) {
	switch l.Agent {
	case "claude":
		if !l.Held && claudeSignedOut(l) == "" {
			return claudeProvider(&Account{Agent: "claude", User: l.User, standIn: true}), true
		}
	case "codex":
		var auth codexAuth
		if json.Unmarshal(l.Auth, &auth) == nil && auth.Tokens.AccessToken != "" {
			// These tokens are never refreshed. A known expiry is conclusive.
			if accessTokenRunOut(auth.Tokens.AccessToken, time.Now()) {
				return Provider{}, true
			}
			return codexProvider(&Account{Agent: "codex", User: l.User, standIn: true}), true
		}
	case ChatGPTAPIID:
		if _, ok := siwcSaved(l); ok {
			return siwcProvider(Login{User: l.User}), true
		}
	case "copilot":
		if app, ok := copilotSaved(l); ok {
			return copilotProvider(app, l.Plan), true
		}
	case "gemini", "antigravity":
		if acct, ok := googleSaved(l.Agent, l); ok {
			return googleProvider(acct, l.Plan), true
		}
	}
	return Provider{}, false
}

// Never call Accounts here. Its discovery pass remembers credentials,
// and plugin discovery can launch a host. Only construct local providers.
func (d *CCHDirectory) discover(ctx context.Context, own ownFile, force bool) ([]Provider, bool) {
	complete := cchPlugins() != cchUnknown
	prefs, err := settings.LoadChecked()
	if err != nil {
		return nil, false
	}
	if settings.AccountDiscoveryOffIn(&prefs) {
		return nil, complete
	}
	skip := func(id string) bool {
		p := own.picks[id]
		return p.Hidden || p.Off || PluginServes(id) || slices.ContainsFunc(own.own, func(p Provider) bool { return p.ID == id })
	}
	known := map[string]Provider{}
	add := func(p Provider, state cchState) {
		if state == cchUnknown {
			complete = false
		}
		if p.ID != "" {
			known[p.ID] = p
		}
	}
	if !skip("codex") {
		add(cchCodex())
	}
	if !skip("copilot") {
		add(cchCopilot())
	}
	if !skip("gemini") {
		add(cchGemini())
	}
	var saved []savedLogin
	if state := cchJSON(loginsPath(), &saved); state == cchUnknown {
		complete = false
	} else if state == cchPresent {
		ls, err := readLoginsFile()
		if err != nil {
			complete = false
		} else {
			for _, l := range ls {
				if l.Agent == "" || l.User == "" {
					complete = false
					continue
				}
				if skip(l.Agent) || l.Hidden != "" || l.Held || l.Lapsed != "" || l.own() {
					continue
				}
				if l.Agent == "codex" && (!l.AccessOnly || !l.On) {
					continue
				}
				if p, ok := cchSaved(l); ok {
					if _, live := known[p.ID]; p.ID != "" && !live {
						known[p.ID] = p
					}
				} else if slices.Contains([]string{"claude", "codex", ChatGPTAPIID, "copilot", "gemini", "antigravity"}, l.Agent) {
					complete = false
				}
			}
		}
	}
	if !skip("claude") && !own.picks["claude"].Isolated && ctx.Err() == nil {
		v, state := d.status(ctx, force)
		if state == cchUnknown {
			complete = false
		}
		if v.in {
			known["claude"] = claudeProvider(&Account{Agent: "claude", User: v.user, Plan: v.plan})
		}
	}
	var out []Provider
	for _, id := range []string{"claude", "codex", "copilot", ChatGPTAPIID, "gemini", "antigravity"} {
		if p, ok := known[id]; ok {
			out = append(out, p)
		}
	}
	// A deadline can skip the last probe. Never publish that as a known absence.
	return out, complete && ctx.Err() == nil
}
