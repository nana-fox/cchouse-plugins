package provider

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const cchAnthropic = "https://api.anthropic.com"

// A snapshot cannot race a timed-out writer. The worker, not its caller,
// owns busy until the last potentially blocking filesystem operation ends.
type cchMutation struct {
	unrest func(string, bool)
	before func(string) error
}

func (tx cchMutation) check(ctx context.Context, stage string) error {
	if tx.before != nil {
		if err := tx.before(stage); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (d *CCHDirectory) Change(action string, fields map[string]string, unrest func(string, bool)) (CCHSnapshot, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
	defer cancel()
	return d.runChange(ctx, action, fields, cchMutation{unrest: unrest})
}

type cchChangeResult struct {
	s    CCHSnapshot
	code string
}

func (d *CCHDirectory) runChange(ctx context.Context, action string, fields map[string]string, tx cchMutation) (CCHSnapshot, string) {
	if !d.busy.CompareAndSwap(false, true) {
		return CCHSnapshot{}, "unavailable"
	}
	done := make(chan cchChangeResult, 1)
	partial := make(chan CCHSnapshot, 1)
	go func() {
		expected, code := d.commit(ctx, action, fields, tx)
		var s CCHSnapshot
		if code == "" {
			s, code = d.collect(ctx, false, partial, expected)
			if code != "" || s.Revision != expected {
				code = "uncertain"
			}
		}
		d.busy.Store(false)
		done <- cchChangeResult{s, code}
	}()
	return d.awaitChange(ctx, done, partial)
}

func (d *CCHDirectory) awaitChange(ctx context.Context, done <-chan cchChangeResult, partial <-chan CCHSnapshot) (CCHSnapshot, string) {
	select {
	case r := <-done:
		if ctx.Err() == nil {
			return r.s, r.code
		}
	case <-ctx.Done():
	}
	// A fully verified write stays successful if discovery alone timed out.
	// Never publish a late claim that all account sources were checked.
	d.mu.Lock()
	d.invalidateLocked()
	d.failed = true
	d.mu.Unlock()
	select {
	case s := <-partial:
		return s, ""
	default:
		return CCHSnapshot{}, "uncertain"
	}
}

func cchRevision(d *CCHDirectory, f file) string {
	manual, _ := ownOf(f)
	b, err := json.Marshal(manual)
	if err != nil {
		return ""
	}
	return d.id("manual", b)
}

func cchSecret(s string) bool {
	if len(s) < 1 || len(s) > 4096 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 33 || s[i] > 126 {
			return false
		}
	}
	return true
}

// Reject ambiguous objects rather than rewriting a file with a different
// interpretation of a duplicate (including differently cased JSON keys).
func cchObject(b []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if v, err := dec.Token(); err != nil || v != json.Delim('{') {
		return nil, false
	}
	obj := map[string]json.RawMessage{}
	seen := map[string]bool{}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return nil, false
		}
		if seen[strings.ToLower(name)] {
			return nil, false
		}
		seen[strings.ToLower(name)] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return nil, false
		}
		obj[name] = value
	}
	_, err := dec.Token()
	return obj, err == nil
}

