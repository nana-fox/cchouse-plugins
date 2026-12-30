package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"
)

// A legacy instance may recover its private files and keep refreshed tokens,
// but must not edit the catalog or persist Claude refusal and retry decisions.
func cchReadOnly() bool {
	return cchActive != nil && os.Getenv("CCH_CONSOLE") != "1"
}

// Serialize recovery with the initial read. Never let a broken main file
// look like first use.
var cchStorage sync.Mutex
var errCCHStorage = errors.New("storage")

func cchOwned(fi os.FileInfo) bool {
	stat, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func cchReadFile(path string, private bool) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || (private && (!cchOwned(st) || st.Mode().Perm() != 0600 || st.Sys().(*syscall.Stat_t).Nlink != 1)) {
		return nil, errCCHStorage
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil || !os.SameFile(st, now) {
		return nil, errCCHStorage
	}
	const limit = 8 << 20
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(b) > limit || (!private && !utf8.Valid(b)) {
		return nil, errCCHStorage
	}
	return b, nil
}

func cchReplace(path string, data []byte) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	tmp, err := os.CreateTemp(dir.Name(), ".cch-recover-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil || closeErr != nil {
		return errCCHStorage
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return dir.Sync()
}

func cchConfig(b []byte) (file, bool) {
	b = bytes.TrimSpace(bytes.TrimPrefix(b, utf8BOM))
	var raw map[string]json.RawMessage
	if !utf8.Valid(b) || json.Unmarshal(b, &raw) != nil || raw == nil || string(raw["providers"]) == "null" {
		return file{}, false
	}
	f, err := parseProviders(b)
	if err != nil {
		return file{}, false
	}
	return f, true
}

// A semantic conflict is not a torn write. Do not roll the user's valid
// JSON back to an older backup just because its IDs cannot be represented.
func cchUnique(f file) bool {
	seen := map[string]bool{}
	for _, p := range f.Providers {
		id := strings.ToLower(strings.TrimSpace(p.ID))
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func cchRecover() (file, bool, error) {
	cchStorage.Lock()
	defer cchStorage.Unlock()
	path := Path()
	home, _ := os.UserHomeDir()
	dirs := []string{filepath.Join(home, ".config"), filepath.Dir(path)}
	if os.Getenv("CCH_CONSOLE") == "1" && path == "/var/lib/cch-plugins/.user/magpie/providers.json" {
		// guestd owns and pins the parent. Only the service directory is user-owned.
		dirs = dirs[1:]
	} else if path != filepath.Join(home, ".config", "magpie", "providers.json") {
		return file{}, false, errCCHStorage
	}
	for _, dir := range dirs {
		st, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			return file{}, true, nil
		}
		if err != nil || !st.IsDir() || !cchOwned(st) || st.Mode().Perm()&0022 != 0 {
			return file{}, false, errCCHStorage
		}
		if dir == filepath.Dir(path) && st.Mode().Perm() != 0700 {
			if os.Chmod(dir, 0700) != nil {
				return file{}, false, errCCHStorage
			}
		}
	}
	main, e1 := cchReadFile(path, true)
	backup, e2 := cchReadFile(path+".bak", true)
	if os.IsNotExist(e1) && os.IsNotExist(e2) {
		return file{}, true, nil
	}
	if e1 != nil && !os.IsNotExist(e1) {
		return file{}, false, errCCHStorage
	}
	f, ok := cchConfig(main)
	complete := true
	if ok {
		if !cchUnique(f) {
			return file{}, false, errCCHStorage
		}
		if e2 != nil && !os.IsNotExist(e2) {
			// Leave unsafe paths untouched. A safe main file still gives us
			// a usable list, but its second copy cannot be confirmed.
			complete = false
		} else if !bytes.Equal(main, backup) {
			complete = cchReplace(path+".bak", main) == nil
		}
	} else {
		f, ok = cchConfig(backup)
		if !ok || !cchUnique(f) || cchReplace(path, backup) != nil {
			return file{}, false, errCCHStorage
		}
		Changed()
	}
	if FileError() != nil {
		return file{}, false, errCCHStorage
	}
	return f, complete, nil
}
