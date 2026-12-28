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

// Recovery and the dedicated management writer share one critical section.
var cchStorage sync.Mutex
var errCCHStorage = errors.New("storage")

func cchOwned(fi os.FileInfo) bool {
	stat, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func cchPrivate(st os.FileInfo) bool {
	return st.Mode().IsRegular() && cchOwned(st) && st.Mode().Perm() == 0600 && st.Sys().(*syscall.Stat_t).Nlink == 1 && st.Size() <= 8<<20
}

func cchReadFile(path string, private bool) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || (private && !cchPrivate(st)) {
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
	_, err := cchPublish(path, data, nil)
	return err
}

// The callback runs after syncing the stage, immediately before rename.
func cchPublish(path string, data []byte, check func() error) (renamed bool, err error) {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return false, err
	}
	defer dir.Close()
	tmp, err := os.CreateTemp(dir.Name(), ".cch-recover-")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil || closeErr != nil {
		return false, errCCHStorage
	}
	if check != nil {
		if err = check(); err != nil {
			return false, err
		}
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return false, err
	}
	return true, dir.Sync()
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
	return cchRecoverLocked()
}

func cchSyncParent(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func cchDirs(create bool) error {
	path := Path()
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || path != filepath.Join(home, ".config", "magpie", "providers.json") {
		return errCCHStorage
	}
	for _, dir := range []string{home, filepath.Join(home, ".config"), filepath.Dir(path)} {
		st, err := os.Lstat(dir)
		if os.IsNotExist(err) && dir != home {
			if !create {
				return nil
			}
			if os.Mkdir(dir, 0700) != nil || cchSyncParent(dir) != nil {
				return errCCHStorage
			}
			continue
		}
		if err != nil || !st.IsDir() || !cchOwned(st) || st.Mode().Perm()&0022 != 0 {
			return errCCHStorage
		}
		if dir == filepath.Dir(path) && st.Mode().Perm() != 0700 {
			if os.Chmod(dir, 0700) != nil {
				return errCCHStorage
			}
		}
	}
	return nil
}

func cchRecoverLocked() (file, bool, error) {
	if err := cchDirs(false); err != nil {
		return file{}, false, err
	}
	path := Path()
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
