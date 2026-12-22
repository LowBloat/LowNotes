package backend

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/reearth/ygo/crdt"
)

// Moving files to where the catalog says they are. Every change, made here or
// received, takes the same road: the catalog learns of it, all affected files
// go to a staging folder, then each goes to its new place. Swapped names and
// nested folders need no special case, and a durable intent lets a restart
// finish the job. Deleted files stay in the trash, which has the same layout
// as in catalog_sync.rs.

const (
	pendingStructure = ".lownotes/pending-structure"
	pendingCatalog   = ".lownotes/pending-catalog.json"
	pendingMoves     = ".lownotes/pending-moves"  // only v0.5 writes these two
	pendingCreations = ".lownotes/pending-create" //
	trashFolder      = ".lownotes/trash"
	maxIntentBytes   = 24 << 20
)

type structureItem struct {
	ID          string   `json:"id"`
	Old         string   `json:"old"`
	New         optional `json:"new"` // none: deleted
	IsDir       bool     `json:"is_dir"`
	Location    location `json:"location"`
	RestoreFrom optional `json:"restore_from"` // trash record
}

type structureIntent struct {
	Version   uint8             `json:"version"`
	CreatedMs int64             `json:"created_ms"`
	Device    string            `json:"device"`
	Catalog   *catalog          `json:"catalog"`
	Before    map[string]string `json:"before"`
	Items     []structureItem   `json:"items"`

	resolved map[string]*resolvedEntry
}

type structureProgress struct {
	Staged bool  `json:"staged"`
	Placed idSet `json:"placed"`
}

func parseStructure(data []byte) (*structureIntent, error) {
	if len(data) > maxIntentBytes {
		return nil, errors.New("structural intent is too large")
	}
	var intent structureIntent
	if err := json.Unmarshal(data, &intent); err != nil {
		return nil, err
	}
	if intent.Version != 1 || !validDevice(intent.Device) || intent.Catalog == nil {
		return nil, errors.New("invalid structural intent")
	}
	resolved, err := intent.Catalog.resolve()
	if err != nil {
		return nil, err
	}
	seen := idSet{}
	for _, item := range intent.Items {
		e := resolved[item.ID]
		if e == nil || seen.has(item.ID) || !validVaultPath(item.Old) || item.IsDir != e.isDir ||
			item.RestoreFrom != "" && !isHexID(string(item.RestoreFrom)) ||
			e.deleted() != (item.New == "") || item.New != "" && string(item.New) != e.path {
			return nil, errors.New("invalid structural item")
		}
		seen[item.ID] = struct{}{}
	}
	for id, path := range intent.Before {
		if resolved[id] == nil || !validVaultPath(path) {
			return nil, errors.New("invalid structural bindings")
		}
	}
	intent.resolved = resolved
	return &intent, nil
}

func validStructure(data []byte) bool { _, err := parseStructure(data); return err == nil }

func readStructure(folder string) (*structureIntent, error) {
	data, err := readValidated(filepath.Join(folder, "intent.json"), validStructure)
	if err != nil || data == nil {
		return nil, err
	}
	return parseStructure(data)
}

func savedState(folder, id string) string { return filepath.Join(folder, "states", id+".bin") }
func savedItem(folder, id string) string  { return filepath.Join(folder, "items", id) }

func (f *files) trash(record string) string {
	return filepath.Join(f.root, filepath.FromSlash(trashFolder), record)
}

// readSavedDoc loads the history kept beside a staged or deleted note.
func readSavedDoc(folder string, item structureItem) (*crdt.Doc, error) {
	data, err := readValidated(savedState(folder, item.ID), validStateFile(item.Old))
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, errors.New("structural history is unavailable")
	}
	state, err := stateOf(item.Old, data)
	if err != nil {
		return nil, err
	}
	return docFromState(state)
}

