package backend

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"

	"github.com/reearth/ygo/crdt"

	"lownotes/internal/p2p"
)

// syncedVault implements p2p.Vault for the vault a service was started with,
// even while the app is switching to another one.
type syncedVault struct {
	app             *App
	vault           *openVault
	vaultID, device string
}

// listedNote is a note as it was when its files had these sizes and times.
type listedNote struct {
	stamp       [4]int64
	text, state p2p.FileMeta
}

func stampOf(text, state string) (stamp [4]int64, modifiedMs uint64) {
	for i, file := range []string{text, state} {
		if info, err := os.Stat(file); err == nil {
			stamp[i*2], stamp[i*2+1] = info.Size(), info.ModTime().UnixNano()
			if i == 0 {
				modifiedMs = uint64(max(info.ModTime().UnixMilli(), 0))
			}
		}
	}
	return stamp, modifiedMs
}

func (s *syncedVault) Catalog() (raw json.RawMessage, err error) {
	err = s.vault.do(func(f *files) error {
		if err := f.prepare(s.device); err != nil {
			return err
		}
		raw, err = f.encodedCatalog()
		return err
	})
	return raw, err
}

func (f *files) encodedCatalog() (json.RawMessage, error) {
	c, err := f.catalog()
	if err != nil {
		return nil, err
	}
	return toJSON(c, false)
}

func (s *syncedVault) MergeCatalog(remote json.RawMessage) (raw json.RawMessage, changed int, err error) {
	theirs, err := decodeCatalog(remote)
	if err != nil {
		return nil, 0, err
	}
	err = s.vault.do(func(f *files) error {
		if changed, err = f.receiveCatalog(theirs, s.device); err != nil {
			return err
		}
		raw, err = f.encodedCatalog()
		return err
	})
	return raw, changed, err
}

func (s *syncedVault) Manifest() (manifest p2p.Manifest, copied bool, err error) {
	manifest = p2p.Manifest{}
	for _, image := range s.vault.images.list() {
		manifest[image.Path] = image
	}
	err = s.vault.do(func(f *files) error {
		err := f.manifest(manifest)
		copied, f.copied = f.copied, false
		return err
	})
	return manifest, copied, err
}

// manifest lists what other devices can have. Each note first gets a history
// that includes changes made outside the app; one that did not change since the
// last time is not read again.
func (f *files) manifest(manifest p2p.Manifest) error {
	add := func(meta p2p.FileMeta) { manifest[meta.Path] = meta }
	entries, err := f.entries()
	if err != nil {
		return err
	}
	for _, id := range sortedKeys(entries) {
		e := entries[id]
		if e.isDir || e.deleted() {
			continue
		}
		text, history := f.path(e.path), stateFile(f.root, e.path)
		if !exists(text) {
			// Removed outside the app, which is no deletion for the others. With
			// its history listed it returns only when someone edits it.
			if data, err := readValidated(history, validStateFile(e.path)); err == nil && data != nil {
				path := stateRelative(e.path)
				add(p2p.FileMeta{Path: path, Size: uint64(len(data)), Hash: hashHex(data)})
			}
			continue
		}
		stamp, modified := stampOf(text, history)
		note, known := f.listed[e.path]
		if !known || note.stamp != stamp || stamp[2] == 0 {
			open := f.docs[e.path] != nil
			if _, err := f.noteDoc(e.path); err != nil {
				slog.Warn("sync: a note cannot be read and stays out", "note", e.path, "error", err)
				continue
			}
			if !open {
				delete(f.docs, e.path)
			}
			stamp, modified = stampOf(text, history)
			note = listedNote{stamp: stamp}
			for path, meta := range map[string]*p2p.FileMeta{e.path: &note.text, stateRelative(e.path): &note.state} {
				data, err := os.ReadFile(f.path(path))
				if err != nil {
					return err
				}
				*meta = p2p.FileMeta{Path: path, Modified: modified, Size: uint64(len(data)), Hash: hashHex(data)}
			}
			f.listed[e.path] = note
		}
		if max(note.text.Size, note.state.Size) > p2p.MaxFileBytes {
			slog.Warn("sync: a note is too large to send", "note", e.path)
			continue
		}
		add(note.text)
		add(note.state)
	}
	if f.hasLinks() {
		if err := f.bindLinks(); err != nil { // both files exist after this
			return err
		}
		for _, path := range []string{linksFile, linkOperationsFile} {
			data, err := os.ReadFile(f.path(path))
			if err != nil {
				return err
			}
			add(p2p.FileMeta{Path: path, Modified: uint64(modifiedAt(f.path(path)) / 1e6), Size: uint64(len(data)), Hash: hashHex(data)})
		}
	}
	return nil
}

// Read returns a file of the manifest as it is now, and the note it belongs to.
func (s *syncedVault) Read(path string) (id string, data []byte, err error) {
	if name, ok := strings.CutPrefix(path, imagesFolder+"/"); ok {
		data, err = s.vault.images.load(name)
		return "", data, err
	}
	err = s.vault.do(func(f *files) error {
		note := path
		if data, err = os.ReadFile(f.path(path)); err != nil {
			return err
		}
		switch {
		case p2p.IsState(path):
			if note, _, err = splitStateFile(data); err != nil {
				return err
			}
		case !isMarkdown(path):
			return nil
		}
		entries, err := f.entries()
		if err != nil {
			return err
		}
		e := findPath(entries, note)
		if e == nil || e.isDir {
			return errors.New("note identity is unavailable")
		}
		id = e.id
		return nil
	})
	return id, data, err
}

