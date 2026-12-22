package backend

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// watched is an app with an open vault, and a look at it as WatchFiles does.
func watched(t *testing.T) (app *App, host *fakeHost, root string, look func() []string) {
	t.Helper()
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	root = t.TempDir()
	host = &fakeHost{}
	app = New(host)
	call(t, app, "create_vault", map[string]any{"pathStr": root, "name": nil})
	call(t, app, "list_notes", nil)
	var last map[string]fileLook
	look = func() []string {
		t.Helper()
		v, err := app.active()
		must0(t, err)
		host.events = nil
		last = app.lookOutside(v, last)
		return slices.Clone(host.events)
	}
	look()
	return app, host, root, look
}

func outsideWrite(t *testing.T, root, path, content string, age time.Duration) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(path))
	must0(t, os.MkdirAll(filepath.Dir(file), 0o755))
	must0(t, os.WriteFile(file, []byte(content), 0o644))
	at := time.Now().Add(-age)
	must0(t, os.Chtimes(file, at, at))
}

const changedEvent = "vault:changed null"

func TestFilesOfOtherProgramsAppear(t *testing.T) {
	_, _, root, look := watched(t)
	steps := map[string]func(){
		"added":   func() { outsideWrite(t, root, "folder/new.md", "# New", 0) },
		"changed": func() { outsideWrite(t, root, "folder/new.md", "# Newer", 0) },
		"moved": func() {
			must0(t, os.Rename(filepath.Join(root, "folder"), filepath.Join(root, "other")))
		},
		"removed": func() { must0(t, os.RemoveAll(filepath.Join(root, "other"))) },
	}
	for _, name := range []string{"added", "changed", "moved", "removed"} {
		steps[name]()
		if events := look(); len(events) != 0 {
			t.Fatalf("%s: told before it was finished: %v", name, events)
		}
		if events := look(); !slices.Equal(events, []string{changedEvent}) {
			t.Fatalf("%s: %v", name, events)
		}
		if events := look(); len(events) != 0 {
			t.Fatalf("%s: told twice: %v", name, events)
		}
	}
}

func TestWhatNobodySeesIsNotTold(t *testing.T) {
	_, _, root, look := watched(t)
	outsideWrite(t, root, ".hidden/a.md", "a", 0)
	outsideWrite(t, root, "node_modules/a.md", "a", 0)
	outsideWrite(t, root, "picture.png", "a", 0)
	for range 3 {
		if events := look(); len(events) != 0 {
			t.Fatal(events)
		}
	}
}

func TestOpenNoteFollowsAnotherProgram(t *testing.T) {
	app, _, root, look := watched(t)
	call(t, app, "create_note", map[string]any{"path": "note", "content": "# Note\n\nfirst"})
	call(t, app, "list_notes", nil)
	call(t, app, "read_note", map[string]any{"path": "note.md"})
	look()
	look()

	// What LowNotes itself writes is no news.
	call(t, app, "save_note", map[string]any{"path": "note.md", "content": "# Note\n\nfirst, second"})
	for range 3 {
		for _, event := range look() {
			t.Fatalf("own change told: %.80s", event)
		}
	}

	outsideWrite(t, root, "note.md", "# Note\n\nfirst, second, third", -2*time.Second)
	look()
	events := look()
	if len(events) != 2 || !strings.HasPrefix(events[0], "p2p:crdt-update ") || !strings.Contains(events[0], `"note_path":"note.md"`) || events[1] != changedEvent {
		t.Fatalf("%.300v", events)
	}
	read := roundTrip(t, call(t, app, "read_note", map[string]any{"path": "note.md"}))
	if read["content"] != "# Note\n\nfirst, second, third" {
		t.Fatal(read["content"])
	}
	if events := look(); len(events) != 0 {
		t.Fatalf("told twice: %.300v", events)
	}
}

func TestVaultThatIsAwayKeepsItsNotesOnScreen(t *testing.T) {
	_, _, root, look := watched(t)
	outsideWrite(t, root, "a.md", "a", 0)
	look()
	look()
	away := root + "-away"
	must0(t, os.Rename(root, away))
	for range 3 {
		if events := look(); len(events) != 0 {
			t.Fatal(events)
		}
	}
	must0(t, os.Rename(away, root))
	for range 3 {
		if events := look(); len(events) != 0 {
			t.Fatal(events)
		}
	}
}

type changeHost struct {
	fakeHost
	told chan string
}

func (h *changeHost) Emit(name string, _ any) { h.told <- name }

func TestWatchFiles(t *testing.T) {
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	host := &changeHost{told: make(chan string, 64)}
	app := New(host)
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { app.WatchFiles(ctx); close(ended) }()
	defer func() { stop(); <-ended }()
	await := func(what string) {
		t.Helper()
		select {
		case <-host.told:
		case <-time.After(20 * time.Second):
			t.Fatal("not told: " + what)
		}
		call(t, app, "list_notes", nil)
	}
	for _, name := range []string{"one", "two"} { // it follows the vault that is open
		root := filepath.Join(t.TempDir(), name)
		call(t, app, "create_vault", map[string]any{"pathStr": root, "name": nil})
		time.Sleep(3 * lookInterval) // it is waiting for a notice
		outsideWrite(t, root, "folder/a.md", "a", 0)
		await("a new note")
		must0(t, os.Rename(filepath.Join(root, "folder"), filepath.Join(root, "renamed")))
		await("a renamed folder")
		// Nothing keeps the vault in use.
		must0(t, os.Rename(root, root+"-moved"))
		must0(t, os.Rename(root+"-moved", root))
	}
}

func BenchmarkLookAtFiles(b *testing.B) {
	root := b.TempDir()
	for i := range 10_000 {
		file := filepath.Join(root, fmt.Sprintf("folder %d", i%100), fmt.Sprintf("note %d.md", i))
		_ = os.MkdirAll(filepath.Dir(file), 0o755)
		if err := os.WriteFile(file, []byte("# Note"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		if found, err := lookAtFiles(root); err != nil || len(found) != 10_100 {
			b.Fatal(len(found), err)
		}
	}
}