// recoverStructure completes interrupted changes, of this version or of v0.5.
func (f *files) recoverStructure() error {
	pending := filepath.Join(f.root, filepath.FromSlash(pendingStructure))
	for _, folder := range journalFolders(pending) {
		intent, err := readStructure(folder)
		if err != nil {
			return err
		}
		if intent == nil {
			if hasFiles(filepath.Join(folder, "items")) || hasFiles(filepath.Join(folder, "external")) {
				reportRecovery(folder, false)
				return errors.New("structural recovery data has no valid intent")
			}
			_ = removeAll(folder) // stopped before anything moved
			continue
		}
		if err := f.finishStructure(folder, intent); err != nil {
			reportRecovery(filepath.Join(folder, "intent.json"), false)
			return err
		}
		reportRecovery(f.catalogPath(), true)
	}
	for _, old := range []string{pendingMoves, pendingCreations} {
		for _, folder := range journalFolders(filepath.Join(f.root, filepath.FromSlash(old))) {
			if exists(filepath.Join(folder, "intent.json")) {
				reportRecovery(folder, false) // opening the vault in v0.5 completes it
			}
		}
	}
	if err := f.recoverCatalog(); err != nil {
		return err
	}
	if !f.hasCatalog() {
		return nil
	}
	_, err := f.materialize("recovery")
	return err
}

// recoverCatalog takes in a catalog that v0.5 received and did not merge yet.
func (f *files) recoverCatalog() error {
	type queued struct {
		Version uint8    `json:"version"`
		Catalog *catalog `json:"catalog"`
	}
	parse := func(data []byte) (q queued, err error) {
		if err = json.Unmarshal(data, &q); err == nil && (q.Version != 1 || q.Catalog == nil) {
			err = errors.New("invalid pending catalog")
		} else if err == nil {
			err = q.Catalog.validate()
		}
		return q, err
	}
	file := filepath.Join(f.root, filepath.FromSlash(pendingCatalog))
	data, err := readValidated(file, func(data []byte) bool { _, err := parse(data); return err == nil })
	if err != nil || data == nil {
		return err
	}
	q, err := parse(data)
	if err != nil {
		return err
	}
	return inOrder(func() error { return f.mergeCatalog(q.Catalog) }, func() error { return removeJournal(file) })
}

func journalFolders(parent string) []string {
	entries, _ := os.ReadDir(parent)
	var folders []string
	for _, e := range entries {
		if e.IsDir() && isHexID(e.Name()) {
			folders = append(folders, filepath.Join(parent, e.Name()))
		}
	}
	return folders
}

func hasFiles(folder string) bool {
	entries, _ := os.ReadDir(folder)
	return len(entries) > 0
}

// receiveCatalog merges the structural history of another device and applies it
// to the files. It returns how many items moved, appeared or went.
func (f *files) receiveCatalog(remote *catalog, device string) (int, error) {
	if err := f.prepare(device); err != nil {
		return 0, err
	}
	if err := inOrder(func() error { return f.admitCatalog(remote, device) }, func() error { return f.step("catalog") }); err != nil {
		return 0, err
	}
	return f.materialize(device)
}

// materialize moves what is not where the catalog says.
func (f *files) materialize(device string) (int, error) {
	planned, err := f.catalog()
	if err != nil {
		return 0, err
	}
	entries, err := f.entries()
	if err != nil {
		return 0, err
	}
	paths, err := f.placed()
	if err != nil {
		return 0, err
	}
	var items []structureItem
	leaving := idSet{} // folders, by path
	for id, old := range paths {
		if e := entries[id]; e != nil && e.isDir && (e.deleted() || old != e.path) {
			leaving[old] = struct{}{}
		}
	}
	var trashed map[string]trashedItem
	for _, id := range sortedKeys(entries) {
		e := entries[id]
		if old, bound := paths[id]; bound {
			// What now belongs to another folder with the same name stays where it
			// is, and still has to come out of the one that goes.
			if !e.deleted() && old == e.path && !isInside(old, leaving) || !f.exists(old) {
				continue
			}
			item := structureItem{ID: id, Old: old, IsDir: e.isDir, Location: e.location}
			if !e.deleted() {
				item.New = optional(e.path)
			}
			items = append(items, item)
		} else if !e.deleted() && !f.exists(e.path) {
			if trashed == nil {
				if trashed, err = f.trashed(); err != nil {
					return 0, err
				}
			}
			if t, ok := trashed[id]; ok {
				t.item.New, t.item.RestoreFrom = optional(e.path), optional(t.record)
				items = append(items, t.item)
			}
		}
	}
	if len(items) == 0 {
		return 0, f.settle(paths, planned, device)
	}
	folder := filepath.Join(f.root, filepath.FromSlash(pendingStructure), randomID())
	if err := os.MkdirAll(filepath.Join(folder, "states"), 0o755); err != nil {
		return 0, err
	}
	for _, item := range items {
		if item.IsDir {
			continue
		}
		var doc *crdt.Doc
		if item.RestoreFrom != "" {
			doc, err = readSavedDoc(f.trash(string(item.RestoreFrom)), item)
		} else {
			doc, err = f.noteDoc(item.Old)
		}
		if err != nil {
			return 0, err
		}
		if err := writeAtomic(savedState(folder, item.ID), encodeStateFile(item.Old, doc.EncodeStateAsUpdate())); err != nil {
			return 0, err
		}
	}
	intent := &structureIntent{
		Version: 1, CreatedMs: time.Now().UnixMilli(), Device: device,
		Catalog: planned, Before: paths, Items: items, resolved: entries,
	}
	data, err := toJSON(intent, false)
	if err != nil {
		return 0, err
	}
	return len(items), inOrder(
		func() error { return writeAtomic(filepath.Join(folder, "intent.json"), data) },
		func() error { return f.step("intent") },
		func() error { return f.finishStructure(folder, intent) },
	)
}

