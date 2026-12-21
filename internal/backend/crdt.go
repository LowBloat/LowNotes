package backend

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf16"

	"github.com/reearth/ygo/crdt"
	"lukechampine.com/blake3"
)

// Same layout as CrdtManager in crdt.rs: .lownotes/crdt/<blake3(path)>.bin
// holding u32 BE path length, the path, then a Yjs v1 full-state update.

const textName = "content"

type crdtManager struct {
	mu   sync.Mutex
	docs map[string]*crdt.Doc // keyed by absolute note path
}

func newCrdtManager() *crdtManager { return &crdtManager{docs: map[string]*crdt.Doc{}} }

func stateRelative(path string) string {
	sum := blake3.Sum256([]byte(path))
	return ".lownotes/crdt/" + hex.EncodeToString(sum[:]) + ".bin"
}

func stateFile(root, path string) string {
	return filepath.Join(root, filepath.FromSlash(stateRelative(path)))
}

func readState(root, path string) ([]byte, error) {
	data, err := os.ReadFile(stateFile(root, path))
	if err != nil {
		return nil, err
	}
	return decodeStateFile(path, data)
}

func decodeStateFile(path string, data []byte) ([]byte, error) {
	if len(data) < 4 {
		return nil, cmdError("invalid CRDT state header")
	}
	n := int(binary.BigEndian.Uint32(data[:4]))
	if n == 0 || n > 4096 || len(data) < 4+n {
		return nil, cmdError("invalid CRDT state path length")
	}
	if string(data[4:4+n]) != path {
		return nil, cmdError("CRDT state belongs to another note")
	}
	return data[4+n:], nil
}

func encodeStateFile(path string, update []byte) []byte {
	buf := make([]byte, 4, 4+len(path)+len(update))
	binary.BigEndian.PutUint32(buf, uint32(len(path)))
	buf = append(buf, path...)
	return append(buf, update...)
}

func writeState(root, path string, update []byte) error {
	return writeAtomic(stateFile(root, path), encodeStateFile(path, update))
}

func textOf(doc *crdt.Doc) string { return doc.GetText(textName).ToString() }

// seedClientID matches load_doc: matching Markdown files share initial IDs.
func seedClientID(path, text string) crdt.ClientID {
	h := blake3.New(32, nil)
	h.Write([]byte(path))
	h.Write([]byte{0})
	h.Write([]byte(text))
	sum := h.Sum(nil)
	return crdt.ClientID(binary.LittleEndian.Uint64(sum[:8]) & ((1 << 53) - 1))
}

func docFromState(state []byte) (*crdt.Doc, error) {
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		return nil, err
	}
	return doc, nil
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// replaceText applies a minimal prefix/suffix edit, like CrdtManager::replace_text.
func replaceText(doc *crdt.Doc, content string) bool {
	text := doc.GetText(textName)
	before := text.ToString()
	if before == content {
		return false
	}
	a, b := []rune(before), []rune(content)
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	start := utf16Len(string(a[:prefix]))
	removed := utf16Len(string(a[prefix : len(a)-suffix]))
	inserted := string(b[prefix : len(b)-suffix])
	doc.Transact(func(txn *crdt.Transaction) {
		if removed > 0 {
			text.Delete(txn, start, removed)
		}
		if inserted != "" {
			text.Insert(txn, start, inserted, nil)
		}
	})
	return true
}

// ensureDoc loads (or seeds) a note's document and folds in a Markdown change
// made outside the app. Callers hold m.mu.
func (m *crdtManager) ensureDoc(root, path string) (*crdt.Doc, error) {
	if !isMarkdown(path) {
		return nil, cmdError("CRDT path must be a Markdown note")
	}
	target, err := safeJoin(root, path)
	if err != nil {
		return nil, err
	}
	// Nothing recreates a note deleted meanwhile: not a delayed save of the
	// editor, nor an edit of another device.
	content, err := readNoteFile(root, path)
	if err != nil {
		return nil, err
	}
	doc := m.docs[target]
	if doc == nil {
		if state, stateErr := readState(root, path); stateErr == nil {
			if doc, err = docFromState(state); err != nil {
				return nil, err
			}
		} else {
			seeded := crdt.New(crdt.WithClientID(seedClientID(path, content)))
			if content != "" {
				text := seeded.GetText(textName)
				seeded.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, content, nil) })
			}
			state := seeded.EncodeStateAsUpdate()
			if err := writeState(root, path, state); err != nil {
				return nil, err
			}
			// Only the seed uses the stable client ID.
			if doc, err = docFromState(state); err != nil {
				return nil, err
			}
		}
		m.docs[target] = doc
	}
	if textOf(doc) != content {
		// An external editor changed the Markdown: record it as a replacement.
		replaceText(doc, content)
		if err := writeState(root, path, doc.EncodeStateAsUpdate()); err != nil {
			delete(m.docs, target)
			return nil, err
		}
	}
	return doc, nil
}

