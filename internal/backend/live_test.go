package backend

import (
	"encoding/base64"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
	}
	pairs := map[*App]*App{a: b, b: a}
	for app, other := range pairs {
		invite, err := p2p.DecodePairCode(other.waitPairInfo().PairCode)
		if err != nil {
			t.Fatal(err)
		}
		if err := app.SavePeer(app.network.Load().VaultID(), invite.Peer); err != nil {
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
	editor, err := docFromState(readBytes(t, a, path))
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

func TestTwoAppsShareOneVault(t *testing.T) {
	a, b := pairedApps(t)
	same := func(what string) {
		t.Helper()
		eventually(t, what, func() bool { return maps.Equal(notesOf(a), notesOf(b)) })
	}
	// Both had a note of the same name: the texts are equal, so it becomes one,
	// and one of the two identities keeps a copy.
	same("the first synchronization")
	call(t, a, "create_note", map[string]any{"path": "folder/live.md", "title": "Live"})
	eventually(t, "a new note", func() bool { return text(b, "folder/live.md") == "# Live\n\n" })
	typeIn(t, a, "folder/live.md", "from A 🙂\n")
	eventually(t, "A to B", func() bool { return strings.Contains(text(b, "folder/live.md"), "from A 🙂") })
	call(t, b, "save_note", map[string]any{"path": "folder/live.md", "content": text(b, "folder/live.md") + "from B\n"})
	eventually(t, "B to A", func() bool { return strings.Contains(text(a, "folder/live.md"), "from B") })
	for i := range 20 {
		typeIn(t, a, "folder/live.md", "a"+string(rune('a'+i))+"\n")
		typeIn(t, b, "folder/live.md", "b"+string(rune('a'+i))+"\n")
	}
	defer func() {
		if t.Failed() {
			t.Logf("A:\n%q\nB:\n%q", notesOf(a), notesOf(b))
		}
	}()
	eventually(t, "the same text", func() bool {
		one, two := text(a, "folder/live.md"), text(b, "folder/live.md")
		return one == two && strings.Count(one, "\n") == 44
	})
	for path := range notesOf(a) {
		if strings.Contains(path, "(conflict ") {
			t.Errorf("typing together made %q", path)
		}
	}

	id := roundTrip(t, call(t, b, "read_note", map[string]any{"path": "folder/live.md"}))["note_id"]
	call(t, a, "rename_item", map[string]any{"oldPath": "folder", "newPath": "moved"})
	eventually(t, "a rename", func() bool { return text(b, "moved/live.md") != "" && text(b, "folder/live.md") == "" })
	// The editor still open there keeps writing under the old name.
	state := readBytes(t, b, "moved/live.md")
	edit := func(add string) string {
		doc := must(docFromState(state))
		replaceText(doc, textOf(doc)+add)
		return base64.RawURLEncoding.EncodeToString(doc.EncodeStateAsUpdate())
	}
	call(t, b, "crdt_apply_client_update", map[string]any{"notePath": "folder/live.md", "updateBase64": edit("old name\n"), "noteId": id})
	eventually(t, "an edit under the old name", func() bool { return strings.Contains(text(a, "moved/live.md"), "old name") })

	call(t, a, "delete_item", map[string]any{"path": "moved"})
	eventually(t, "a deletion", func() bool { return text(b, "moved/live.md") == "" })
	args := map[string]any{"notePath": "moved/live.md", "updateBase64": edit("too late\n"), "noteId": id}
	if e := callErr(b, "crdt_apply_client_update", args); e != "errors.noteDeleted" {
		t.Fatalf("late edit: %q", e)
	}
	args["recoveryUpdate"] = true
	call(t, b, "crdt_apply_client_update", args)
	eventually(t, "a copy of the late edit", func() bool {
		for path, content := range notesOf(a) {
			if strings.Contains(path, "deleted conflict") && strings.Contains(content, "too late") {
				return true
			}
		}
		return false
	})
	call(t, b, "undo_last_delete", nil)
	eventually(t, "a restored note", func() bool { return text(a, "moved/live.md") != "" })
	same("the end")
}

func TestEditsMadeApartMeetAgain(t *testing.T) {
	a, b := pairedApps(t)
	eventually(t, "the first synchronization", func() bool { return maps.Equal(notesOf(a), notesOf(b)) })
	call(t, a, "create_note", map[string]any{"path": "n.md", "title": "N"})
	eventually(t, "a new note", func() bool { return text(b, "n.md") != "" })
	bind := b.bind
	b.StopNetwork()
	call(t, a, "save_note", map[string]any{"path": "n.md", "content": "of a"})
	call(t, b, "save_note", map[string]any{"path": "n.md", "content": "of b"})
	call(t, b, "create_note", map[string]any{"path": "b.md", "title": "B"})
	b.StartNetwork(bind) // finds A, which waits for a port that is gone
	eventually(t, "both texts on both", func() bool {
		one, two := notesOf(a), notesOf(b)
		texts := slices.Collect(maps.Values(one))
		return maps.Equal(one, two) && slices.Contains(texts, "of a") && slices.Contains(texts, "of b") && one["b.md"] != ""
	})
}

func notesOf(a *App) map[string]string {
	notes := map[string]string{}
	items, _ := listVaultItems(vaultRoot(a))
	for _, item := range items {
		if !item.IsDir {
			notes[item.Path] = text(a, item.Path)
		}
	}
	return notes
}

func readBytes(t *testing.T, a *App, path string) []byte {
	t.Helper()
	read := roundTrip(t, call(t, a, "read_note", map[string]any{"path": path}))
	return must(base64.RawURLEncoding.DecodeString(read["crdt_update_base64"].(string)))
}
