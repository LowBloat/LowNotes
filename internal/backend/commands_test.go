package backend

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

type fakeHost struct{ events []string }

func (h *fakeHost) Emit(name string, data any) {
	encoded, _ := json.Marshal(data)
	h.events = append(h.events, name+" "+string(encoded))
}
func (h *fakeHost) WindowPainted(string)              {}
func (h *fakeHost) PickFolder(string) (string, error) { return "", nil }
func (h *fakeHost) OpenURL(string) error              { return nil }
func (h *fakeHost) Quit()                             {}
func (h *fakeHost) Relaunch()                         {}

func call(t *testing.T, app *App, name string, args any) any {
	t.Helper()
	raw, _ := json.Marshal(args)
	result, err := app.Invoke(name, raw)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result
}

func callErr(app *App, name string, args any) string {
	raw, _ := json.Marshal(args)
	_, err := app.Invoke(name, raw)
	if err == nil {
		return ""
	}
	return err.Error()
}

func roundTrip(t *testing.T, value any) map[string]any {
	t.Helper()
	data, _ := json.Marshal(value)
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCoreSlice(t *testing.T) {
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	vault := filepath.Join(t.TempDir(), "My Vault")
	host := &fakeHost{}
	app := New(host)

	state := roundTrip(t, call(t, app, "create_vault", map[string]any{"pathStr": vault, "name": nil}))
	if state["active_vault"].(map[string]any)["name"] != "My Vault" {
		t.Fatalf("vault name: %v", state["active_vault"])
	}
	if strings.Contains(string(mustJSON(state)), "secret_key\":\"x") {
		t.Fatal("secret leaked")
	}

	if got := call(t, app, "create_note", map[string]any{"path": "a", "title": "A"}); got != "a.md" {
		t.Fatalf("create_note: %v", got)
	}
	call(t, app, "create_folder", map[string]any{"path": "F"})
	call(t, app, "create_note", map[string]any{"path": "F/b", "title": nil})
	if e := callErr(app, "create_note", map[string]any{"path": "a.md"}); e != "errors.noteExists" {
		t.Fatalf("duplicate create: %q", e)
	}
	items := call(t, app, "list_notes", nil).([]VaultItem)
	if len(items) != 3 || !items[0].IsDir || items[1].Title != "A" || items[2].Path != "F/b.md" || items[2].Title != "New Note" {
		t.Fatalf("list: %+v", items)
	}

	// Editor flow: read state, edit on a client doc, send the incremental update.
	read := roundTrip(t, call(t, app, "read_note", map[string]any{"path": "a.md"}))
	stateBytes, _ := base64.RawURLEncoding.DecodeString(read["crdt_update_base64"].(string))
	client := crdt.New()
	if err := crdt.ApplyUpdateV1(client, stateBytes, nil); err != nil {
		t.Fatal(err)
	}
	vector := crdt.EncodeStateVectorV1(client)
	text := client.GetText("content")
	client.Transact(func(txn *crdt.Transaction) { text.Insert(txn, text.Len(), "Olá 😀 [[b]]\n", nil) })
	sv, _ := crdt.DecodeStateVectorV1(vector)
	update := crdt.EncodeStateAsUpdateV1(client, sv)
	call(t, app, "crdt_apply_client_update", map[string]any{
		"notePath": "a.md", "updateBase64": base64.RawURLEncoding.EncodeToString(update), "noteId": nil, "vaultId": nil,
	})
	onDisk, _ := os.ReadFile(filepath.Join(vault, "a.md"))
	if string(onDisk) != "# A\n\nOlá 😀 [[b]]\n" {
		t.Fatalf("markdown after update: %q", onDisk)
	}

	// Whole-text save emits the full state like the Rust command.
	call(t, app, "save_note", map[string]any{"path": "a.md", "content": "# A\n\nSee [[F/b]] 😀\n"})
	if len(host.events) != 1 || !strings.HasPrefix(host.events[0], `p2p:crdt-update {"note_path":"a.md","type":"RemoteCrdtUpdate","update":[`) {
		t.Fatalf("events: %v", host.events)
	}

	links := call(t, app, "links_get", nil).([]LinkEdge)
	if len(links) != 1 || links[0] != (LinkEdge{Source: "a.md", Target: "F/b.md", Origin: "wikilink"}) {
		t.Fatalf("links: %+v", links)
	}
	call(t, app, "links_apply", map[string]any{"operations": []LinkOperation{{Source: "F/b.md", Target: "a.md", Action: "add"}}, "origin": "manual"})
	if links = call(t, app, "links_get", nil).([]LinkEdge); len(links) != 2 {
		t.Fatalf("links after apply: %+v", links)
	}

	// Rename a folder: the note keeps its CRDT state under the new path.
	call(t, app, "read_note", map[string]any{"path": "F/b.md"}) // seeds its CRDT state
	call(t, app, "rename_item", map[string]any{"oldPath": "F", "newPath": "G"})
	if _, err := readState(vault, "G/b.md"); err != nil {
		t.Fatalf("state not moved: %v", err)
	}
	if exists(stateFile(vault, "F/b.md")) {
		t.Fatal("old state left behind")
	}
	if e := callErr(app, "rename_item", map[string]any{"oldPath": "a.md", "newPath": "G/b.md"}); e != "errors.targetExists" {
		t.Fatalf("rename onto existing: %q", e)
	}

	// Delete and undo.
	call(t, app, "delete_item", map[string]any{"path": "a.md"})
	if e := callErr(app, "read_note", map[string]any{"path": "a.md"}); e != "errors.noteNotFound" {
		t.Fatalf("read deleted: %q", e)
	}
	if e := callErr(app, "crdt_apply_client_update", map[string]any{"notePath": "a.md", "updateBase64": ""}); e != "errors.noteNotFound" {
		t.Fatalf("late update recreated a deleted note: %q", e)
	}
	restored := roundTrip(t, call(t, app, "undo_last_delete", nil))
	if restored["path"] != "a.md" || restored["is_dir"] != false || restored["has_more"] != false {
		t.Fatalf("undo: %v", restored)
	}
	if call(t, app, "undo_last_delete", nil) != nil {
		t.Fatal("nothing left to undo")
	}

	// Preferences persist into settings.json; secrets never reach the interface.
	call(t, app, "save_theme", map[string]any{"theme": "dark"})
	call(t, app, "save_ai_settings", map[string]any{"settings": AiSettings{ActiveProviderID: "openai", Providers: []AiProviderConfig{{ID: "openai", APIKey: "sk-secret"}}}})
	saved, _ := os.ReadFile(settingsFile())
	if !strings.Contains(string(saved), `"theme": "dark"`) || strings.Contains(string(saved), "sk-secret") {
		t.Fatalf("settings: %s", saved)
	}

	// Path safety and stubs.
	if e := callErr(app, "read_note", map[string]any{"path": "../x.md"}); e != "errors.pathEscape" {
		t.Fatalf("escape: %q", e)
	}
	if e := callErr(app, "read_note", map[string]any{"path": ".git/x.md"}); e != "errors.hiddenPath" {
		t.Fatalf("hidden: %q", e)
	}
	if e := callErr(app, "network_sync_now", nil); e != "errors.p2pNotStarted" {
		t.Fatalf("p2p stub: %q", e)
	}
	if e := callErr(app, "ai_chat_query", nil); e != "not ported" {
		t.Fatalf("ai stub: %q", e)
	}

	// A fresh process reads the same settings back.
	again := roundTrip(t, call(t, New(host), "get_app_state", nil))
	if again["settings"].(map[string]any)["theme"] != "dark" || len(again["items"].([]any)) != 3 {
		t.Fatalf("reload: %v", again)
	}
}

// External edits to the Markdown become a CRDT replacement on the next read.
func TestExternalEdit(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "n.md"), []byte("one"), 0o644)
	m := newCrdtManager()
	if _, err := m.state(root, "n.md"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "n.md"), []byte("one two"), 0o644)
	state, err := m.state(root, "n.md")
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := docFromState(state)
	if textOf(doc) != "one two" {
		t.Fatalf("got %q", textOf(doc))
	}
	saved, _ := readState(root, "n.md")
	if fromDisk, _ := docFromState(saved); textOf(fromDisk) != "one two" {
		t.Fatal("state file not updated")
	}
}

func TestWikilinkTokens(t *testing.T) {
	got := wikilinkTokens("[[A]] `[[B]]` ![[img.png]]\n```\n[[C]]\n```\n[[D|label]] [[E#h]]")
	want := []string{"A", "D|label", "E#h"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v", got)
	}
}

func mustJSON(v any) []byte { data, _ := json.Marshal(v); return data }