func isInside(path string, folders idSet) bool {
	if len(folders) == 0 {
		return false
	}
	for folder, _ := splitPath(path); folder != ""; folder, _ = splitPath(folder) {
		if folders.has(folder) {
			return true
		}
	}
	return false
}

// settle records what is in place and that this device applied the catalog.
func (f *files) settle(paths map[string]string, applied *catalog, device string) error {
	entries, err := f.entries()
	if err != nil {
		return err
	}
	for id, e := range entries {
		if e.deleted() {
			delete(paths, id)
			continue
		}
		target, err := safeJoin(f.root, e.path)
		if err != nil {
			return err
		}
		if e.isDir {
			if err := inOrder(
				func() error { return makeRoom(target) },
				func() error { return os.MkdirAll(target, 0o755) },
			); err != nil {
				return err
			}
		}
		if exists(target) {
			paths[id] = e.path
		}
	}
	return inOrder(
		func() error { return f.savePlaced(paths) },
		func() error { return f.followAll(entries) },
		func() error {
			return f.transact(func(c *catalog) (*catalog, error) { return c, c.acknowledge(device, applied.operationIDs()) })
		},
	)
}

func depth(path string) int { return strings.Count(path, "/") }

// finishStructure can start over at any point: each step first looks at what a
// previous attempt left done.
func (f *files) finishStructure(folder string, intent *structureIntent) error {
	defer clear(f.looked)
	clear(f.looked)
	if err := f.mergeCatalog(intent.Catalog); err != nil {
		return err
	}
	progress, err := readProgress(folder, intent)
	if err != nil {
		return err
	}
	save := func() error {
		data, err := toJSON(progress, false)
		if err != nil {
			return err
		}
		return writeAtomic(filepath.Join(folder, "progress.json"), data)
	}
	if !progress.Staged {
		if err := f.stage(folder, intent); err != nil {
			return err
		}
		progress.Staged = true
		if err := inOrder(save, func() error { return f.step("staged") }); err != nil {
			return err
		}
	}
	// Folders first, from the vault down: files then have where to go.
	items := slices.SortedStableFunc(slices.Values(intent.Items), func(a, b structureItem) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return cmp.Compare(depth(string(a.New)), depth(string(b.New)))
	})
	for _, item := range items {
		if progress.Placed.has(item.ID) {
			continue
		}
		if item.New != "" {
			err = f.placeItem(folder, intent, item)
		} else if !item.IsDir {
			err = f.reviewDeleted(folder, intent.resolved[item.ID], item)
		}
		if err != nil {
			return err
		}
		progress.Placed[item.ID] = struct{}{}
		if err := inOrder(save, func() error { return f.step("placed") }); err != nil {
			return err
		}
	}
	// Not as in the intent: a copy made just now may have one of the old names.
	current, err := f.entries()
	if err != nil {
		return err
	}
	live, notes := idSet{}, idSet{}
	for _, e := range current {
		if !e.deleted() {
			live[e.path] = struct{}{}
			if !e.isDir {
				notes[e.path] = struct{}{}
			}
		}
	}
	for _, item := range intent.Items {
		delete(f.docs, item.Old)
		if item.RestoreFrom == "" && !live.has(item.Old) && f.exists(item.Old) && !f.onlyRecased(item) {
			if err := f.setAside(folder, item); err != nil {
				return err
			}
		}
		if !item.IsDir && (!notes.has(item.Old) || !f.exists(item.Old)) {
			if err := removeState(f.root, item.Old); err != nil {
				return err
			}
		}
	}
	paths, err := f.placed()
	if err != nil {
		return err
	}
	if err := inOrder(
		func() error { return f.settle(paths, intent.Catalog, intent.Device) },
		func() error { return f.step("settled") },
	); err != nil {
		return err
	}
	if !hasFiles(filepath.Join(folder, "items")) && !exists(filepath.Join(folder, "external")) {
		// Nothing but moves: the notes have their history with them.
		if err := removeJournal(filepath.Join(folder, "intent.json")); err != nil {
			return err
		}
		return removeAll(folder)
	}
	if err := os.MkdirAll(f.trash(""), 0o755); err != nil {
		return err
	}
	return renamePath(folder, f.trash(filepath.Base(folder)))
}

