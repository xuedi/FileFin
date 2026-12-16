package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"filefin/internal/fsutil"
	"filefin/internal/state"
)

// Manager serializes meta.json writes per folder and preserves the sections each
// writer does not own. The importer, the OMDb enricher, and the playback-state writer
// all go through it, so a progress event can never drop the OMDb fields and an enrich
// can never drop anyone's state.
type Manager struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// NewManager constructs a Manager.
func NewManager() *Manager { return &Manager{locks: map[string]*sync.Mutex{}} }

func (m *Manager) lockFor(folder string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.locks[folder]
	if !ok {
		l = &sync.Mutex{}
		m.locks[folder] = l
	}
	return l
}

// Rename moves a media folder, holding the old folder's lock across the move and re-keying
// it to the new path. The locks are keyed by folder, so a rename that did not carry the key
// over would leave the next writer guarding a path that no longer exists.
func (m *Manager) Rename(oldFolder, newFolder string) error {
	l := m.lockFor(oldFolder)
	l.Lock()
	defer l.Unlock()
	if err := os.Rename(oldFolder, newFolder); err != nil {
		return fmt.Errorf("rename %s: %w", oldFolder, err)
	}
	m.mu.Lock()
	delete(m.locks, oldFolder)
	m.locks[newFolder] = l
	m.mu.Unlock()
	return nil
}

// RemoveAll deletes a media folder under its lock, so a writer that queued behind the delete
// finds the folder gone and fails rather than re-creating it with a fresh meta.json.
func (m *Manager) RemoveAll(folder string) error {
	l := m.lockFor(folder)
	l.Lock()
	defer l.Unlock()
	if err := os.RemoveAll(folder); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.locks, folder)
	m.mu.Unlock()
	return nil
}

// Update loads folder's meta.json, applies fn, and writes the result atomically under
// the folder lock, returning the written Meta. A missing meta.json starts from an empty
// Meta. The whole read-modify-write is serialized so concurrent writers can never drop
// a section.
func (m *Manager) Update(folder string, fn func(Meta) Meta) (Meta, error) {
	l := m.lockFor(folder)
	l.Lock()
	defer l.Unlock()

	meta, err := ReadMeta(folder)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return Meta{}, err
		}
		meta = Meta{}
	}
	out := fn(meta)
	if err := writeMetaAtomic(folder, out); err != nil {
		return Meta{}, err
	}
	return out, nil
}

// UpdateState folds fn into one user's playback state inside meta.json, stamping the
// change time. The clock lives here so the pure engine stays clock-free.
func (m *Manager) UpdateState(folder, user string, fn func(state.UserState) state.UserState) error {
	_, err := m.UpdateStateGet(folder, user, fn)
	return err
}

// UpdateStateGet is UpdateState that also returns the resulting per-user state, so a caller
// can mirror it elsewhere (the DB cache) without a second read. meta.json stays the source of
// truth; the returned value is exactly what was written under the folder lock.
func (m *Manager) UpdateStateGet(folder, user string, fn func(state.UserState) state.UserState) (state.UserState, error) {
	var out state.UserState
	_, err := m.Update(folder, func(meta Meta) Meta {
		if meta.State == nil {
			meta.State = map[string]state.UserState{}
		}
		us := fn(meta.State[user])
		us.Updated = time.Now().Unix()
		meta.State[user] = us
		out = us
		return meta
	})
	return out, err
}

// LoadState returns a folder's per-user state from meta.json. A missing meta.json (or
// one with no state object) yields a nil map and no error.
func LoadState(folder string) (map[string]state.UserState, error) {
	meta, err := ReadMeta(folder)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return meta.State, nil
}

// writeMetaAtomic marshals meta to folder/meta.json via a temp file plus rename so a
// concurrent reader never observes a half-written file.
func writeMetaAtomic(folder string, meta Meta) error {
	meta.Version = MetaVersion
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal meta: %w", err)
	}
	return fsutil.WriteFileAtomic(filepath.Join(folder, "meta.json"), data, 0o644)
}
