package backend

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"

	"lownotes/internal/diagnostics"
)

// openVault is the only way to a vault's files. One change runs at a time: a
// local edit, an edit from another device or a structural change.
type openVault struct {
	id     atomic.Value // string, in the settings
	mu     sync.Mutex
	clean  bool // nothing is left of an interrupted change
	files  files
	images *imageStore

	shownMu sync.Mutex
	shown   map[string]fileLook // by vault path, as the window last got them
}

// files has every operation on a vault. Whoever holds one holds the lock.
type files struct {
	root string
	docs map[string]*crdt.Doc // by vault path

	cached   *catalog // as in the file with cachedAs
	encoded  []byte
	resolved map[string]*resolvedEntry
	cachedAs [2]int64
	places   map[string]string // as in the file with placesAs
	placesAs [2]int64
	records  map[string][]trashedItem // what each trash record holds
	kept     map[string]lastVersion   // by note id
	listed   map[string]listedNote    // notes as last offered to a device
	reading  string                   // the note open in the window
	copied   bool                     // a copy was made since the last manifest
	scanned  map[string]*noteLinks    // by vault path
	looked   map[string]bool          // those compared with the files in this change

	rewrote func(path string, state []byte) // the app changed links in a text

	// interrupt stops a change after a step, as a crash would. Only for tests.
	interrupt func(step string) error
}

func newOpenVault(root string) *openVault {
	return &openVault{images: &imageStore{root: root}, files: files{root: root, docs: map[string]*crdt.Doc{}, records: map[string][]trashedItem{}, kept: map[string]lastVersion{}, listed: map[string]listedNote{}, scanned: map[string]*noteLinks{}, looked: map[string]bool{}}}
}

func (f *files) step(name string) error {
	if f.interrupt == nil {
		return nil
	}
	return f.interrupt(name)
}

// do runs one change. After one that failed, the next begins by completing what
// it left: the files on disk decide, not what was in memory. A panic is such a
// failure too: what another device sent must not end the app.
func (v *openVault) do(change func(f *files) error) (err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	defer func() {
		if cause := recover(); cause != nil {
			slog.Error("vault: a change was abandoned", "panic", diagnostics.Cause(cause), "stack", string(debug.Stack()))
			err = errors.New("internal error")
		}
	}()
	if !v.clean {
		clear(v.files.docs)
		v.files.cached = nil
		if err := v.files.recover(); err != nil {
			return err
		}
	}
	v.clean = false // also after a panic
	clear(v.files.looked)
	err = change(&v.files)
	v.clean = err == nil
	return err
}

// items lists the vault, even when an interrupted change cannot be completed.
func (v *openVault) items() (items []VaultItem, err error) {
	if v.do(func(f *files) error { items, err = listVaultItems(f.root); return err }) != nil {
		return listVaultItems(v.files.root)
	}
	return items, nil
}

func (f *files) recover() error {
	if info, err := os.Stat(f.root); err != nil || !info.IsDir() {
		return nil // reported by whatever is done next
	}
	return inOrder(f.recoverNotes, f.recoverStructure)
}

func (f *files) catalogPath() string { return filepath.Join(f.root, filepath.FromSlash(catalogFile)) }

func (f *files) hasCatalog() bool { return exists(f.catalogPath()) }

// catalog returns the stored catalog. Do not change it; see transact.
func (f *files) catalog() (*catalog, error) {
	if as := fileStamp(f.catalogPath()); f.cached != nil && as != [2]int64{} && f.cachedAs == as {
		return f.cached, nil
	}
	data, err := readValidated(f.catalogPath(), func(data []byte) bool {
		_, err := decodeCatalog(data)
		return err == nil
	})
	if err != nil {
		return nil, err
	}
	c := newCatalog()
	if data != nil {
		if c, err = decodeCatalog(data); err != nil {
			return nil, err
		}
	}
	f.remember(c, data)
	return c, nil
}

func (f *files) remember(c *catalog, data []byte) {
	f.cached, f.encoded, f.resolved, f.cachedAs = c, data, nil, fileStamp(f.catalogPath())
}

// fileStamp tells whether a file is still the one that was read, or is zero.
func fileStamp(file string) [2]int64 {
	info, err := os.Stat(file)
	if err != nil {
		return [2]int64{}
	}
	return [2]int64{info.Size(), info.ModTime().UnixNano()}
}

// entries is the resolved catalog, replayed only when it changed.
func (f *files) entries() (map[string]*resolvedEntry, error) {
	c, err := f.catalog()
	if err != nil {
		return nil, err
	}
	if f.resolved == nil {
		if f.resolved, err = c.resolve(); err != nil {
			return nil, err
		}
	}
	return f.resolved, nil
}

// transact changes the catalog and saves it, or does neither.
func (f *files) transact(change func(c *catalog) (*catalog, error)) error {
	current, err := f.catalog()
	if err != nil {
		return err
	}
	next, err := change(current.clone())
	if err != nil {
		return err
	}
	data, err := next.encode()
	if err != nil || bytes.Equal(data, f.encoded) {
		return err // most of the time nothing is new
	}
	if err := writeValidated(f.catalogPath(), data, func(data []byte) bool {
		var c struct{ Version uint8 }
		return json.Unmarshal(data, &c) == nil && c.Version == 1
	}); err != nil {
		return err
	}
	f.remember(next, data)
	return nil
}