// Reconstruct only the manual row being edited. Never merge credentials
// into a row that can redirect requests, select another protocol or inject
// headers. Unknown fields on other rows stay intact.
func cchEditable(p Provider, raw json.RawMessage) bool {
	obj, ok := cchObject(raw)
	if !ok || p.Preset != "anthropic" || !cchEndpoint(p.Anthropic) {
		return false
	}
	for k := range obj {
		switch k {
		case "id", "name", "key", "preset", "anthropic", "off", "models", "icon", "website", "keysUrl":
		case "catalog":
			if p.Catalog != "anthropic" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (d *CCHDirectory) edit(f file, raw []byte, action string, fields map[string]string) (data []byte, rotated, code string) {
	if action != "save" && action != "remove" {
		return nil, "", "invalid"
	}
	if !cchOpaqueID.MatchString(fields["revision"]) {
		return nil, "", "invalid"
	}
	if fields["revision"] != cchRevision(d, f) {
		return nil, "", "stale"
	}
	if raw == nil {
		raw = []byte(`{"providers":[]}`)
	}
	root, ok := cchObject(bytes.TrimPrefix(raw, utf8BOM))
	if !ok {
		return nil, "", "storage"
	}
	var rows []json.RawMessage
	for k, v := range root {
		if strings.EqualFold(k, "providers") && (k != "providers" || json.Unmarshal(v, &rows) != nil) {
			return nil, "", "storage"
		}
	}
	if len(rows) != len(f.Providers) {
		return nil, "", "storage"
	}
	id, edit := fields["id"]
	idx := -1
	for i, p := range f.Providers {
		p = normalize(p)
		if hasEndpoint(p) && d.id("configured", []byte(p.ID)) == id {
			idx = i
		}
	}
	if (edit && idx < 0) || (!edit && action == "remove") {
		return nil, "", "invalid"
	}
	if action == "remove" {
		rows = append(rows[:idx], rows[idx+1:]...)
	} else {
		name := strings.TrimSpace(fields["name"])
		key, present := fields["secret"]
		if fields["preset"] != "anthropic" || len(name) == 0 || len(name) > 64 ||
			strings.IndexFunc(fields["name"], unicode.IsControl) >= 0 || strings.ContainsRune(name, unicode.ReplacementChar) ||
			(!edit && !present) || (present && !cchSecret(key)) {
			return nil, "", "invalid"
		}
		base, supplied := fields["base_url"]
		if !edit && !supplied {
			base = cchAnthropic
		}
		if (edit && present != supplied) || (supplied && !cchEndpoint(base)) {
			return nil, "", "invalid"
		}
		var row map[string]json.RawMessage
		if edit {
			p := f.Providers[idx]
			if !cchEditable(p, rows[idx]) {
				return nil, "", "invalid"
			}
			row, _ = cchObject(rows[idx])
			if supplied && base != p.Anthropic && strings.TrimSpace(p.Key) == key {
				return nil, "", "invalid"
			}
			if present && strings.TrimSpace(p.Key) != key {
				rotated = normalize(p).ID
			}
		} else {
			var nonce [16]byte
			rand.Read(nonce[:])
			internal := "anthropic-" + hex.EncodeToString(nonce[:])
			row = map[string]json.RawMessage{"preset": []byte(`"anthropic"`), "catalog": []byte(`"anthropic"`)}
			row["id"], _ = json.Marshal(internal)
			idx = len(rows)
			rows = append(rows, nil)
		}
		if present {
			row["anthropic"], _ = json.Marshal(base)
			for i, p := range f.Providers {
				if i == idx || normalize(p).Anthropic != base {
					continue
				}
				for _, other := range p.Keys {
					if strings.TrimSpace(other.Key) == key {
						return nil, "", "exists"
					}
				}
				if strings.TrimSpace(p.Key) == key {
					return nil, "", "exists"
				}
			}
			row["key"], _ = json.Marshal(key)
		}
		row["name"], _ = json.Marshal(name)
		rows[idx], _ = json.Marshal(row)
	}
	root["providers"], _ = json.Marshal(rows)
	data, err := json.Marshal(root)
	if err != nil || len(data) > 8<<20 {
		return nil, "", "storage"
	}
	return data, rotated, ""
}

var cchOpaqueID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Only lastgood's timestamped copies, steady's private stages and our
// recovery stages belong to this transaction. Ignore similarly named files.
var cchArtifact = regexp.MustCompile(`^(providers\.json\.bad-[0-9]{8}-[0-9]{6}(-[0-9]+)?|\.providers\.json(\.bak)?\.[0-9]+(\.tmp)?|\.cch-recover-[0-9]+)$`)

func cchArtifacts(ctx context.Context, purge bool) error {
	dir := filepath.Dir(Path())
	list, err := os.ReadDir(dir)
	if !purge && os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, item := range list {
		if !cchArtifact.MatchString(item.Name()) {
			continue
		}
		path := filepath.Join(dir, item.Name())
		st, err := os.Lstat(path)
		if err != nil || !cchPrivate(st) || ctx.Err() != nil {
			return errCCHStorage
		}
		if purge && (os.Remove(path) != nil || cchSyncParent(path) != nil) {
			return errCCHStorage
		}
	}
	return nil
}

func cchCurrent(path string) ([]byte, error) {
	b, err := cchReadFile(path, true)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return b, err
}

func cchSame(path string, want []byte) bool {
	b, err := cchCurrent(path)
	return err == nil && (b == nil) == (want == nil) && bytes.Equal(b, want)
}

func (d *CCHDirectory) reset(ctx context.Context, tx cchMutation) (string, string) {
	path := Path()
	if cchDirs(false) != nil {
		return "", "storage"
	}
	main, e1 := cchCurrent(path)
	bak, e2 := cchCurrent(path + ".bak")
	if e1 != nil || e2 != nil {
		return "", "storage"
	}
	_, mainOK := cchConfig(main)
	_, bakOK := cchConfig(bak)
	if mainOK || bakOK || (main == nil && bak == nil) {
		return "", "invalid"
	}
	defer Changed()
	for _, name := range []string{path + ".bak", path} {
		if name == path && cchArtifacts(ctx, true) != nil {
			return "", "uncertain"
		}
		if tx.check(ctx, filepath.Base(name)) != nil || !cchSame(path, main) || !cchSame(path+".bak", bak) {
			return "", "uncertain"
		}
		if ctx.Err() != nil {
			return "", "uncertain"
		}
		if (name == path && main != nil) || (name != path && bak != nil) {
			if os.Remove(name) != nil || cchSyncParent(name) != nil {
				return "", "uncertain"
			}
		}
		bak = nil
	}
	if !cchSame(path, nil) || !cchSame(path+".bak", nil) {
		return "", "uncertain"
	}
	return cchRevision(d, file{}), ""
}

func (d *CCHDirectory) commit(ctx context.Context, action string, fields map[string]string, tx cchMutation) (string, string) {
	cchStorage.Lock()
	defer cchStorage.Unlock()
	if ctx.Err() != nil {
		return "", "unavailable"
	}
	if cchDirs(false) != nil || cchArtifacts(ctx, false) != nil {
		return "", "storage"
	}
	if action == "reset" {
		return d.reset(ctx, tx)
	}
	_, complete, err := cchRecoverLocked()
	if err != nil || !complete {
		return "", "storage"
	}
	path := Path()
	original, err := cchCurrent(path)
	if err != nil || !cchSame(path+".bak", original) {
		return "", "storage"
	}
	var f file
	if original != nil {
		parsed, ok := cchConfig(original)
		if !ok || !cchUnique(parsed) {
			return "", "storage"
		}
		f = parsed
	}
	data, rotated, code := d.edit(f, original, action, fields)
	if code != "" {
		return "", code
	}
	updated, ok := cchConfig(data)
	if !ok || !cchUnique(updated) || (rotated != "" && tx.unrest == nil) || cchDirs(true) != nil {
		return "", "storage"
	}
	code = "storage"
	if renamed, err := cchPublish(path+".bak", data, func() error {
		if err := tx.check(ctx, "backup"); err != nil {
			return err
		}
		if !cchSame(path, original) || !cchSame(path+".bak", original) {
			code = "stale"
			return errCCHStorage
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	}); err != nil {
		if renamed {
			Changed()
			return "", "uncertain"
		}
		return "", code
	}
	defer Changed()
	renamed, err := cchPublish(path, data, func() error {
		if err := tx.check(ctx, "main"); err != nil {
			return err
		}
		if !cchSame(path, original) || !cchSame(path+".bak", data) {
			return errCCHStorage
		}
		return ctx.Err()
	})
	if !renamed {
		return "", "uncertain"
	}
	Changed()
	if rotated != "" {
		for _, p := range f.Providers {
			if normalize(p).ID == rotated {
				tx.unrest(rotated, p.Anthropic != fields["base_url"])
				break
			}
		}
	}
	if err != nil || tx.check(ctx, "verify") != nil || cchArtifacts(ctx, true) != nil || !cchSame(path, data) || !cchSame(path+".bak", data) {
		return "", "uncertain"
	}
	return cchRevision(d, updated), ""
}
