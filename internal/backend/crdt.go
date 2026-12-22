package backend

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/reearth/ygo/crdt"
	"lukechampine.com/blake3"
)

// A note's history is .lownotes/crdt/<blake3(path)>.bin: u32 BE path length, the
// path, then a Yjs v1 full-state update. Same layout as crdt.rs.

const (
	maxOpenDocs = 32

	textName = "content"
	// Documents that v0.5 creates or edits hold these too. Changing the links of
	// a renamed note is not an edit of the user.
	bindingsMap   = "lownotes.reference-bindings.v1"
	operationsMap = "lownotes.reference-operations.v1"
	identityMap   = "lownotes.note-identity.v1"
)

func stateRelative(path string) string { return ".lownotes/crdt/" + hashHex([]byte(path)) + ".bin" }

func stateFile(root, path string) string {
	return filepath.Join(root, filepath.FromSlash(stateRelative(path)))
}

// splitStateFile reads the note a history file belongs to.
func splitStateFile(data []byte) (path string, state []byte, err error) {
	if len(data) < 4 {
		return "", nil, errors.New("invalid CRDT state header")
	}
	n := int(binary.BigEndian.Uint32(data[:4]))
	if n == 0 || n > 4096 || len(data) < 4+n {
		return "", nil, errors.New("invalid CRDT state path length")
	}
	path = string(data[4 : 4+n])
	if !isMarkdown(path) {
		return "", nil, errors.New("invalid CRDT state path")
	}
	return path, data[4+n:], nil
}

func encodeStateFile(path string, state []byte) []byte {
	out := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(path)+len(state)), uint32(len(path)))
	return append(append(out, path...), state...)
}

// stateOf reads the state in a history file of the given note.
func stateOf(path string, data []byte) ([]byte, error) {
	owner, state, err := splitStateFile(data)
	if err == nil && owner != path {
		err = errors.New("CRDT state belongs to another note")
	}
	return state, err
}

func validStateFile(path string) func([]byte) bool {
	return func(data []byte) bool {
		state, err := stateOf(path, data)
		if err == nil {
			_, err = docFromState(state)
		}
		return err == nil
	}
}

// readState returns nil when the note has no history yet.
func readState(root, path string) ([]byte, error) {
	data, err := readValidated(stateFile(root, path), validStateFile(path))
	if err != nil || data == nil {
		return nil, err
	}
	return stateOf(path, data)
}

func writeState(root, path string, state []byte) error {
	return writeValidated(stateFile(root, path), encodeStateFile(path, state), func(data []byte) bool {
		_, err := stateOf(path, data)
		return err == nil
	})
}

func removeState(root, path string) error {
	return removeJournal(stateFile(root, path))
}

// fingerprint is equal for documents with the same content and history, however
// each one was encoded.
func fingerprint(doc *crdt.Doc) string {
	return string(crdt.EncodeStateVectorV1(doc)) + string(crdt.EncodeStateAsUpdateV1(doc, doc.StateVector()))
}

func textOf(doc *crdt.Doc) string { return doc.GetText(textName).ToString() }

// docFromState refuses a state that depends on something it does not include.
func docFromState(state []byte) (*crdt.Doc, error) {
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		return nil, err
	}
	if pending := doc.PendingStats(); pending.Items > 0 || pending.DeleteRanges > 0 {
		return nil, errors.New("incomplete CRDT state")
	}
	return doc, nil
}

// seedState is the first history of a note that has none. Devices with the same
// file at the same path make the same one.
func seedState(path, text string) []byte {
	doc := crdt.New(crdt.WithClientID(deterministicClient([]byte(path + "\x00" + text))))
	insertText(doc, text)
	return doc.EncodeStateAsUpdate()
}