// onlyRecased: where file names ignore case, the old name still finds the file.
func (f *files) onlyRecased(item structureItem) bool {
	if !strings.EqualFold(item.Old, string(item.New)) {
		return false
	}
	return sameFile(filepath.Join(f.root, item.Old), filepath.Join(f.root, string(item.New)))
}

func readProgress(folder string, intent *structureIntent) (*structureProgress, error) {
	parse := func(data []byte) (*structureProgress, error) {
		progress := &structureProgress{Placed: idSet{}}
		if data == nil {
			return progress, nil
		}
		err := json.Unmarshal(data, progress)
		if err == nil && !progress.Staged && len(progress.Placed) > 0 {
			err = errors.New("invalid structural progress")
		}
		return progress, err
	}
	data, err := readValidated(filepath.Join(folder, "progress.json"), func(data []byte) bool {
		_, err := parse(data)
		return err == nil
	})
	if err != nil {
		return nil, err
	}
	return parse(data)
}

// stage takes the files away from their old places, deepest first, so that a
// folder moves with only what the catalog does not know, such as pictures.
func (f *files) stage(folder string, intent *structureIntent) error {
	items := slices.SortedStableFunc(slices.Values(intent.Items), func(a, b structureItem) int {
		if a.IsDir != b.IsDir {
			if b.IsDir {
				return -1
			}
			return 1
		}
		return cmp.Compare(depth(b.Old), depth(a.Old))
	})
	if err := os.MkdirAll(filepath.Join(folder, "items"), 0o755); err != nil {
		return err
	}
	for _, item := range items {
		staged := savedItem(folder, item.ID)
		if item.RestoreFrom != "" {
			if !exists(staged) {
				if err := copyTree(savedItem(f.trash(string(item.RestoreFrom)), item.ID), staged); err != nil {
					return err
				}
			}
			continue
		}
		source, err := safeJoin(f.root, item.Old)
		if err != nil {
			return err
		}
		if exists(staged) {
			if exists(source) { // made again after the interruption
				if err := f.setAside(folder, item); err != nil {
					return err
				}
			}
			continue
		}
		if err := inOrder(
			func() error { return renamePath(source, staged) },
			func() error { return f.step("moved away") },
		); err != nil {
			return fmt.Errorf("stage structural source: %w", err)
		}
	}
	return nil
}

func (f *files) placeItem(folder string, intent *structureIntent, item structureItem) error {
	path := string(item.New)
	destination, err := safeJoin(f.root, path)
	if err != nil {
		return err
	}
	if staged := savedItem(folder, item.ID); exists(staged) {
		if err := inOrder(
			func() error { return movePreserving(staged, destination) },
			func() error { return f.step("moved in") },
		); err != nil {
			return err
		}
	}
	if item.IsDir {
		return nil
	}
	content, err := os.ReadFile(destination)
	if err != nil {
		return err
	}
	doc, err := readSavedDoc(folder, item)
	if err != nil {
		return err
	}
	// A previous attempt may have saved this note here already, and been
	// edited since. A history of the note that had this name is not ours.
	others := slices.Collect(maps.Values(intent.Before))
	if intent.Before[item.ID] == path || !slices.Contains(others, path) {
		current, err := readState(f.root, path)
		if err != nil {
			return err
		}
		if current != nil {
			if err := crdt.ApplyUpdateV1(doc, current, nil); err != nil {
				return err
			}
		}
	}
	replaceText(doc, string(content))
	return f.commit(path, doc)
}

// makeRoom renames a file that is where a folder goes. It cannot be a note:
// the catalog gives those another name.
func makeRoom(folder string) error {
	if info, err := os.Lstat(folder); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return keepBeside(folder)
}

