package backend

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// A note is two files, Markdown and history. An intent written first lets a
// restart finish a save that was cut in between. Same files as
// note_transaction.rs.

const pendingNotes = ".lownotes/pending-notes"

type noteIntent struct {
	Version      uint8   `json:"version"`
	Path         string  `json:"path"`
	Content      string  `json:"content"`
	State        []byte  `json:"state"` // base64 in both languages
	PreviousHash *string `json:"previous_hash"`
}

func noteIntentFile(root, path string) string {
	return filepath.Join(root, pendingNotes, hashHex([]byte(path))+".json")
}

func parseNoteIntent(data []byte, file string) (noteIntent, error) {
	var intent noteIntent
	if err := json.Unmarshal(data, &intent); err != nil {
		return intent, err
	}
	if intent.Version != 1 || !isMarkdown(intent.Path) || len(intent.Content) > maxNoteBytes ||
		filepath.Base(file) != filepath.Base(noteIntentFile("", intent.Path)) {
		return intent, errors.New("invalid note transaction")
	}
	doc, err := docFromState(intent.State)
	if err == nil && textOf(doc) != intent.Content {
		err = errors.New("note transaction does not match its collaborative state")
	}
	return intent, err
}

func (f *files) commitNote(path, content string, state []byte) error {
	delete(f.looked, path)
	target, err := safeJoin(f.root, path)
	if err != nil {
		return err
	}
	intent := noteIntent{Version: 1, Path: path, Content: content, State: state}
	previous, err := os.ReadFile(target)
	if err == nil {
		hash := hashHex(previous)
		intent.PreviousHash = &hash
		if err := f.keepVersion(path, previous, content, false); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	data, err := toJSON(intent, false)
	if err != nil {
		return err
	}
	file := noteIntentFile(f.root, path)
	return inOrder(
		func() error { return writeAtomic(file, data) },
		func() error { return f.step("note intent") },
		func() error { return writeState(f.root, path, state) },
		func() error { return f.step("note state") },
		func() error { return writeAtomic(target, []byte(content)) },
		func() error { return f.step("note text") },
		func() error { return removeJournal(file) },
	)
}

func (f *files) recoverNotes() error {
	files, err := os.ReadDir(filepath.Join(f.root, pendingNotes))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	done := map[string]bool{}
	for _, file := range files {
		name := strings.TrimSuffix(file.Name(), ".bak")
		if file.IsDir() || !strings.HasSuffix(name, ".json") || done[name] {
			continue
		}
		done[name] = true
		if err := f.recoverNote(filepath.Join(f.root, pendingNotes, name)); err != nil {
			return err
		}
	}
	return nil
}

func (f *files) recoverNote(file string) error {
	data, err := readValidated(file, func(data []byte) bool {
		_, err := parseNoteIntent(data, file)
		return err == nil
	})
	if err != nil || data == nil {
		return err
	}
	intent, err := parseNoteIntent(data, file)
	if err != nil {
		return err
	}
	target, err := safeJoin(f.root, intent.Path)
	if err != nil {
		return err
	}
	// Another editor may have saved after the interruption. Keep that text too.
	if current, readErr := os.ReadFile(target); readErr == nil {
		hash := hashHex(current)
		if string(current) != intent.Content && (intent.PreviousHash == nil || hash != *intent.PreviousHash) {
			copied := filepath.Join(f.root, filepath.FromSlash(conflictPath(intent.Path, string(current))))
			if existing, err := os.ReadFile(copied); err == nil && string(existing) != string(current) {
				return errors.New("recovery copy already contains different text")
			}
			if err := writeAtomic(copied, current); err != nil {
				return err
			}
			reportRecovery(copied, true)
		}
	}
	return inOrder(
		func() error { return writeState(f.root, intent.Path, intent.State) },
		func() error { return writeAtomic(target, []byte(intent.Content)) },
		func() error { reportRecovery(target, true); return removeJournal(file) },
	)
}