// createdState is the first history of a note created here, unlike any other.
func createdState(id, text string) []byte {
	doc := crdt.New(crdt.WithClientID(deterministicClient([]byte("created:" + id))))
	identity := doc.GetMap(identityMap)
	body := doc.GetText(textName)
	doc.Transact(func(txn *crdt.Transaction) {
		identity.Set(txn, "id", id)
		if text != "" {
			body.Insert(txn, 0, text, nil)
		}
	})
	return doc.EncodeStateAsUpdate()
}

func insertText(doc *crdt.Doc, text string) {
	if text != "" {
		body := doc.GetText(textName)
		doc.Transact(func(txn *crdt.Transaction) { body.Insert(txn, 0, text, nil) })
	}
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// replaceText applies a minimal prefix/suffix edit.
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

// maintenanceClients wrote only link maintenance, on every device the same.
func maintenanceClients(docs ...*crdt.Doc) map[crdt.ClientID]bool {
	clients := map[crdt.ClientID]bool{}
	for _, doc := range docs {
		for _, key := range doc.GetMap(bindingsMap).Keys() {
			clients[deterministicClient([]byte("bind:"+key))] = true
		}
		for _, key := range doc.GetMap(operationsMap).Keys() {
			if client, err := strconv.ParseUint(key, 10, 53); err == nil {
				clients[crdt.ClientID(client)] = true
			}
		}
	}
	return clients
}

// hasMore tells whether a has writing that b has not seen.
func hasMore(a, b crdt.StateVector, ignore map[crdt.ClientID]bool) bool {
	for client, clock := range a {
		if !ignore[client] && clock > b[client] {
			return true
		}
	}
	return false
}

// sharesHistory tells whether two documents grew from the same note: some
// device wrote in both. A note nobody wrote in yet goes with any other.
func sharesHistory(a, b *crdt.Doc) bool {
	mine, other := a.StateVector(), b.StateVector()
	for client := range mine {
		if _, both := other[client]; both {
			return true
		}
	}
	return len(mine) == 0 || len(other) == 0
}

// noteDoc loads a note's document, creating its history and folding in a change
// made to the Markdown outside the app. A missing note is an error: neither a
// delayed save of the editor nor an edit of another device recreates it.
func (f *files) noteDoc(path string) (*crdt.Doc, error) {
	doc, fresh, err := f.loadDoc(path)
	if err == nil && fresh {
		if err = writeState(f.root, path, doc.EncodeStateAsUpdate()); err != nil {
			delete(f.docs, path)
			return nil, err
		}
	}
	return doc, err
}

// loadDoc is noteDoc, except that a history made now is not on disk yet.
func (f *files) loadDoc(path string) (doc *crdt.Doc, fresh bool, err error) {
	if !isMarkdown(path) {
		return nil, false, errors.New("CRDT path must be a Markdown note")
	}
	content, err := readNoteFile(f.root, path)
	if err != nil {
		return nil, false, err
	}
	doc = f.docs[path]
	if doc == nil {
		// The ones in use come back; a vault may have thousands.
		for other := range f.docs {
			if len(f.docs) < maxOpenDocs {
				break
			}
			delete(f.docs, other)
		}
		state, err := readState(f.root, path)
		if err != nil {
			return nil, false, err
		}
		if state == nil {
			state, fresh = seedState(path, content), true
		}
		if doc, err = docFromState(state); err != nil {
			return nil, false, err
		}
		f.docs[path] = doc
	}
	if textOf(doc) == content {
		return doc, fresh, nil
	}
	if modifiedAt(filepath.Join(f.root, path)) > modifiedAt(stateFile(f.root, path)) {
		replaceText(doc, content)
		return doc, false, f.commit(path, doc)
	}
	// The history is newer than a different Markdown, as when a backup tool put
	// an old file back. Keep both.
	copied, _, err := f.keepCopy(conflictPath(path, content), content, nil)
	if err != nil {
		return nil, false, err
	}
	f.copied = true
	reportRecovery(filepath.Join(f.root, copied), true)
	return doc, false, f.commit(path, doc)
}

func modifiedAt(file string) int64 {
	if info, err := os.Stat(file); err == nil {
		return info.ModTime().UnixNano()
	}
	return 0
}

// conflictPath names the copy that keeps a losing text. Devices that resolve
// the same conflict arrive at the same name.
func conflictPath(path, content string) string {
	folder, name := splitPath(path)
	extension := filepath.Ext(name)
	stem := []rune(name[:len(name)-len(extension)])
	copied := string(stem[:min(len(stem), 170)]) + " (conflict " + hashHex([]byte(content))[:16] + ")" + extension
	if folder != "" {
		copied = folder + "/" + copied
	}
	return copied
}

// keepCopy writes a text beside a note. The name includes a hash of the text,
// so an existing copy already has it, unless it was edited.
func (f *files) keepCopy(path, content string, state []byte) (copied string, made bool, err error) {
	extension := filepath.Ext(path)
	stem := strings.TrimSuffix(path, extension)
	for number := 2; ; number++ {
		target, err := safeJoin(f.root, path)
		if err != nil {
			return "", false, err
		}
		existing, err := os.ReadFile(target)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return "", false, err
		}
		if string(existing) == content {
			return path, false, f.registerGenerated(path)
		}
		path = stem + " " + strconv.Itoa(number) + extension
	}
	if state == nil {
		state = seedState(path, content)
	}
	doc, err := docFromState(state)
	if err != nil {
		return "", false, err
	}
	return path, true, inOrder(
		func() error { return f.commit(path, doc) },
		func() error { return f.registerGenerated(path) },
	)
}

