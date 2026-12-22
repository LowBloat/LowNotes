package backend

import (
	"context"
	"io/fs"
	"maps"
	"path/filepath"
	"time"
)

// Listing thousands of notes takes a while on Windows, so there a look waits for a
// notice of the system, and is taken anyway once a minute, as a network drive may
// not give any. The other systems have no notice and look all the time.
const (
	lookInterval  = time.Second // often enough to seem immediate
	lookShare     = 50          // a large vault is looked at for up to 1/50 of the time
	noticedShare  = 20          // the same after a notice
	lookUnnoticed = time.Minute
)

// fileLook is a note or folder as found on disk.
type fileLook struct {
	size, modifiedMs int64
	isDir            bool
}

// lookAtFiles finds what listVaultItems does, without opening the notes. A folder
// that cannot be read, as when its drive was removed, is not one without notes.
func lookAtFiles(root string) (map[string]fileLook, error) {
	found := map[string]fileLook{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if path == root {
			return err
		}
		if err != nil {
			return nil // listVaultItems leaves it out too
		}
		name := entry.Name()
		switch {
		case hiddenName(name) && entry.IsDir():
			return filepath.SkipDir
		case hiddenName(name), entry.Type()&fs.ModeSymlink != 0, !entry.IsDir() && !isMarkdown(name):
			return nil
		}
		look := fileLook{isDir: entry.IsDir()}
		if !look.isDir {
			info, err := entry.Info()
			if err != nil {
				return nil // just removed
			}
			look.size, look.modifiedMs = info.Size(), info.ModTime().UnixMilli()
		}
		relative, err := filepath.Rel(root, path)
		found[filepath.ToSlash(relative)] = look
		return err
	})
	return found, err
}

// itemsForPage is items for the window, which is told when they change on disk.
func (v *openVault) itemsForPage() ([]VaultItem, error) {
	items, err := v.items()
	if err == nil {
		shown := make(map[string]fileLook, len(items))
		for _, item := range items {
			look := fileLook{isDir: item.IsDir}
			if !item.IsDir {
				look.size, look.modifiedMs = item.Size, item.ModifiedMs
			}
			shown[item.Path] = look
		}
		v.shownMu.Lock()
		v.shown = shown
		v.shownMu.Unlock()
	}
	return items, err
}

// WatchFiles brings into the window what other programs do to the open vault,
// until ctx ends.
func (a *App) WatchFiles(ctx context.Context) {
	var vault *openVault
	var last map[string]fileLook
	var changes notice
	noticed := false
	forget := func() {
		if noticed {
			changes.close()
		}
		last, noticed = nil, false
	}
	defer forget()
	for {
		started := time.Now()
		active, err := a.active()
		if err != nil || active.openVault != vault {
			forget()
			vault = active.openVault
		}
		if vault != nil {
			if !noticed { // before the look, so that nothing falls between them
				changes, noticed = noticeOf(vault.files.root)
			}
			if last = a.lookOutside(active, last); last == nil {
				forget()
			}
		}
		share := time.Duration(lookShare)
		if noticed {
			share = noticedShare
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(lookInterval, share*time.Since(started))):
		}
		if !noticed || vault.differs(last) {
			continue
		}
		for quiet := time.Now(); !changes.wait(lookInterval); {
			if active, err := a.active(); ctx.Err() != nil || err != nil || active.openVault != vault {
				break
			}
			if time.Since(quiet) > lookUnnoticed {
				// The folder may be another one with the same name.
				changes.close()
				changes, noticed = noticeOf(vault.files.root)
				break
			}
		}
	}
}

// differs is whether a look found what the window does not show yet.
func (v *openVault) differs(look map[string]fileLook) bool {
	v.shownMu.Lock()
	defer v.shownMu.Unlock()
	return v.shown != nil && !maps.Equal(v.shown, look)
}

// lookOutside compares the vault with what the window shows. A file counts once two
// looks in a row found it the same: before that it may still be being written.
func (a *App) lookOutside(v activeVault, last map[string]fileLook) map[string]fileLook {
	now, err := lookAtFiles(v.files.root)
	if err != nil {
		return nil // nothing to compare the next look with
	}
	changed := v.changedSince(now, last)
	if len(changed) == 0 {
		return now
	}
	outside := false
	var open received
	_ = v.do(func(f *files) error {
		for _, path := range changed {
			look, exists := now[path]
			if exists && !look.isDir && f.docs[path] != nil {
				content, err := readNoteFile(f.root, path)
				if err != nil {
					continue // in use by the other program: the next look tries again
				}
				if content == textOf(f.docs[path]) {
					v.show(path, look, true) // LowNotes wrote it
					continue
				}
			}
			if exists && path == f.reading {
				state, err := f.state(path) // with the change
				if err != nil {
					continue
				}
				open = received{note: path, state: state}
			}
			v.show(path, look, exists)
			outside = true
		}
		return nil
	})
	if open.state != nil {
		a.emitCrdt(v.id, open.note, open.state)
	}
	if outside {
		a.host.Emit("vault:changed", nil)
		a.syncNow(v.id)
	}
	return now
}

func (v *openVault) changedSince(now, last map[string]fileLook) (changed []string) {
	v.shownMu.Lock()
	defer v.shownMu.Unlock()
	if v.shown == nil || last == nil {
		return nil
	}
	for path, look := range now {
		if shown, known := v.shown[path]; !known || shown != look {
			if before, was := last[path]; was && before == look {
				changed = append(changed, path)
			}
		}
	}
	for path := range v.shown {
		_, exists := now[path]
		if _, was := last[path]; !exists && !was {
			changed = append(changed, path)
		}
	}
	return changed
}

func (v *openVault) show(path string, look fileLook, exists bool) {
	v.shownMu.Lock()
	defer v.shownMu.Unlock()
	if exists {
		v.shown[path] = look
	} else {
		delete(v.shown, path)
	}
}