func (f *files) mergeCatalog(remote *catalog) error {
	return f.transact(func(c *catalog) (*catalog, error) { return c.merged(remote) })
}

// admitCatalog merges the catalog of another device, unless this one could not
// have its files: once merged, nothing else would work until it could.
func (f *files) admitCatalog(remote *catalog, device string) error {
	return f.transact(func(c *catalog) (*catalog, error) {
		next, err := c.merged(remote)
		if err == nil {
			err = next.reopenFolders(device)
		}
		if err != nil {
			return nil, err
		}
		entries, err := next.resolve()
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !e.deleted() {
				if _, err := safeJoin(f.root, e.path); err != nil {
					return nil, err
				}
			}
		}
		return next, nil
	})
}

func (f *files) registerGenerated(path string) error {
	if !f.hasCatalog() {
		return nil
	}
	if entries, err := f.entries(); err != nil {
		return err
	} else if e := findPath(entries, path); e != nil && !e.deleted() && e.path == path {
		return nil
	}
	return f.transact(func(c *catalog) (*catalog, error) {
		if err := c.seedGenerated(path); err != nil {
			return nil, err
		}
		// An earlier copy of this name was renamed or deleted: this is another.
		_, err := c.ensurePath(path, false, "local")
		return c, err
	})
}

// Placed paths say where each identity is on disk, which differs from the
// catalog between learning of a change and applying it. Same file as v0.5.
const placedFile = ".lownotes/catalog-paths.json"

type placedPaths struct {
	Paths map[string]string `json:"paths"`
}

func parsePlaced(data []byte) (map[string]string, error) {
	var placed placedPaths
	if err := json.Unmarshal(data, &placed); err != nil {
		return nil, err
	}
	for id, path := range placed.Paths {
		if !isHexID(id) || !validVaultPath(path) {
			return nil, errors.New("invalid catalog paths")
		}
	}
	if placed.Paths == nil {
		placed.Paths = map[string]string{}
	}
	return placed.Paths, nil
}

func validPlaced(data []byte) bool { _, err := parsePlaced(data); return err == nil }

func (f *files) placed() (map[string]string, error) {
	if f.places != nil && f.placesAs == fileStamp(f.path(placedFile)) {
		return maps.Clone(f.places), nil
	}
	data, err := readValidated(f.path(placedFile), validPlaced)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return map[string]string{}, nil
	}
	paths, err := parsePlaced(data)
	if err == nil {
		f.places, f.placesAs = maps.Clone(paths), fileStamp(f.path(placedFile))
	}
	return paths, err
}

func (f *files) savePlaced(paths map[string]string) error {
	if current, err := f.placed(); err == nil && len(paths) > 0 && maps.Equal(current, paths) {
		return nil
	}
	data, err := toJSON(placedPaths{paths}, true)
	if err != nil {
		return err
	}
	f.places = nil
	if err := writeValidated(f.path(placedFile), data, validPlaced); err != nil {
		return err
	}
	f.places, f.placesAs = maps.Clone(paths), fileStamp(f.path(placedFile))
	return nil
}

func (f *files) place(id, path string) error {
	paths, err := f.placed()
	if err != nil {
		return err
	}
	paths[id] = path
	return f.savePlaced(paths)
}

// prepare gives every note and folder an identity, before a structural change
// or an exchange with another device.
func (f *files) prepare(device string) error {
	f.lookAtAll()
	paths, err := f.placed()
	if err != nil {
		return err
	}
	owned := setOf(slices.Collect(maps.Values(paths))...)
	if err := f.transact(func(c *catalog) (*catalog, error) {
		return c, c.discoverExisting(f.root, device, owned)
	}); err != nil {
		return err
	}
	entries, err := f.entries()
	if err != nil {
		return err
	}
	for _, id := range sortedKeys(entries) {
		e := entries[id]
		if _, bound := paths[id]; bound || e.deleted() {
			continue
		}
		for _, path := range append([]string{e.path}, sortedKeys(e.aliases)...) {
			if !owned.has(path) && f.exists(path) {
				paths[id], owned[path] = path, struct{}{}
				break
			}
		}
	}
	return inOrder(
		func() error { return f.savePlaced(paths) },
		func() error { return f.bindReferences(entries, paths) },
		f.bindLinks,
	)
}

func (f *files) exists(path string) bool {
	target, err := safeJoin(f.root, path)
	return err == nil && exists(target)
}

// containedPath refuses a path whose parent folder leads out of the vault.
func (f *files) containedPath(path string) (string, error) {
	target, err := safeJoin(f.root, path)
	if err != nil {
		return "", err
	}
	for folder := filepath.Dir(target); len(folder) > len(filepath.Clean(f.root)); folder = filepath.Dir(folder) {
		if info, err := os.Lstat(folder); err == nil && info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			return "", cmdError("errors.pathEscape")
		} else if err == nil && !info.IsDir() {
			return "", cmdError("errors.targetExists") // a note is no folder
		}
	}
	return target, nil
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