// keepBeside turns a file into a copy with another name.
func keepBeside(file string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	extension := filepath.Ext(file)
	copied := fmt.Sprintf("%s (move conflict %s)%s", strings.TrimSuffix(file, extension), hashHex(data)[:10], extension)
	if existing, err := os.ReadFile(copied); err == nil && string(existing) != string(data) {
		return errors.New("move conflict copy collision")
	}
	if err := writeAtomic(copied, data); err != nil {
		return err
	}
	reportRecovery(copied, true)
	return removeFile(file)
}

// movePreserving never overwrites: folders merge, and a file in the way
// becomes a copy beside the one that arrives.
func movePreserving(source, destination string) error {
	at, err := os.Lstat(destination)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return err
		}
		return renamePath(source, destination)
	}
	if err != nil {
		return err
	}
	from, err := os.Lstat(source)
	switch {
	case err != nil:
		return err
	case from.IsDir() && at.IsDir():
		children, err := os.ReadDir(source)
		if err != nil {
			return err
		}
		for _, child := range children {
			if child.Type()&fs.ModeSymlink != 0 {
				return errors.New("cannot merge a symbolic link into an occupied destination")
			}
			if err := movePreserving(filepath.Join(source, child.Name()), filepath.Join(destination, child.Name())); err != nil {
				return err
			}
		}
		return removeFile(source)
	case at.Mode().IsRegular():
		if err := keepBeside(destination); err != nil {
			return err
		}
		return renamePath(source, destination)
	}
	return errors.New("structural destination has a different type")
}

func copyTree(source, destination string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() {
		data, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		return writeAtomic(destination, data)
	}
	if !info.IsDir() {
		return cmdError("errors.undoUnsupportedItem")
	}
	// Under another name until complete: what exists counts as staged.
	partial := destination + ".partial"
	if err := inOrder(
		func() error { return removeAll(partial) },
		func() error { return os.MkdirAll(partial, 0o755) },
	); err != nil {
		return err
	}
	children, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := copyTree(filepath.Join(source, child.Name()), filepath.Join(partial, child.Name())); err != nil {
			return err
		}
	}
	return renamePath(partial, destination)
}

// setAside keeps what appeared at a path that no longer has an identity: each
// note as a copy with one, and the original beside the journal.
func (f *files) setAside(folder string, item structureItem) error {
	source, err := safeJoin(f.root, item.Old)
	if err != nil {
		return err
	}
	err = filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() || !isMarkdown(path) {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		original, err := filepath.Rel(f.root, path)
		if err != nil {
			return err
		}
		stem := strings.TrimSuffix(entry.Name(), filepath.Ext(path))
		hash := hashHex([]byte(item.ID + ":" + original + ":" + string(content)))
		name := fmt.Sprintf("%s (recreated conflict %s).md", truncateBytes(stem, 160), hash[:12])
		copied, _, err := f.keepCopy(name, string(content), nil)
		if err == nil {
			reportRecovery(filepath.Join(f.root, copied), true)
		}
		return err
	})
	if err != nil {
		return err
	}
	external := filepath.Join(folder, "external", item.ID)
	if err := os.MkdirAll(external, 0o755); err != nil {
		return err
	}
	return renamePath(source, filepath.Join(external, randomID()))
}

func (f *files) reviewDeleted(folder string, e *resolvedEntry, item structureItem) error {
	content, err := os.ReadFile(savedItem(folder, item.ID))
	if err != nil {
		return err
	}
	doc, err := readSavedDoc(folder, item)
	if err != nil {
		return err
	}
	replaceText(doc, string(content))
	_, err = f.keepUnseenText(e, string(content), doc.EncodeStateAsUpdate())
	return err
}

// keepUnseenText saves a text that whoever deleted the note had not seen. The
// copy is the same on every device and never inside a deleted folder.
func (f *files) keepUnseenText(e *resolvedEntry, content string, state []byte) (string, error) {
	hash := hashHex([]byte(content))
	unseen := false
	for _, seen := range e.deletions {
		unseen = unseen || string(seen) != hash
	}
	if !unseen {
		return "", nil
	}
	_, name := splitPath(e.path)
	stem := truncateBytes(strings.TrimSuffix(name, filepath.Ext(name)), 170)
	name = fmt.Sprintf("%s (deleted conflict %s-%s).md", stem, e.id[:8], hash[:10])
	name, made, err := f.keepCopy(name, content, state)
	if err != nil || !made {
		return "", err
	}
	reportRecovery(filepath.Join(f.root, name), true)
	return name, nil
}

