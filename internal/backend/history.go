package backend

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Versions are earlier texts of a note, kept on this device only. They belong
// to the note's identity, so they follow it when it is renamed. Restoring one
// is a new edit, never a return to an old state: other devices merge it.
// Same files as note_history.rs.

const (
	versionsFolder  = ".lownotes/versions"
	versionInterval = time.Minute // at most one while typing
	maxVersionBytes = 64 << 20
)

const errHistoryUnavailable = cmdError("history.unavailable")

type noteVersion struct {
	Version   uint8  `json:"version"`
	ID        string `json:"id"`
	NoteID    string `json:"note_id"`
	Path      string `json:"path"`
	CreatedMs uint64 `json:"created_ms"`
	Hash      string `json:"hash"`
	Content   string `json:"content"`
}

type versionSummary struct {
	ID         string `json:"id"`
	NoteID     string `json:"note_id"`
	Path       string `json:"path"`
	CreatedMs  uint64 `json:"created_ms"`
	Hash       string `json:"hash"`
	Characters int    `json:"characters"`
}

func (v noteVersion) summary() versionSummary {
	return versionSummary{v.ID, v.NoteID, v.Path, v.CreatedMs, v.Hash, utf8.RuneCountInString(v.Content)}
}

// lastVersion is what the next one is compared with.
type lastVersion struct {
	createdMs uint64
	hash      string
}

func nowMs() uint64 { return uint64(time.Now().UnixMilli()) }

func (f *files) versionFile(note, version string) string {
	return filepath.Join(f.path(versionsFolder), note, version+".json")
}

func parseVersion(data []byte, file string) (noteVersion, error) {
	var v noteVersion
	if err := json.Unmarshal(data, &v); err != nil {
		return v, err
	}
	if v.Version != 1 || !isHexID(v.ID) || !isHexID(v.NoteID) || filepath.Base(file) != v.ID+".json" ||
		filepath.Base(filepath.Dir(file)) != v.NoteID || !isMarkdown(v.Path) || !validVaultPath(v.Path) ||
		len(v.Content) > maxNoteBytes || v.CreatedMs == 0 || v.Hash != hashHex([]byte(v.Content)) {
		return v, errors.New("invalid note version")
	}
	return v, nil
}

func readVersion(file string) (noteVersion, error) {
	info, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return noteVersion{}, errHistoryUnavailable
	}
	if err != nil {
		return noteVersion{}, err
	}
	if info.Size() > maxVersionBytes {
		reportRecovery(file, false)
		return noteVersion{}, cmdError("storage.corrupt")
	}
	data, err := readValidated(file, func(data []byte) bool { _, err := parseVersion(data, file); return err == nil })
	if err != nil {
		return noteVersion{}, err
	}
	if data == nil {
		return noteVersion{}, errHistoryUnavailable
	}
	return parseVersion(data, file)
}

// versionFiles lists the files of a folder that are named like versions.
func versionFiles(folder string) ([]string, error) {
	entries, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var files []string
	for _, entry := range entries {
		if id, ok := strings.CutSuffix(entry.Name(), ".json"); ok && isHexID(id) && !entry.IsDir() {
			files = append(files, filepath.Join(folder, entry.Name()))
		}
	}
	return files, err
}

// versions lists the versions of a note, the newest first. A damaged one is
// reported and left out: it must not hide the others or stop a save.
func (f *files) versions(note string) ([]versionSummary, error) {
	files, err := versionFiles(filepath.Join(f.path(versionsFolder), note))
	if err != nil {
		return nil, err
	}
	list := []versionSummary{}
	for _, file := range files {
		if version, err := readVersion(file); err == nil {
			list = append(list, version.summary())
		} else {
			slog.Warn("history: a version cannot be read", "error", err)
		}
	}
	slices.SortFunc(list, func(a, b versionSummary) int {
		return cmp.Or(cmp.Compare(b.CreatedMs, a.CreatedMs), strings.Compare(b.ID, a.ID))
	})
	return list, nil
}

// keepVersion saves the text that a change is about to replace. While typing,
// one per minute; force is for a change that the user may want to undo whole.
func (f *files) keepVersion(path string, previous []byte, replacement string, force bool) error {
	if string(previous) == replacement {
		return nil
	}
	if len(previous) > maxNoteBytes {
		return cmdError("errors.noteTooLarge")
	}
	if !utf8.Valid(previous) {
		return cmdError("errors.noteReadFail")
	}
	entries, err := f.entries()
	if err != nil {
		return err
	}
	note := hashHex([]byte("note:" + path)) // the identity it gets with a catalog
	if e := findPath(entries, path); e != nil && !e.isDir {
		note = e.id
	}
	last, known := f.kept[note]
	if !known {
		list, err := f.versions(note)
		if err != nil {
			return err
		}
		if len(list) > 0 {
			last = lastVersion{list[0].CreatedMs, list[0].Hash}
			f.kept[note] = last
		}
	}
	now, hash := nowMs(), hashHex(previous)
	// Two in the same millisecond keep their order.
	if last.createdMs >= now && last.createdMs-now < 100 {
		now = last.createdMs + 1
	}
	// A clock that was ahead must not stop new versions until it is reached.
	recent := last.createdMs <= now && now-last.createdMs < uint64(versionInterval.Milliseconds())
	if last.hash == hash || recent && !force {
		return nil
	}
	version := noteVersion{Version: 1, ID: randomID(), NoteID: note, Path: path, CreatedMs: now, Hash: hash, Content: string(previous)}
	data, err := toJSON(version, false)
	if err != nil {
		return err
	}
	if err := writeAtomic(f.versionFile(note, version.ID), data); err != nil {
		return err
	}
	f.kept[note] = lastVersion{now, hash}
	return f.step("version")
}