// commit makes a document the note's history and Markdown. On failure the
// cached document is dropped, as the files still have the previous version.
func (f *files) commit(path string, doc *crdt.Doc) error {
	return f.commitAs(path, doc, doc.EncodeStateAsUpdate())
}

func (f *files) commitAs(path string, doc *crdt.Doc, state []byte) error {
	content := textOf(doc)
	var err error = cmdError("errors.noteTooLarge")
	if len(content) <= maxNoteBytes {
		err = f.commitNote(path, content, state)
	}
	if err != nil {
		delete(f.docs, path)
		return err
	}
	f.docs[path] = doc
	return nil
}

func (f *files) state(path string) ([]byte, error) {
	doc, err := f.noteDoc(path)
	if err != nil {
		return nil, err
	}
	return doc.EncodeStateAsUpdate(), nil
}

// applyUpdate merges an edit; returns the full state when it added anything.
func (f *files) applyUpdate(path string, update []byte) ([]byte, bool, error) {
	doc, err := f.noteDoc(path)
	if err != nil {
		return nil, false, err
	}
	before, history := textOf(doc), fingerprint(doc)
	if err := crdt.ApplyUpdateV1(doc, update, "client"); err != nil {
		delete(f.docs, path)
		return nil, false, err
	}
	if textOf(doc) == before {
		if fingerprint(doc) == history {
			return nil, false, nil
		}
		// History grew without a visible change; keep the state durable.
		state := doc.EncodeStateAsUpdate()
		if err := writeState(f.root, path, state); err != nil {
			delete(f.docs, path)
			return nil, false, err
		}
		return state, true, nil
	}
	if err := f.commit(path, doc); err != nil {
		return nil, false, err
	}
	return doc.EncodeStateAsUpdate(), true, nil
}

func (f *files) replaceNote(path, content string) ([]byte, bool, error) {
	doc, err := f.noteDoc(path)
	if err != nil || !replaceText(doc, content) {
		return nil, false, err
	}
	if err := f.commit(path, doc); err != nil {
		return nil, false, err
	}
	return doc.EncodeStateAsUpdate(), true, nil
}