// createItem makes a note, or a folder when content is nil.
func (f *files) createItem(path string, content *string, device string) error {
	if !validVaultPath(path) || content != nil && !isMarkdown(path) {
		return cmdError("errors.pathEscape")
	}
	if content != nil && len(*content) > maxNoteBytes {
		return cmdError("errors.noteTooLarge")
	}
	target, err := f.containedPath(path)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(target); err == nil {
		if content == nil && info.IsDir() {
			return f.prepare(device)
		}
		return cmdError("errors.noteExists")
	}
	if err := f.prepare(device); err != nil {
		return err
	}
	current, err := f.catalog()
	if err != nil {
		return err
	}
	next := current.clone()
	id, known, err := next.create(path, content == nil, device)
	if err != nil {
		return err
	}
	if content != nil {
		doc := crdt.New()
		if known {
			insertText(doc, *content) // someone else may have used the derived author
		} else if doc, err = docFromState(createdState(id, *content)); err != nil {
			return err
		}
		// The text comes first: after an interruption it is a new file like any
		// other, while an identity without a text would hold the name forever.
		if err := inOrder(
			func() error { return f.commit(path, doc) },
			func() error { return f.step("created") },
		); err != nil {
			return err
		}
	}
	return inOrder(
		func() error { return f.transact(func(*catalog) (*catalog, error) { return next, nil }) },
		func() error { return f.step("catalog") },
		func() error {
			paths, err := f.placed()
			if err != nil {
				return err
			}
			return f.settle(paths, next, device)
		},
	)
}

// create gives a path a new identity even when it once had another one. known
// means that a note with this name exists elsewhere and its text did not arrive
// yet: the one made here is then the same note.
func (c *catalog) create(path string, isDir bool, author string) (id string, known bool, err error) {
	resolved, err := c.resolve()
	if err != nil {
		return "", false, err
	}
	var parent optional
	err = eachPrefix(path, isDir, func(prefix, name string, dir bool) error {
		if e := findPath(resolved, prefix); e != nil {
			if e.isDir != dir {
				return cmdError("errors.noteExists")
			}
			parent, known = optional(e.id), true
			return nil
		}
		// Some file systems tell them apart, but the devices of others get them too.
		if e := sameName(resolved, prefix, ""); e != nil && e.isDir != dir && prefix != path {
			return cmdError("errors.targetExists") // a note is no folder
		} else if e != nil {
			return cmdError("errors.noteExists")
		}
		id := randomID()
		c.add(author, change{Kind: changeCreate, ID: id, Entry: &entry{dir, location{parent, name}}})
		parent, known = optional(id), false
		return nil
	})
	if err == nil {
		err = c.validate()
	}
	return string(parent), known, err
}

// sameName finds another note or folder whose path differs only in case.
func sameName(entries map[string]*resolvedEntry, path, except string) *resolvedEntry {
	for id, e := range entries {
		if id != except && !e.deleted() && strings.EqualFold(e.path, path) {
			return e
		}
	}
	return nil
}

func (f *files) renameItem(from, to, device string) error {
	if !validVaultPath(from) || !validVaultPath(to) || from == to || strings.HasPrefix(to, from+"/") {
		return cmdError("errors.pathEscape")
	}
	source, err := f.containedPath(from)
	if err != nil {
		return err
	}
	target, err := f.containedPath(to)
	if err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if err != nil {
		return cmdError("errors.sourceNotFound")
	}
	if !info.IsDir() && (!info.Mode().IsRegular() || !isMarkdown(from) || !isMarkdown(to)) {
		return cmdError("errors.undoUnsupportedItem")
	}
	if exists(target) && !sameFile(source, target) {
		return cmdError("errors.targetExists")
	}
	if err := f.prepare(device); err != nil {
		return err
	}
	if err := f.transact(func(c *catalog) (*catalog, error) {
		id, err := c.ensurePath(from, info.IsDir(), device)
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			if err := c.adopt(from, device); err != nil {
				return nil, err
			}
		}
		before, err := c.resolve()
		if err != nil {
			return nil, err
		}
		if sameName(before, to, id) != nil {
			return nil, cmdError("errors.targetExists")
		}
		folder, name := splitPath(to)
		at := location{Name: name}
		if folder != "" {
			parent, err := c.ensurePath(folder, true, device)
			if err != nil {
				return nil, err
			}
			at.Parent = optional(parent)
		}
		if _, err := c.push(device, change{Kind: changeMove, ID: id, Location: &at}); err != nil {
			return nil, err
		}
		resolved, err := c.resolve()
		if err == nil && resolved[id].path != to {
			err = cmdError("errors.targetExists") // a note still to arrive has the name
		}
		return c, err
	}); err != nil {
		return err
	}
	if err := f.step("catalog"); err != nil {
		return err
	}
	_, err = f.materialize(device)
	return err
}

