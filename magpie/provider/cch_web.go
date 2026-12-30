package provider

import (
	"context"
	"errors"
	"strings"
	"sync"
)

// The zero editor is the ordinary upstream call path. Only the authenticated
// POST adapter supplies a commit function. No process-wide writable mode.
type cchEditorKey struct{}
type CCHEditor struct {
	commit func(func() error) error
}

var cchEdit sync.Mutex

func CCHWithConsole(ctx context.Context, commit func(func() error) error) context.Context {
	return context.WithValue(ctx, cchEditorKey{}, CCHEditor{commit})
}

func CCHConsole(ctx context.Context) CCHEditor {
	e, _ := ctx.Value(cchEditorKey{}).(CCHEditor)
	return e
}

// Serialize read-modify-write operations, including a save concurrent with a
// previous opening. Never materialize a discovered account as a manual source.
func (e CCHEditor) edit(id string, change func() error) error {
	if cchActive != nil && (id == "" || subscriptionID(strings.ToLower(strings.TrimSpace(id)))) {
		return errors.New("read-only extension")
	}
	return e.modify(change)
}

func (e CCHEditor) modify(change func() error) error {
	if cchActive == nil {
		return change()
	}
	if e.commit == nil {
		return errors.New("read-only extension")
	}
	cchEdit.Lock()
	defer cchEdit.Unlock()
	if _, complete, err := cchRecover(); err != nil || !complete {
		return errCCHStorage
	}
	return change()
}

func (e CCHEditor) store(f file) error {
	if e.commit == nil || cchActive == nil {
		return store(f)
	}
	return e.commit(func() error {
		cchStorage.Lock()
		defer cchStorage.Unlock()
		return storeFile(f)
	})
}

func (e CCHEditor) SavePicks(p Provider) error {
	return e.edit(p.ID, func() error { return e.save(p, true) })
}

func (e CCHEditor) SetOff(id string, off bool) error {
	return e.edit(id, func() error {
		p, err := Find(id)
		if err != nil {
			return err
		}
		p.Off = off
		return e.save(*p, false)
	})
}

func (e CCHEditor) Delete(id string) error {
	return e.edit(id, func() error { return e.delete(id) })
}

func (e CCHEditor) Rename(from, to string) error {
	if cchActive != nil && subscriptionID(strings.ToLower(strings.TrimSpace(to))) {
		return errors.New("read-only extension")
	}
	return e.edit(from, func() error { return e.rename(from, to) })
}

// The upstream New form allocates an id (or a copy suffix) inside add.
// Keep that allocation and its save under the same lock.
func (e CCHEditor) Add(p Provider, from string) (string, error) {
	var id string
	err := e.modify(func() error {
		var err error
		if from == "" {
			id, err = e.add(p, true)
		} else {
			id, err = e.addCopy(p, from)
		}
		return err
	})
	return id, err
}
