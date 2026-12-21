package backend

import (
	"encoding/base64"
	"encoding/json"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"lownotes/internal/p2p"
)

// pairedApps have a vault each, both holding shared.md with the same text.
func pairedApps(t *testing.T) (a, b *App) {
	t.Helper()
	a, _, _ = onlineApp(t)
	b, _, _ = onlineApp(t)
	for _, app := range []*App{a, b} {
		call(t, app, "create_note", map[string]any{"path": "shared.md", "title": "Shared"})
		app.crdt.forget(vaultRoot(app), "shared.md")
	}
	pairs := map[*App]*App{a: b, b: a}
	for app, other := range pairs {
		invite, err := p2p.DecodePairCode(other.waitPairInfo().PairCode)
		if err != nil {
			t.Fatal(err)
		}
		app.network.Load().SetPeers([]PeerConfig{invite.Peer})
	}
	return a, b
}

func vaultRoot(a *App) string { root, _ := a.activeRoot(); return root }

func text(a *App, path string) string {
	data, _ := os.ReadFile(filepath.Join(vaultRoot(a), path))
	return string(data)
}

// typeIn edits like the editor: its own document, then an incremental update.
func typeIn(t *testing.T, a *App, path, insert string) {
	t.Helper()
	state, err := a.crdt.state(vaultRoot(a), path)
	if err != nil {
		t.Fatal(err)
	}
	editor, err := docFromState(state)
	if err != nil {
		t.Fatal(err)
	}
	vector := editor.StateVector()
	body := editor.GetText(textName)
	end := utf16Len(body.ToString())
	editor.Transact(func(txn *crdt.Transaction) { body.Insert(txn, end, insert, nil) })
	update := crdt.EncodeStateAsUpdateV1(editor, vector)
	call(t, a, "crdt_apply_client_update", map[string]any{
		"notePath": path, "updateBase64": base64.RawURLEncoding.EncodeToString(update),
	})
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timeout: " + what)
		}
	}
}

func TestTwoAppsEditOneNote(t *testing.T) {
	a, b := pairedApps(t)
	typeIn(t, a, "shared.md", "from A 🙂\n")
	eventually(t, "A to B", func() bool { return strings.Contains(text(b, "shared.md"), "from A 🙂") })
	call(t, b, "save_note", map[string]any{"path": "shared.md", "content": text(b, "shared.md") + "from B\n"})
	eventually(t, "B to A", func() bool { return strings.Contains(text(a, "shared.md"), "from B") })
	for i := range 20 {
		typeIn(t, a, "shared.md", "a"+string(rune('a'+i))+"\n")
		typeIn(t, b, "shared.md", "b"+string(rune('a'+i))+"\n")
	}
	eventually(t, "the same text", func() bool {
		one, two := text(a, "shared.md"), text(b, "shared.md")
		return one == two && strings.Count(one, "\n") == 44
	})

	// Same name, different notes: neither side may receive the other text.
	for app, content := range map[*App]string{a: "one", b: "two"} {
		call(t, app, "create_note", map[string]any{"path": "other.md", "title": content})
	}
	typeIn(t, a, "other.md", "more")
	typeIn(t, b, "other.md", "more")
	// A note deleted there stays deleted.
	call(t, b, "delete_item", map[string]any{"path": "shared.md"})
	typeIn(t, a, "shared.md", "late\n")
	time.Sleep(500 * time.Millisecond)
	if one, two := text(a, "other.md"), text(b, "other.md"); one != "# one\n\nmore" || two != "# two\n\nmore" {
		t.Fatalf("unrelated notes merged: %q %q", one, two)
	}
	if exists(filepath.Join(vaultRoot(b), "shared.md")) {
		t.Fatal("a deleted note came back")
	}
}

func TestLiveNotesRefuseBadInput(t *testing.T) {
	a, _, _ := onlineApp(t)
	root := vaultRoot(a)
	call(t, a, "create_note", map[string]any{"path": "Folder/Note.md", "title": "Note"})
	notes := &liveNotes{app: a, root: root}
	good, err := notes.State("Folder/Note.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := text(a, "Folder/Note.md")
	for _, path := range []string{
		"", ".", "..", "../x.md", "folder/note.md", "Folder\\Note.md", "Folder//Note.md", "./Folder/Note.md",
		"/Folder/Note.md", "Folder/Note.md/", "Folder/../Folder/Note.md", "file.txt", "missing.md", "Folder",
		".lownotes/trash/1/x.md", "C:/x.md", "Folder/Note.md:stream.md", "Folder/Note.md ",
	} {
		if err := notes.Merge(path, good); err == nil {
			t.Errorf("merged into %q", path)
		}
		if _, _, err := notes.StateFile(path); err == nil {
			t.Errorf("read %q", path)
		}
	}

	// Damaged updates fail without a crash and leave a readable note.
	editor, _ := docFromState(good)
	body := editor.GetText(textName)
	editor.Transact(func(txn *crdt.Transaction) { body.Insert(txn, 0, "título 🙂 ", nil) })
	valid := editor.EncodeStateAsUpdate()
	random := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		damaged := append([]byte{}, valid...)
		for range 1 + random.IntN(4) {
			damaged[random.IntN(len(damaged))] = byte(random.IntN(256))
		}
		_, _ = sharesHistory(good, damaged[:1+random.IntN(len(damaged))])
		_, _ = sharesHistory(good, damaged)
	}
	for i := range len(valid) {
		_ = notes.Merge("Folder/Note.md", valid[:i])
	}
	if text(a, "Folder/Note.md") != before {
		t.Fatal("a truncated update changed the note")
	}
	if err := notes.Merge("Folder/Note.md", valid); err != nil || text(a, "Folder/Note.md") != "título 🙂 "+before {
		t.Fatalf("a valid update after the damaged ones: %v", err)
	}

	huge := crdt.New()
	content := huge.GetText(textName)
	_ = crdt.ApplyUpdateV1(huge, valid, nil)
	huge.Transact(func(txn *crdt.Transaction) { content.Insert(txn, 0, strings.Repeat("x", maxNoteBytes), nil) })
	if err := notes.Merge("Folder/Note.md", huge.EncodeStateAsUpdate()); err == nil {
		t.Fatal("accepted a note over the size limit")
	}
	if text(a, "Folder/Note.md") != "título 🙂 "+before {
		t.Fatal("the oversized update changed the note")
	}
}

func TestStateFilesMatchTheirHashes(t *testing.T) {
	a, _, _ := onlineApp(t)
	call(t, a, "create_note", map[string]any{"path": "n.md", "title": "N"})
	notes := &liveNotes{app: a, root: vaultRoot(a)}
	name, file, err := notes.StateFile("n.md")
	if err != nil {
		t.Fatal(err)
	}
	if got := notes.StateHashes()["n.md"]; got.Name != name || len(got.Hash) != 64 {
		t.Fatalf("%+v", got)
	}
	if shared, err := notes.SharesHistory("n.md", file); err != nil || !shared {
		t.Fatal(shared, err)
	}
	if _, err := notes.SharesHistory("n.md", encodeStateFile("m.md", file)); err == nil {
		t.Fatal("accepted the history of another note")
	}
	raw, _ := json.Marshal(p2p.Numbers{1, 2})
	if string(raw) != "[1,2]" {
		t.Fatal(string(raw))
	}
}