// adopt gives a folder what is in it on disk but belongs to a deleted folder
// that had the same path. Otherwise a rename would leave it at the old one.
func (c *catalog) adopt(folder, author string) error {
	resolved, err := c.resolve()
	if err != nil {
		return err
	}
	for _, id := range sortedKeys(resolved) {
		e := resolved[id]
		if e.deleted() || !strings.HasPrefix(e.path, folder+"/") {
			continue
		}
		owner := resolved[string(e.location.Parent)]
		if owner != nil && !owner.deleted() {
			continue
		}
		parent, name := splitPath(e.path)
		at, err := c.ensurePath(parent, true, author)
		if err != nil {
			return err
		}
		if _, err := c.push(author, change{Kind: changeMove, ID: id, Location: &location{optional(at), name}}); err != nil {
			return err
		}
	}
	return nil
}

func (f *files) deleteItem(path, device string) error {
	if err := f.prepare(device); err != nil {
		return err
	}
	entries, err := f.entries()
	if err != nil {
		return err
	}
	target := findPath(entries, path)
	if target == nil || !f.exists(path) {
		return cmdError("errors.sourceNotFound")
	}
	observed := map[string]optional{}
	for id, e := range entries {
		if e.deleted() || e.path != path && !strings.HasPrefix(e.path, path+"/") {
			continue
		}
		observed[id] = ""
		if !e.isDir {
			content, err := readNoteFile(f.root, e.path)
			if err != nil {
				return err
			}
			observed[id] = optional(hashHex([]byte(content)))
		}
	}
	if err := f.transact(func(c *catalog) (*catalog, error) {
		_, err := c.push(device, change{Kind: changeDelete, ID: target.id, Observed: observed})
		return c, err
	}); err != nil {
		return err
	}
	if err := f.step("catalog"); err != nil {
		return err
	}
	_, err = f.materialize(device)
	return err
}

type trashedItem struct {
	record    string
	createdMs int64
	clock     uint64
	item      structureItem
}

func (t trashedItem) compare(o trashedItem) int {
	return cmp.Or(cmp.Compare(t.createdMs, o.createdMs), cmp.Compare(t.clock, o.clock), strings.Compare(t.record, o.record))
}

// brings tells whether another item comes back along with this one.
func (t trashedItem) brings(o trashedItem) bool {
	return t.item.ID == o.item.ID || t.item.IsDir && t.record == o.record && strings.HasPrefix(o.item.Old, t.item.Old+"/")
}

// trashed has the newest archive of each identity ever deleted here.
func (f *files) trashed() (map[string]trashedItem, error) {
	latest := map[string]trashedItem{}
	for _, folder := range journalFolders(f.trash("")) {
		record := filepath.Base(folder)
		items, known := f.records[record]
		if !known {
			intent, err := readStructure(folder)
			if err != nil {
				return nil, err
			}
			if intent != nil {
				for _, item := range intent.Items {
					if item.New == "" {
						items = append(items, trashedItem{record, intent.CreatedMs, intent.Catalog.lastClock(), item})
					}
				}
			}
			f.records[record] = items
		}
		for _, t := range items {
			if old, ok := latest[t.item.ID]; (!ok || old.compare(t) < 0) && exists(savedItem(folder, t.item.ID)) {
				latest[t.item.ID] = t
			}
		}
	}
	return latest, nil
}

// deletedDoc is the history a note had when it was deleted here, or nil.
func (f *files) deletedDoc(id string) (*crdt.Doc, error) {
	trashed, err := f.trashed()
	if err != nil {
		return nil, err
	}
	t, ok := trashed[id]
	if !ok {
		return nil, nil
	}
	return readSavedDoc(f.trash(t.record), t.item)
}