func (f *files) version(note, id string) (noteVersion, error) {
	if !isHexID(note) || !isHexID(id) {
		return noteVersion{}, errors.New("invalid note version identity")
	}
	return readVersion(f.versionFile(note, id))
}

// applyText replaces the text of a note with a version or a merge made by the
// user, unless it changed since the user saw it.
func (f *files) applyText(note, content, expectedHash string) (path string, state []byte, changed bool, err error) {
	if len(content) > maxNoteBytes {
		return "", nil, false, cmdError("errors.noteTooLarge")
	}
	entries, err := f.entries()
	if err != nil {
		return "", nil, false, err
	}
	e := entries[note]
	if e == nil || e.deleted() || e.isDir {
		return "", nil, false, errHistoryUnavailable
	}
	doc, err := f.noteDoc(e.path)
	if err != nil {
		return "", nil, false, err
	}
	current := []byte(textOf(doc))
	if hashHex(current) != expectedHash {
		return "", nil, false, cmdError("history.noteChanged")
	}
	if err := f.keepVersion(e.path, current, content, true); err != nil {
		return "", nil, false, err
	}
	state, changed, err = f.replaceNote(e.path, content)
	return e.path, state, changed, err
}

type noteSnapshot struct {
	NoteID  string `json:"note_id"`
	Path    string `json:"path"`
	Content string `json:"content"`
	Hash    string `json:"hash"`
}

type historyListing struct {
	Note      *noteSnapshot    `json:"note"`
	Versions  []versionSummary `json:"versions"`
	Trash     []trashEntry     `json:"trash"`
	Retention retentionPolicy  `json:"retention"`
}

func (f *files) history(path, device string) (*historyListing, error) {
	if err := f.prepare(device); err != nil {
		return nil, err
	}
	entries, err := f.entries()
	if err != nil {
		return nil, err
	}
	listing := &historyListing{Versions: []versionSummary{}}
	if e := findPath(entries, path); e != nil && !e.isDir {
		doc, err := f.noteDoc(path)
		if err != nil {
			return nil, err
		}
		content := textOf(doc)
		listing.Note = &noteSnapshot{e.id, path, content, hashHex([]byte(content))}
		if listing.Versions, err = f.versions(e.id); err != nil {
			return nil, err
		}
	}
	if listing.Trash, err = f.trashList(); err != nil {
		return nil, err
	}
	if listing.Retention, err = f.retention(); err != nil {
		listing.Retention = retentionPolicy{} // reported; keeps everything until chosen again
	}
	return listing, nil
}

// trashEntry is one selection in the trash. A folder comes back with what was
// deleted along with it.
type trashEntry struct {
	RecordID  string `json:"record_id"`
	NoteID    string `json:"note_id"`
	Path      string `json:"path"`
	IsDir     bool   `json:"is_dir"`
	DeletedMs int64  `json:"deleted_ms"`
	Items     int    `json:"items"`
}

func (f *files) trashList() ([]trashEntry, error) {
	list, trashed, err := f.restorable()
	if err != nil {
		return nil, err
	}
	entries := []trashEntry{}
	for _, t := range list {
		entry := trashEntry{t.record, t.item.ID, t.item.Old, t.item.IsDir, t.createdMs, 0}
		for _, other := range trashed {
			if t.brings(other) {
				entry.Items++
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// readTrash returns the text of a deleted note.
func (f *files) readTrash(record, id string) (string, error) {
	_, trashed, err := f.restorable()
	if err != nil {
		return "", err
	}
	t, ok := trashed[id]
	if !ok || t.record != record || t.item.IsDir {
		return "", errHistoryUnavailable
	}
	return f.checkTrashed(t)
}

// checkTrashed tells whether a deleted note can be restored, and its text.
func (f *files) checkTrashed(t trashedItem) (string, error) {
	folder := f.trash(t.record)
	if t.item.IsDir {
		if !exists(savedItem(folder, t.item.ID)) {
			return "", errHistoryUnavailable
		}
		return "", nil
	}
	info, err := os.Stat(savedItem(folder, t.item.ID))
	if err != nil {
		return "", errHistoryUnavailable
	}
	if info.Size() > maxNoteBytes {
		return "", cmdError("errors.noteTooLarge")
	}
	content, err := readFile(savedItem(folder, t.item.ID))
	if err != nil {
		return "", err
	}
	if _, err := readSavedDoc(folder, t.item); err != nil || !utf8.Valid(content) {
		return "", errHistoryUnavailable
	}
	return string(content), nil
}