// received is what a file of another device did here.
type received struct {
	note, copy string
	state      []byte // when the note changed
	changed    bool
}

// Write takes in a file of another device.
func (s *syncedVault) Write(id, path string, data []byte, live bool) (changed, copied bool, err error) {
	var r received
	err = s.vault.do(func(f *files) error {
		switch {
		case path == linksFile || path == linkOperationsFile:
			r.changed, err = f.receiveLinks(path, data)
		case strings.HasPrefix(path, imagesFolder+"/"):
			r.changed, err = s.vault.images.add(strings.TrimPrefix(path, imagesFolder+"/"), data)
		default:
			r, err = f.receiveNote(id, path, data, live)
		}
		return err
	})
	s.announce(r)
	return r.changed, r.copy != "", err
}

func (s *syncedVault) announce(r received) {
	if r.copy != "" {
		s.app.host.Emit("p2p:conflict", p2p.Event{Type: "Conflict", NotePath: r.note, ConflictPath: r.copy})
	}
	if r.state != nil {
		s.app.emitCrdt(s.vaultID, r.note, r.state)
	}
}

// receiveNote takes a history file, or a text without one, for an identity: the
// note may have another name here, or have been deleted.
func (f *files) receiveNote(id, path string, data []byte, live bool) (r received, err error) {
	original, state := path, []byte(nil)
	if p2p.IsState(path) {
		if original, state, err = splitStateFile(data); err == nil && stateRelative(original) != path {
			err = errors.New("history file with the name of another")
		}
		if err != nil {
			return r, err
		}
	} else {
		state = seedState(path, string(data))
	}
	e, err := f.identified(id, original)
	if err != nil {
		return r, err
	}
	r.note = e.path
	if e.deleted() {
		doc, err := docFromState(state)
		if err == nil {
			r.copy, err = f.keepUnseenText(e, textOf(doc), state)
		}
		r.changed = r.copy != ""
		return r, err
	}
	state, changed, copied, err := f.receiveState(e.path, state, live)
	r.changed, r.copy = changed, copied
	if err != nil {
		return r, err
	}
	if changed {
		r.state = state
	}
	paths, err := f.placed()
	if old, bound := paths[id]; err == nil && bound && old != e.path {
		err = f.place(id, e.path)
	}
	return r, err // a new one is placed before the next structural change
}

// identified finds a note by the identity and the path another device gives it.
func (f *files) identified(id, path string) (*resolvedEntry, error) {
	entries, err := f.entries()
	if err != nil {
		return nil, err
	}
	e := entries[id]
	if e == nil {
		return nil, p2p.ErrNeedsSync
	}
	if e.isDir {
		return nil, errors.New("a folder has no text")
	}
	if !e.aliases.has(path) {
		return nil, p2p.ErrNeedsSync // renamed there since
	}
	return e, nil
}

func (s *syncedVault) State(path string) (id string, state []byte, err error) {
	err = s.vault.do(func(f *files) error {
		entries, err := f.entries()
		if err != nil {
			return err
		}
		e := findPath(entries, path)
		if e == nil {
			return p2p.ErrNeedsSync
		}
		id = e.id
		state, err = f.state(path)
		return err
	})
	return id, state, err
}

// Merge applies an edit made on another device just now.
func (s *syncedVault) Merge(id, path string, update []byte) error {
	var r received
	err := s.vault.do(func(f *files) (err error) {
		r, err = f.receiveEdit(id, path, update)
		return err
	})
	s.announce(r)
	return err
}

// applyEditor takes an edit made in this window. When the note was deleted
// meanwhile, the editor sends its whole text again for a copy.
func (f *files) applyEditor(id, path string, update []byte, recovery bool) (r received, err error) {
	e, err := f.identified(id, path)
	switch {
	case err != nil:
		return r, err
	case e.deleted() && !recovery:
		return r, cmdError("errors.noteDeleted")
	case e.deleted():
		return f.receiveEdit(id, path, update)
	}
	r.note = e.path
	r.state, r.changed, err = f.applyUpdate(e.path, update)
	return r, err
}

func (f *files) receiveEdit(id, path string, update []byte) (r received, err error) {
	e, err := f.identified(id, path)
	if err != nil {
		return r, err
	}
	theirs, err := docFromState(update)
	if err != nil {
		return r, err
	}
	r.note = e.path
	if e.deleted() {
		if before, err := f.deletedDoc(id); err != nil {
			return r, err
		} else if before != nil {
			if err := crdt.ApplyUpdateV1(theirs, before.EncodeStateAsUpdate(), nil); err != nil {
				return r, err
			}
		}
		r.copy, err = f.keepUnseenText(e, textOf(theirs), theirs.EncodeStateAsUpdate())
		return r, err
	}
	if !f.exists(e.path) {
		return r, p2p.ErrNeedsSync
	}
	ours, err := f.noteDoc(e.path)
	if err != nil {
		return r, err
	}
	if !sharesHistory(ours, theirs) {
		return r, p2p.ErrNeedsSync
	}
	r.state, r.changed, err = f.applyUpdate(e.path, update)
	return r, err
}