// restorable lists what can come back, the last deleted first. A folder is one
// entry with everything deleted along with it.
func (f *files) restorable() ([]trashedItem, map[string]trashedItem, error) {
	entries, err := f.entries()
	if err != nil {
		return nil, nil, err
	}
	trashed, err := f.trashed()
	if err != nil {
		return nil, nil, err
	}
	maps.DeleteFunc(trashed, func(id string, _ trashedItem) bool { return entries[id] == nil || !entries[id].deleted() })
	var list []trashedItem
	for _, t := range trashed {
		inside := false
		for _, parent := range trashed {
			inside = inside || parent.item.IsDir && parent.record == t.record && strings.HasPrefix(t.item.Old, parent.item.Old+"/")
		}
		if !inside {
			list = append(list, t)
		}
	}
	slices.SortFunc(list, func(a, b trashedItem) int {
		return cmp.Or(b.compare(a), strings.Compare(b.item.Old, a.item.Old))
	})
	return list, trashed, nil
}

type restoredItem struct {
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	HasMore bool   `json:"has_more"`
}

func (f *files) restoreLatest(device string) (*restoredItem, error) {
	if err := f.prepare(device); err != nil {
		return nil, err
	}
	list, trashed, err := f.restorable()
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return f.restore(list[0], trashed, device)
}

// restoreSelected brings back what the user chose in the trash.
func (f *files) restoreSelected(record, id, device string) (*restoredItem, error) {
	if err := f.prepare(device); err != nil {
		return nil, err
	}
	_, trashed, err := f.restorable()
	if err != nil {
		return nil, err
	}
	target, ok := trashed[id]
	if !ok || target.record != record {
		return nil, errHistoryUnavailable
	}
	return f.restore(target, trashed, device)
}

func (f *files) restore(target trashedItem, trashed map[string]trashedItem, device string) (*restoredItem, error) {
	entries, err := f.entries()
	if err != nil {
		return nil, err
	}
	items := map[string]structureItem{}
	for id, t := range trashed {
		if target.brings(t) {
			// Before the catalog says that it is back and every device expects it.
			if _, err := f.checkTrashed(t); err != nil {
				return nil, err
			}
			items[id] = t.item
		}
	}
	// A folder that was deleted too must exist again, without what was in it.
	// Folders that two devices moved into each other have no last parent.
	seen := map[optional]bool{}
	for parent := target.item.Location.Parent; parent != "" && !seen[parent]; parent = entries[string(parent)].location.Parent {
		seen[parent] = true
		if e := entries[string(parent)]; e == nil {
			return nil, errors.New("deleted folder is unavailable")
		} else if e.deleted() {
			if t, ok := trashed[e.id]; ok {
				items[e.id] = t.item
			} else {
				items[e.id] = structureItem{ID: e.id, Old: e.path, IsDir: true, Location: e.location}
			}
		}
	}
	type slot struct {
		parent optional
		name   string
	}
	occupied := map[slot]bool{}
	for _, e := range entries {
		if !e.deleted() {
			occupied[slot{e.location.Parent, lowercase(e.location.Name)}] = true
		}
	}
	locations := map[string]location{}
	ordered := slices.SortedFunc(maps.Values(items), func(a, b structureItem) int {
		return cmp.Or(cmp.Compare(depth(a.Old), depth(b.Old)), strings.Compare(a.Old, b.Old), strings.Compare(a.ID, b.ID))
	})
	for _, item := range ordered {
		at := item.Location
		for counter := 0; occupied[slot{at.Parent, lowercase(at.Name)}]; counter++ {
			at.Name = strings.Replace(conflictName(item.Location.Name, item.ID, item.IsDir, counter), " (path conflict ", " (restored ", 1)
		}
		occupied[slot{at.Parent, lowercase(at.Name)}] = true
		locations[item.ID] = at
	}
	if err := f.transact(func(c *catalog) (*catalog, error) {
		_, err := c.push(device, change{Kind: changeRestore, Locations: locations})
		return c, err
	}); err != nil {
		return nil, err
	}
	if err := f.step("catalog"); err != nil {
		return nil, err
	}
	if _, err := f.materialize(device); err != nil {
		return nil, err
	}
	if entries, err = f.entries(); err != nil {
		return nil, err
	}
	list, _, err := f.restorable()
	return &restoredItem{entries[target.item.ID].path, target.item.IsDir, len(list) > 0}, err
}