// receiveState merges the history another device has for a note, creating the
// note when it is new here. When both devices edited while apart, the note keeps
// one text and the other becomes a copy, instead of a mix of both. Devices in
// live contact are not apart: their edits only crossed on the way. conflict is
// the path of a copy made now.
func (f *files) receiveState(path string, incoming []byte, live bool) (state []byte, changed bool, conflict string, err error) {
	received, err := docFromState(incoming)
	if err != nil {
		return nil, false, "", err
	}
	var stored *crdt.Doc
	target, err := safeJoin(f.root, path)
	if err != nil {
		return nil, false, "", err
	}
	missing := !exists(target)
	if missing {
		// Whatever is left of a note deleted outside the app still counts.
		if state, err = readState(f.root, path); err == nil && state != nil {
			stored, err = docFromState(state)
		} else if err == nil {
			stored = crdt.New()
		}
	} else {
		stored, err = f.noteDoc(path)
	}
	if err != nil {
		return nil, false, "", err
	}
	// Links that follow a rename are no edit of either device.
	local, err := f.followIn(path, stored)
	if err != nil {
		return nil, false, "", err
	}
	remote, err := f.followIn(path, received)
	if err != nil {
		return nil, false, "", err
	}
	before := stored.EncodeStateAsUpdate()
	localText, remoteText := textOf(local), textOf(remote)
	mine, theirs := local.StateVector(), remote.StateVector()
	ignore := maintenanceClients(local, remote)
	apart := !(live && sharesHistory(local, remote)) && localText != remoteText && hasMore(mine, theirs, ignore) && hasMore(theirs, mine, ignore)

	merged, err := docFromState(local.EncodeStateAsUpdate()) // the cached document stays valid on failure
	if err != nil {
		return nil, false, "", err
	}
	if err := crdt.ApplyUpdateV1(merged, remote.EncodeStateAsUpdate(), nil); err != nil {
		return nil, false, "", err
	}
	if apart {
		winner, loser := localText, remoteText
		if hashHex([]byte(localText)) < hashHex([]byte(remoteText)) {
			winner, loser = remoteText, localText
		}
		name, made, err := f.keepCopy(conflictPath(path, loser), loser, nil)
		if err != nil {
			return nil, false, "", err
		}
		if made {
			conflict = name
		}
		// The other device derives the author from the bytes it received.
		if file, err := readState(f.root, path); err == nil && file != nil {
			before = file
		}
		if merged, err = resolveWith(merged, path, winner, before, incoming); err != nil {
			return nil, false, "", err
		}
	}
	if merged, err = f.followIn(path, merged); err != nil {
		return nil, false, "", err
	}
	history := fingerprint(merged)
	state = merged.EncodeStateAsUpdate()
	if history == fingerprint(received) {
		// Two libraries write one document in different ways. Keep the bytes of
		// the other device, so that both have the same file and hash.
		state = incoming
	}
	if !missing && history == fingerprint(stored) {
		return state, false, conflict, writeState(f.root, path, state)
	}
	if err := f.commitAs(path, merged, state); err != nil {
		return nil, false, conflict, err
	}
	if missing {
		err = f.registerGenerated(path)
	}
	return state, true, conflict, err
}

// resolveWith writes the winning text with an author derived from both states,
// so that two devices resolving at the same time write the same.
func resolveWith(merged *crdt.Doc, path, winner string, a, b []byte) (*crdt.Doc, error) {
	left, right := blake3.Sum256(a), blake3.Sum256(b)
	if string(left[:]) > string(right[:]) {
		left, right = right, left
	}
	seed := append(append([]byte(path), left[:]...), right[:]...)
	doc := crdt.New(crdt.WithClientID(deterministicClient(seed)))
	if err := crdt.ApplyUpdateV1(doc, merged.EncodeStateAsUpdate(), nil); err != nil {
		return nil, err
	}
	text := doc.GetText(textName)
	length := utf16Len(text.ToString())
	doc.Transact(func(txn *crdt.Transaction) {
		if length > 0 {
			text.Delete(txn, 0, length)
		}
		if winner != "" {
			text.Insert(txn, 0, winner, nil)
		}
	})
	return doc, nil
}