// persist writes the Markdown and then the state, after a change.
func persist(root, path string, doc *crdt.Doc) error {
	target, err := safeJoin(root, path)
	if err != nil {
		return err
	}
	if err := writeAtomic(target, []byte(textOf(doc))); err != nil {
		return err
	}
	return writeState(root, path, doc.EncodeStateAsUpdate())
}

func (m *crdtManager) state(root, path string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	doc, err := m.ensureDoc(root, path)
	if err != nil {
		return nil, err
	}
	return doc.EncodeStateAsUpdate(), nil
}

// applyUpdate merges an update; returns the full state when it added anything.
func (m *crdtManager) applyUpdate(root, path string, update []byte) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	doc, err := m.ensureDoc(root, path)
	if err != nil {
		return nil, false, err
	}
	before := textOf(doc)
	beforeVector := string(crdt.EncodeStateVectorV1(doc))
	if err := crdt.ApplyUpdateV1(doc, update, "client"); err != nil {
		target, _ := safeJoin(root, path)
		delete(m.docs, target)
		return nil, false, err
	}
	if textOf(doc) == before {
		if string(crdt.EncodeStateVectorV1(doc)) == beforeVector {
			return nil, false, nil
		}
		// History grew without a visible change; keep the state durable.
		state := doc.EncodeStateAsUpdate()
		return state, true, writeState(root, path, state)
	}
	if len(textOf(doc)) > maxNoteBytes {
		target, _ := safeJoin(root, path)
		delete(m.docs, target) // the files still have the previous version
		return nil, false, cmdError("errors.noteTooLarge")
	}
	if err := persist(root, path, doc); err != nil {
		target, _ := safeJoin(root, path)
		delete(m.docs, target)
		return nil, false, err
	}
	return doc.EncodeStateAsUpdate(), true, nil
}

func (m *crdtManager) replaceNote(root, path, content string) ([]byte, bool, error) {
	if len(content) > maxNoteBytes {
		return nil, false, cmdError("errors.noteTooLarge")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	doc, err := m.ensureDoc(root, path)
	if err != nil {
		return nil, false, err
	}
	if !replaceText(doc, content) {
		return nil, false, nil
	}
	if err := persist(root, path, doc); err != nil {
		target, _ := safeJoin(root, path)
		delete(m.docs, target)
		return nil, false, err
	}
	return doc.EncodeStateAsUpdate(), true, nil
}

// forget drops cached documents at or under a vault path.
func (m *crdtManager) forget(root, path string) {
	_ = m.exclusive(root, path, func() error { return nil })
}

// exclusive forgets a path and moves or removes it while no edit, local or from
// another device, can write there.
func (m *crdtManager) exclusive(root, path string, change func() error) error {
	target, err := safeJoin(root, path)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key := range m.docs {
		if key == target || strings.HasPrefix(key, target+string(filepath.Separator)) {
			delete(m.docs, key)
		}
	}
	return change()
}

// moveStates re-keys the state files of notes moved from oldPath to newPath.
func moveStates(root, oldPath, newPath string) {
	for _, moved := range markdownUnder(root, newPath) {
		previous := oldPath + strings.TrimPrefix(moved, newPath)
		if state, err := readState(root, previous); err == nil {
			if writeState(root, moved, state) == nil {
				_ = retry(func() error { return os.Remove(stateFile(root, previous)) })
			}
		}
	}
}
