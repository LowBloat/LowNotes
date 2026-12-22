package backend

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"lownotes/internal/p2p"
)

// replica is a vault without an app around it.
type replica struct {
	live bool // in contact with the others, as its link would know
	*syncedVault
	t *testing.T
}

func newReplica(t *testing.T, name string) *replica {
	app := &App{host: &fakeHost{}}
	return &replica{syncedVault: &syncedVault{app: app, vault: newOpenVault(t.TempDir()), device: name}, t: t}
}

func (r *replica) root() string { return r.vault.files.root }

// restart forgets everything that is not on disk.
func (r *replica) restart() { r.vault = newOpenVault(r.root()) }

func (r *replica) do(change func(f *files) error) {
	r.t.Helper()
	if err := r.vault.do(change); err != nil {
		r.t.Fatalf("%s: %v", r.device, err)
	}
}
func (r *replica) create(path, text string) {
	r.t.Helper()
	r.do(func(f *files) error { return f.createItem(path, &text, r.device) })
}
func (r *replica) rename(from, to string) {
	r.t.Helper()
	r.do(func(f *files) error { return f.renameItem(from, to, r.device) })
}
func (r *replica) delete(path string) {
	r.t.Helper()
	r.do(func(f *files) error { return f.deleteItem(path, r.device) })
}
func (r *replica) edit(path, text string) {
	r.t.Helper()
	r.do(func(f *files) error { _, _, err := f.replaceNote(path, text); return err })
}
func (r *replica) restore() (item *restoredItem) {
	r.t.Helper()
	r.do(func(f *files) (err error) { item, err = f.restoreLatest(r.device); return err })
	return item
}
func (r *replica) manifest() p2p.Manifest {
	list, _, err := r.Manifest()
	return must(list, err)
}
func (r *replica) write(path, text string) {
	r.t.Helper()
	target := filepath.Join(r.root(), path)
	_ = os.MkdirAll(filepath.Dir(target), 0o755)
	if err := os.WriteFile(target, []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
	// Linux gives the files of the same few milliseconds one time.
	now := time.Now()
	must0(r.t, os.Chtimes(target, now, now))
}

// tree has every file and folder of the vault; folders end in "/".
func (r *replica) tree() map[string]string {
	r.t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(r.root(), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == r.root() {
			return err
		}
		if entry.Name() == ".lownotes" {
			return filepath.SkipDir
		}
		name, _ := filepath.Rel(r.root(), path)
		name = filepath.ToSlash(name)
		if entry.IsDir() {
			tree[name+"/"] = ""
			return nil
		}
		data, err := os.ReadFile(path)
		tree[name] = string(data)
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return tree
}

// shared is the part of the tree that devices synchronize.
func (r *replica) shared() map[string]string {
	tree := r.tree()
	maps.DeleteFunc(tree, func(path, _ string) bool { return !strings.HasSuffix(path, "/") && !strings.HasSuffix(path, ".md") })
	return tree
}

func (r *replica) expect(want map[string]string) {
	r.t.Helper()
	if got := r.tree(); !maps.Equal(got, want) {
		r.t.Fatalf("%s has %q\ninstead of %q", r.device, got, want)
	}
}

// synchronize does what a session does, a being the device that dialed.
func synchronize(a, b *replica) (changed int) {
	a.t.Helper()
	fail := func(err error) {
		if err != nil {
			a.t.Helper()
			a.t.Fatalf("%s with %s: %v", a.device, b.device, err)
		}
	}
	catalog, err := a.Catalog()
	fail(err)
	for range 2 {
		theirs, moved, err := b.MergeCatalog(catalog)
		fail(err)
		changed += moved
		catalog, moved, err = a.MergeCatalog(theirs)
		fail(err)
		changed += moved
	}
	listA, madeA, err := a.Manifest()
	fail(err)
	listB, madeB, err := b.Manifest()
	fail(err)
	if madeA || madeB {
		changed++
	}
	give := func(from, to *replica, path string) {
		id, data, err := from.Read(path)
		fail(err)
		did, _, err := to.Write(id, path, data, to.live)
		if errors.Is(err, p2p.ErrNeedsSync) {
			did, err = true, nil // made here meanwhile: the next time
		}
		fail(err)
		if did {
			changed++
		}
	}
	for path, meta := range listB {
		if strings.HasPrefix(path, ".lownotes/") && listA[path].Hash != meta.Hash {
			give(b, a, path)
		}
	}
	for path, meta := range listA {
		if strings.HasPrefix(path, ".lownotes/") && listB[path].Hash != meta.Hash {
			give(a, b, path)
		}
	}
	return changed
}

// settle synchronizes everyone until nothing changes.
func settle(t *testing.T, replicas ...*replica) {
	t.Helper()
	for range 12 {
		changed := 0
		for i, a := range replicas {
			for _, b := range replicas[i+1:] {
				changed += synchronize(a, b)
			}
		}
		if changed == 0 {
			for _, other := range replicas[1:] {
				if one, two := replicas[0].shared(), other.shared(); !maps.Equal(one, two) {
					t.Fatalf("%s has %q\nand %s %q", replicas[0].device, one, other.device, two)
				}
			}
			return
		}
	}
	t.Fatal("the devices never settle")
}

func TestStructureTravelsBetweenDevices(t *testing.T) {
	t.Parallel()
	a, b := newReplica(t, "a"), newReplica(t, "b")
	a.create("folder/sub/note.md", "text")
	a.do(func(f *files) error { return f.createItem("empty/nested", nil, "a") })
	a.write("folder/sub/asset.bin", "\x00\x01\xff")
	settle(t, a, b)
	b.write("folder/sub/asset.bin", "\x00\x01\xff") // not synchronized, and never lost
	want := map[string]string{"folder/": "", "folder/sub/": "", "folder/sub/note.md": "text", "folder/sub/asset.bin": "\x00\x01\xff", "empty/": "", "empty/nested/": ""}
	b.expect(want)

	// The names swap, a folder moves, and a note changes only its case.
	b.create("one.md", "1")
	b.create("two.md", "2")
	settle(t, a, b)
	a.rename("one.md", "x.md")
	a.rename("two.md", "one.md")
	a.rename("x.md", "two.md")
	a.rename("folder", "empty/Moved")
	b.edit("folder/sub/note.md", "text of b")
	settle(t, a, b)
	want = map[string]string{"empty/": "", "empty/nested/": "", "empty/Moved/": "", "empty/Moved/sub/": "", "empty/Moved/sub/note.md": "text of b",
		"empty/Moved/sub/asset.bin": "\x00\x01\xff", "one.md": "2", "two.md": "1"}
	b.expect(want)
	b.rename("one.md", "ONE.md")
	settle(t, a, b)
	if tree := a.tree(); tree["ONE.md"] != "2" || tree["one.md"] != "" {
		t.Fatalf("%q", tree)
	}

	// Deleting there brings nothing back here, and restoring here undoes it there.
	a.delete("empty")
	settle(t, a, b)
	b.expect(map[string]string{"ONE.md": "2", "two.md": "1"})
	b.restart()
	if item := b.restore(); item == nil || item.Path != "empty" || !item.IsDir || item.HasMore {
		t.Fatalf("%+v", item)
	}
	settle(t, a, b)
	delete(want, "one.md")
	want["ONE.md"] = "2"
	a.expect(want)
	if a.restore() != nil {
		t.Fatal("there was nothing left to restore")
	}
}

func TestUnseenEditsOutliveADeletion(t *testing.T) {
	t.Parallel()
	a, b := newReplica(t, "a"), newReplica(t, "b")
	a.create("folder/note.md", "baseline\n")
	a.create("folder/same.md", "same")
	settle(t, a, b)
	b.edit("folder/note.md", "baseline\noffline edit\n")
	b.create("folder/new.md", "made offline")
	a.delete("folder")
	settle(t, a, b)
	tree := b.tree()
	var copies []string
	for path, text := range tree {
		if !strings.Contains(path, " (deleted conflict ") {
			t.Fatalf("%q came back", path)
		}
		copies = append(copies, text)
	}
	slices.Sort(copies)
	if !slices.Equal(copies, []string{"baseline\noffline edit\n", "made offline"}) {
		t.Fatalf("%q", tree)
	}
	// The restored note has the edit and its history.
	b.restore()
	settle(t, a, b)
	if got := a.tree()["folder/note.md"]; got != "baseline\noffline edit\n" {
		t.Fatalf("%q", got)
	}

	// An edit that arrives late, for the deleted note, becomes a copy too; a new
	// note with the old name is left alone.
	var id string
	var state []byte
	b.do(func(f *files) (err error) {
		id = findPath(must(f.entries()), "folder/same.md").id
		state, err = f.state("folder/same.md")
		return err
	})
	a.delete("folder/same.md")
	a.create("folder/same.md", "another note")
	editor := must(docFromState(state))
	replaceText(editor, "same, edited")
	if err := a.Merge(id, "folder/same.md", editor.EncodeStateAsUpdate()); err != nil {
		t.Fatal(err)
	}
	tree = a.tree()
	if tree["folder/same.md"] != "another note" || !slices.Contains(slices.Collect(maps.Values(tree)), "same, edited") {
		t.Fatalf("%q", tree)
	}
}

func TestRestoreFindsAFreeName(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("a.md", "original")
	a.create("b.md", "other")
	a.delete("b.md")
	a.delete("a.md")
	a.create("a.md", "replacement")
	item := a.restore()
	if item == nil || item.Path == "a.md" || !item.HasMore {
		t.Fatalf("%+v", item)
	}
	a.expect(map[string]string{"a.md": "replacement", item.Path: "original"})

	// A damaged history restores nothing and leaves the trash as it is.
	histories := must(filepath.Glob(filepath.Join(a.root(), trashFolder, "*", "states", "*")))
	for _, file := range histories {
		if err := os.WriteFile(file, []byte("damaged"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.vault.do(func(f *files) error { _, err := f.restoreLatest("a"); return err }); err == nil {
		t.Fatal("restored without a history")
	}
	if tree := a.tree(); tree["b.md"] != "" {
		t.Fatalf("%q", tree)
	}
	if kept := must(filepath.Glob(filepath.Join(a.root(), trashFolder, "*", "items", "*"))); len(kept) == 0 {
		t.Fatal("the original is gone")
	}
}

func TestStructuralErrors(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("folder/a.md", "a")
	a.create("b.md", "b")
	a.write("picture.png", "x")
	before := a.tree()
	text := "new"
	for want, change := range map[string]func(f *files) error{
		"errors.targetExists":        func(f *files) error { return f.renameItem("b.md", "folder/a.md", "a") },
		"errors.sourceNotFound":      func(f *files) error { return f.renameItem("no.md", "yes.md", "a") },
		"errors.pathEscape":          func(f *files) error { return f.renameItem("folder", "folder/inside", "a") },
		"errors.pathEscape ":         func(f *files) error { return f.renameItem("b.md", "../b.md", "a") },
		"errors.pathEscape  ":        func(f *files) error { return f.createItem(".lownotes/x.md", &text, "a") },
		"errors.undoUnsupportedItem": func(f *files) error { return f.renameItem("picture.png", "p.png", "a") },
		"errors.noteExists":          func(f *files) error { return f.createItem("b.md", &text, "a") },
		"errors.targetExists ":       func(f *files) error { return f.createItem("B.md/c.md", &text, "a") },
		"errors.sourceNotFound ":     func(f *files) error { return f.deleteItem("no.md", "a") },
	} {
		err := a.vault.do(change)
		if err == nil {
			t.Errorf("no error instead of %s", want)
		} else if got := wrap(err).Error(); got != strings.TrimSpace(want) {
			t.Errorf("%s instead of %s", got, want)
		}
	}
	a.expect(before)
}

var errCrash = errors.New("crash")

// crashAt stops the vault at its n-th step and says whether it got there.
func (r *replica) crashAt(n int, change func(f *files) error) bool {
	r.t.Helper()
	crashed := false
	r.vault.files.interrupt = func(string) error {
		if n--; n < 0 {
			crashed = true
			return errCrash
		}
		return nil
	}
	err := r.vault.do(change)
	r.vault.files.interrupt = nil
	if err != nil && !crashed {
		r.t.Fatal(err)
	}
	r.restart()
	return crashed
}

func TestEveryInterruptedChangeCompletes(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) *replica {
		r := newReplica(t, "a")
		r.create("a.md", "A")
		r.create("folder/b.md", "B")
		r.write("folder/asset.bin", "x")
		r.create("gone.md", "G")
		r.delete("gone.md")
		return r
	}
	original := map[string]string{"a.md": "A", "folder/": "", "folder/b.md": "B", "folder/asset.bin": "x"}
	text := "C"
	for name, test := range map[string]struct {
		change func(f *files) error
		done   map[string]string
	}{
		"rename": {func(f *files) error { return f.renameItem("folder", "moved/deep", "a") },
			map[string]string{"a.md": "A", "moved/": "", "moved/deep/": "", "moved/deep/b.md": "B", "moved/deep/asset.bin": "x"}},
		"delete": {func(f *files) error { return f.deleteItem("folder", "a") }, map[string]string{"a.md": "A"}},
		"restore": {func(f *files) error { _, err := f.restoreLatest("a"); return err },
			map[string]string{"a.md": "A", "folder/": "", "folder/b.md": "B", "folder/asset.bin": "x", "gone.md": "G"}},
		"create": {func(f *files) error { return f.createItem("folder/c.md", &text, "a") },
			map[string]string{"a.md": "A", "folder/": "", "folder/b.md": "B", "folder/asset.bin": "x", "folder/c.md": "C"}},
		"save": {func(f *files) error { _, _, err := f.replaceNote("a.md", "A2"); return err },
			map[string]string{"a.md": "A2", "folder/": "", "folder/b.md": "B", "folder/asset.bin": "x"}},
		"swap": {func(f *files) error {
			remote := must(f.catalog()).clone()
			entries := must(remote.resolve())
			one, two := findPath(entries, "a.md"), findPath(entries, "folder/b.md")
			move(remote, "b", one.id, &two.location)
			move(remote, "b", two.id, &one.location)
			_, err := f.receiveCatalog(remote, "a")
			return err
		}, map[string]string{"a.md": "B", "folder/": "", "folder/b.md": "A", "folder/asset.bin": "x"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			steps := 0
			for ; ; steps++ {
				r := setup(t)
				crashed := r.crashAt(steps, test.change)
				r.do(func(*files) error { return nil })
				tree := r.tree()
				if !maps.Equal(tree, test.done) && (!crashed || !maps.Equal(tree, original)) {
					t.Fatalf("stopped at step %d: %q", steps, tree)
				}
				// It works on: the histories fit the notes, and nothing is pending.
				for path, text := range tree {
					if strings.HasSuffix(path, ".md") {
						r.edit(path, text+"!")
					}
				}
				for _, pending := range []string{pendingStructure, pendingNotes} {
					if hasFiles(filepath.Join(r.root(), pending)) {
						t.Fatalf("stopped at step %d: %s is not empty", steps, pending)
					}
				}
				other := newReplica(t, "b")
				synchronize(r, other)
				synchronize(other, r)
				for path, text := range r.tree() {
					if strings.HasSuffix(path, ".md") && other.tree()[path] != text {
						t.Fatalf("stopped at step %d: %q did not arrive: %q", steps, path, other.tree())
					}
				}
				if !crashed {
					break
				}
			}
			if steps < 3 {
				t.Fatalf("only %d steps", steps)
			}
		})
	}
}

func TestAnotherProgramEditsDuringARecovery(t *testing.T) {
	t.Parallel()
	r := newReplica(t, "a")
	r.create("a.md", "before")
	r.crashAt(1, func(f *files) error { _, _, err := f.replaceNote("a.md", "saved"); return err }) // after the version and the intent
	r.write("a.md", "external")
	r.do(func(*files) error { return nil })
	r.expect(map[string]string{"a.md": "saved", conflictPath("a.md", "external"): "external"})

	// A file made again while the original was on its way to the trash.
	r = newReplica(t, "a")
	r.create("a.md", "original")
	for step := range 20 {
		if !r.crashAt(step, func(f *files) error { return f.deleteItem("a.md", "a") }) {
			t.Fatal("never moved away")
		}
		if !exists(filepath.Join(r.root(), "a.md")) {
			break
		}
		r.do(func(*files) error { return nil })
		if !exists(filepath.Join(r.root(), "a.md")) {
			r.restore()
		}
	}
	r.write("a.md", "external")
	r.do(func(*files) error { return nil })
	tree := r.tree()
	for path, text := range tree {
		if len(tree) != 1 || text != "external" || !strings.Contains(path, "recreated conflict") {
			t.Fatalf("%q", tree)
		}
	}
	if item := r.restore(); item == nil || r.tree()["a.md"] != "original" {
		t.Fatal("the deleted note is gone")
	}
}

func TestOfflineEditsOfOneNoteBecomeTwoNotes(t *testing.T) {
	t.Parallel()
	a, b, c := newReplica(t, "a"), newReplica(t, "b"), newReplica(t, "c")
	a.create("n.md", "base\n")
	settle(t, a, b, c)
	a.edit("n.md", "base\nfrom a\n")
	b.edit("n.md", "base\nfrom b\n")
	settle(t, a, b, c)
	tree := c.tree()
	texts := slices.Sorted(maps.Values(tree))
	if len(tree) != 2 || tree["n.md"] == "" || !slices.Equal(texts, []string{"base\nfrom a\n", "base\nfrom b\n"}) {
		t.Fatalf("%q", tree)
	}
	// Two vaults that had different notes with one name before they were paired.
	d, e := newReplica(t, "d"), newReplica(t, "e")
	d.write("x.md", "one")
	e.write("x.md", "two")
	settle(t, d, e)
	if texts := slices.Sorted(maps.Values(d.tree())); !slices.Equal(texts, []string{"one", "two"}) {
		t.Fatalf("%q", d.tree())
	}
}

func TestAHistoryIsKeptAsReceived(t *testing.T) {
	t.Parallel()
	a, b := newReplica(t, "a"), newReplica(t, "b")
	a.create("n.md", "text")
	for i := range 10 {
		a.edit("n.md", strings.Repeat("abc ", i)+"text")
		settle(t, a, b)
		b.edit("n.md", strings.Repeat("abc ", i)+"te-xt")
		settle(t, a, b)
	}
	if one, two := a.manifest(), b.manifest(); one[stateRelative("n.md")].Hash != two[stateRelative("n.md")].Hash {
		t.Fatal("one history, two files")
	}
	doc := must(docFromState(must(readState(a.root(), "n.md"))))
	first := doc.EncodeStateAsUpdate()
	for range 50 {
		if string(first) != string(doc.EncodeStateAsUpdate()) || fingerprint(doc) != fingerprint(must(docFromState(first))) {
			t.Fatal("the encoding changes by itself")
		}
	}
	// Changes in the file from outside are edits; an older file is not.
	a.write("n.md", "from another program")
	settle(t, a, b)
	if got := b.tree()["n.md"]; got != "from another program" {
		t.Fatal(got)
	}
	a.restart()
	a.write("n.md", "from a backup")
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(filepath.Join(a.root(), "n.md"), past, past)
	settle(t, a, b)
	if tree := b.tree(); tree["n.md"] != "from another program" || tree[conflictPath("n.md", "from a backup")] != "from a backup" {
		t.Fatalf("%q", tree)
	}
}

// TestDevicesConvergeWhateverHappens does random things on three devices that
// meet now and then and crash at any step. In the end all have the same vault,
// and no text was lost.
// A deletion on one device and a rename on another can leave a note in a folder
// that is deleted for the catalog and still there on disk.
func TestNoteOfADeletedFolderMovesWithTheFolder(t *testing.T) {
	a, b := newReplica(t, "a"), newReplica(t, "b")
	text := "kept\n"
	a.do(func(f *files) error { return f.createItem("old/n.md", &text, "a") })
	settle(t, a, b)
	id := findPath(must(a.vault.files.entries()), "old/n.md").id
	a.do(func(f *files) error {
		folder, note := findPath(must(f.entries()), "old").id, findPath(must(f.entries()), "old/n.md")
		paths := must(f.placed())
		delete(paths, folder)
		return inOrder(
			func() error { return f.savePlaced(paths) },
			func() error {
				return f.transact(func(c *catalog) (*catalog, error) {
					must(c.push("a", change{Kind: changeDelete, ID: folder, Observed: map[string]optional{folder: "", note.id: optional(hashHex([]byte(text)))}}))
					must(c.push("a", change{Kind: changeRestore, Locations: map[string]location{note.id: note.location}}))
					return c, nil
				})
			},
		)
	})
	a.do(func(f *files) error { return f.renameItem("old", "new", "a") })
	settle(t, a, b)
	for _, r := range []*replica{a, b} {
		if got := r.tree(); !maps.Equal(got, map[string]string{"new/": "", "new/n.md": text}) {
			t.Errorf("%s: %q", r.device, got)
		}
		// As another identity, it would come back to the old folder on a device
		// that was away.
		if at := must(r.vault.files.entries())[id].path; at != "new/n.md" {
			t.Errorf("%s: the note is still at %s", r.device, at)
		}
	}
}

func TestNotesOutliveTheFolderTheyLeft(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("f/n.md", "text")
	a.create("f/sub/m.md", "more")
	a.write("f/picture.png", "png")
	a.do(func(f *files) error { return f.prepare("a") })
	entries := must(a.vault.files.entries())
	old, note, sub := findPath(entries, "f").id, findPath(entries, "f/n.md").id, findPath(entries, "f/sub").id

	// Another device deletes the folder and gives its notes one with the same
	// name: every path stays as it was.
	remote := must(a.vault.files.catalog()).clone()
	folder := hashHex([]byte("another folder"))
	for _, ch := range []change{
		{Kind: changeCreate, ID: folder, Entry: &entry{IsDir: true, Location: location{Name: "f"}}},
		{Kind: changeMove, ID: note, Location: &location{optional(folder), "n.md"}},
		{Kind: changeMove, ID: sub, Location: &location{optional(folder), "sub"}},
		{Kind: changeDelete, ID: old, Observed: map[string]optional{old: ""}},
	} {
		must(remote.push("b", ch))
	}
	a.do(func(f *files) error { _, err := f.receiveCatalog(remote, "a"); return err })
	want := map[string]string{"f/": "", "f/n.md": "text", "f/sub/": "", "f/sub/m.md": "more"}
	if got := a.tree(); !maps.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	if e := findPath(must(a.vault.files.entries()), "f/n.md"); e == nil || e.id != note {
		t.Fatal("the note has another identity")
	}
}

func TestACopyInARestoredFolderHasOneIdentity(t *testing.T) {
	t.Parallel()
	a, b := newReplica(t, "a"), newReplica(t, "b")
	a.create("x/z/n.md", "text\n")
	a.delete("x")
	a.restore()
	settle(t, a, b)
	a.edit("x/z/n.md", "text of a\n")
	b.edit("x/z/n.md", "text of b\n")
	settle(t, a, b)
	a.rename("x/z", "C") // out of the folder that was deleted once
	settle(t, a, b)
	for _, r := range []*replica{a, b} {
		for _, e := range must(r.vault.files.entries()) {
			if !e.deleted() && !r.vault.files.exists(e.path) {
				t.Errorf("%s lacks %s", r.device, e.path)
			}
		}
		copies := 0
		for path, text := range r.tree() {
			if strings.HasPrefix(path, "C/n (conflict ") && strings.HasPrefix(text, "text of ") && !strings.Contains(path, "path conflict") {
				copies++
			}
		}
		if copies != 1 {
			t.Errorf("%s has %q", r.device, r.tree())
		}
	}
}

func TestANewNoteInAFolderMovedOutOfADeletedOne(t *testing.T) {
	t.Parallel()
	for name, meet := range map[string]func(a, b *replica){
		"the mover first":   func(a, b *replica) { settle(a.t, a, b) },
		"the deleter first": func(a, b *replica) { settle(a.t, b, a) },
	} {
		a, b, c := newReplica(t, "a"), newReplica(t, "b"), newReplica(t, "c")
		a.create("y/C/sub/old.md", "old")
		settle(t, a, b, c)
		a.rename("y/C", "C")
		a.create("C/sub/new.md", "made meanwhile")
		b.delete("y")
		meet(a, b)
		settle(t, a, b, c)
		for _, r := range []*replica{a, b, c} {
			r.expect(map[string]string{"C/": "", "C/sub/": "", "C/sub/new.md": "made meanwhile"})
			r.restart()
			entries := must(r.vault.files.entries())
			for _, e := range entries {
				if parent := string(e.parent); !e.deleted() && (!r.vault.files.exists(e.path) || parent != "" && entries[parent].deleted()) {
					t.Errorf("%s: %s on %s", name, e.path, r.device)
				}
			}
		}
		// The folder can go for good now, and what was in it can come back.
		c.delete("C")
		settle(t, a, b, c)
		a.expect(map[string]string{})
		c.restore()
		settle(t, a, b, c)
		a.expect(map[string]string{"C/": "", "C/sub/": "", "C/sub/new.md": "made meanwhile"})
	}
}

func TestDeletingInsideFoldersMovedIntoEachOther(t *testing.T) {
	t.Parallel()
	a, b := newReplica(t, "a"), newReplica(t, "b")
	a.create("one/n.md", "text")
	a.create("two/m.md", "more")
	settle(t, a, b)
	a.rename("one", "two/one")
	b.rename("two", "one/two")
	settle(t, a, b)
	inner := ""
	for path := range a.tree() {
		if strings.Count(path, "/") == 2 && strings.HasSuffix(path, "/") {
			inner = strings.TrimSuffix(path, "/")
		}
	}
	want := a.tree()
	maps.DeleteFunc(want, func(path, _ string) bool { return strings.HasPrefix(path, inner+"/") })
	a.delete(inner)
	settle(t, a, b)
	if len(want) != 2 {
		t.Fatalf("%q would stay without %q", want, inner)
	}
	a.expect(want)
	b.expect(want)
}

func TestRestoringFromFoldersMovedIntoEachOther(t *testing.T) {
	t.Parallel()
	a, b := newReplica(t, "a"), newReplica(t, "b")
	a.create("one/n.md", "text")
	a.create("two/m.md", "more")
	settle(t, a, b)
	a.rename("one", "two/one")
	b.rename("two", "one/two")
	settle(t, a, b)
	var note, top string
	for path := range a.tree() {
		if strings.HasSuffix(path, "/n.md") {
			note, top = path, strings.SplitN(path, "/", 2)[0]
		}
	}
	for name, target := range map[string]string{"the note": note, "the folders": top} {
		a.delete(target)
		restored := make(chan error, 1)
		go func() {
			restored <- a.vault.do(func(f *files) error { _, err := f.restoreLatest("a"); return err })
		}()
		select {
		case err := <-restored:
			must0(t, err)
		case <-time.After(10 * time.Second):
			t.Fatalf("restoring %s does not end", name)
		}
		settle(t, a, b)
		for _, r := range []*replica{a, b} {
			texts := slices.Sorted(maps.Values(r.shared()))
			if !slices.Contains(texts, "text") || !slices.Contains(texts, "more") {
				t.Fatalf("%s after restoring %s: %q", r.device, name, r.tree())
			}
		}
	}
}

func TestDevicesConvergeWhateverHappens(t *testing.T) {
	t.Parallel()
	first, runs := 0, 12
	if more, err := strconv.Atoi(os.Getenv("LOWNOTES_FUZZ_FROM")); err == nil {
		first, runs = more, 20
	}
	for seed := first; seed < first+runs; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewPCG(uint64(seed), 7))
			devices := []*replica{newReplica(t, "a"), newReplica(t, "b"), newReplica(t, "c")}
			names := []string{"a", "b", "C", "ç"}
			folders := []string{"", "x/", "y/", "x/z/"}
			newName := func() string {
				return folders[random.IntN(len(folders))] + names[random.IntN(len(names))]
			}
			written, unsaved := 0, map[int]bool{}
			var log []string
			defer func() {
				if t.Failed() {
					t.Log(strings.Join(log, "\n"))
				}
			}()
			check := func(r *replica) {
				t.Helper()
				if !r.vault.files.hasCatalog() {
					return
				}
				must(r.Catalog()) // finds what an interruption left unregistered
				entries := must(r.vault.files.entries())
				for path := range r.tree() {
					if findPath(entries, strings.TrimSuffix(path, "/")) == nil {
						t.Fatalf("%s does not know %s", r.device, path)
					}
				}
				for _, e := range entries {
					if !e.deleted() && !r.vault.files.exists(e.path) && e.isDir {
						t.Fatalf("%s lacks %s", r.device, e.path)
					}
				}
			}
			for range 60 {
				r := devices[random.IntN(3)]
				var notes, all []string
				for path := range r.tree() {
					all = append(all, strings.TrimSuffix(path, "/"))
					if strings.HasSuffix(path, ".md") {
						notes = append(notes, path)
					}
				}
				slices.Sort(notes)
				slices.Sort(all)
				pick := func(list []string) string { return list[random.IntN(len(list))] }
				var change func(f *files) error
				kind := random.IntN(9)
				switch {
				case kind <= 1 || len(notes) == 0:
					written++
					text, path := fmt.Sprintf("text %d\n", written), newName()+".md"
					log = append(log, r.device+" creates "+path)
					change = func(f *files) error { return f.createItem(path, &text, r.device) }
				case kind <= 3:
					written++
					path, line := pick(notes), fmt.Sprintf("text %d\n", written)
					log = append(log, r.device+" edits "+path)
					change = func(f *files) error {
						_, _, err := f.replaceNote(path, r.tree()[path]+line)
						return err
					}
				case kind == 4:
					from := pick(all)
					to := newName()
					if strings.HasSuffix(from, ".md") {
						to += ".md"
					}
					log = append(log, r.device+" renames "+from+" to "+to)
					change = func(f *files) error { return f.renameItem(from, to, r.device) }
				case kind == 5:
					path := pick(all)
					log = append(log, r.device+" deletes "+path)
					change = func(f *files) error { return f.deleteItem(path, r.device) }
				case kind == 6:
					log = append(log, r.device+" restores")
					change = func(f *files) error { _, err := f.restoreLatest(r.device); return err }
				default:
					other := devices[random.IntN(3)]
					if other != r {
						log = append(log, r.device+" meets "+other.device)
						r.live, other.live = random.IntN(3) == 0, random.IntN(3) == 0
						synchronize(r, other)
						check(r)
						check(other)
					}
					continue
				}
				n := 1000
				if random.IntN(4) == 0 {
					n = random.IntN(14)
				}
				crashed := false
				r.vault.files.interrupt = func(string) error {
					if n--; n < 0 {
						crashed = true
						return errCrash
					}
					return nil
				}
				err := r.vault.do(change)
				r.vault.files.interrupt = nil
				var refused cmdError
				if err != nil && !crashed && !errors.As(err, &refused) {
					t.Fatal(err)
				}
				if err != nil && kind <= 3 {
					unsaved[written] = true
				}
				if crashed {
					log[len(log)-1] += " and crashes"
					r.restart()
				}
				r.do(func(*files) error { return nil })
				check(r)
			}
			settle(t, devices...)
			// Every line ever saved is in the vault or in some trash.
			var everything strings.Builder
			for _, r := range devices {
				for _, text := range r.tree() {
					everything.WriteString(text)
				}
				for _, record := range journalFolders(filepath.Join(r.root(), trashFolder)) {
					_ = filepath.WalkDir(record, func(path string, entry fs.DirEntry, err error) error {
						if err == nil && entry.Type().IsRegular() {
							everything.Write(must(os.ReadFile(path)))
						}
						return err
					})
				}
			}
			for i := range written {
				if line := fmt.Sprintf("text %d\n", i+1); !unsaved[i+1] && !strings.Contains(everything.String(), line) {
					t.Fatalf("%q was lost", line)
				}
			}
			for _, r := range devices {
				for _, id := range sortedKeys(must(r.vault.files.entries())) {
					e := r.vault.files.resolved[id]
					if !e.deleted() && !r.vault.files.exists(e.path) {
						t.Fatalf("%s lacks %s", r.device, e.path)
					}
					if parent := r.vault.files.resolved[string(e.parent)]; !e.deleted() && parent != nil && parent.deleted() {
						t.Fatalf("%s has %s in a deleted folder", r.device, e.path)
					}
				}
			}
		})
	}
}

func TestLiveEditsAreChecked(t *testing.T) {
	t.Parallel()
	a, b := newReplica(t, "a"), newReplica(t, "b")
	a.create("folder/n.md", "título\n")
	settle(t, a, b)
	var id string
	var good []byte
	a.do(func(f *files) (err error) {
		id = findPath(must(f.entries()), "folder/n.md").id
		good, err = f.state("folder/n.md")
		return err
	})
	editor := must(docFromState(good))
	replaceText(editor, "título 🙂\n")
	valid := editor.EncodeStateAsUpdate()
	for _, path := range []string{"", "..", "../n.md", "Folder/n.md", "folder\\n.md", "folder", "other.md"} {
		if b.Merge(id, path, valid) == nil {
			t.Errorf("merged into %q", path)
		}
	}
	if b.Merge(randomID(), "folder/n.md", valid) == nil || b.Merge("", "folder/n.md", valid) == nil {
		t.Error("merged into an unknown note")
	}
	if b.Merge(id, "folder/n.md", seedState("folder/n.md", "another history")) == nil {
		t.Error("merged another history")
	}
	random := rand.New(rand.NewPCG(1, 2))
	for i := range 3000 {
		damaged := slices.Clone(valid)
		for range 1 + random.IntN(4) {
			damaged[random.IntN(len(damaged))] = byte(random.IntN(256))
		}
		if doc, err := docFromState(damaged[:1+random.IntN(len(damaged))]); err == nil {
			_ = textOf(doc)
		}
		if i < len(valid) && b.Merge(id, "folder/n.md", valid[:i]) == nil && i > 0 && b.tree()["folder/n.md"] != "título\n" {
			t.Fatal("a truncated update changed the note")
		}
	}
	huge := must(docFromState(valid))
	replaceText(huge, strings.Repeat("x", maxNoteBytes+1))
	if b.Merge(id, "folder/n.md", huge.EncodeStateAsUpdate()) == nil {
		t.Fatal("accepted a note over the size limit")
	}
	if err := b.Merge(id, "folder/n.md", valid); err != nil || b.tree()["folder/n.md"] != "título 🙂\n" {
		t.Fatalf("a valid update after the damaged ones: %v %q", err, b.tree())
	}
	// Files too: a wrong name, identity or content changes nothing.
	name, before := stateRelative("folder/n.md"), b.tree()
	file := encodeStateFile("folder/n.md", valid)
	for _, bad := range []struct{ id, path, data string }{
		{id, stateRelative("other.md"), string(file)}, {randomID(), name, string(file)}, {id, name, string(file[:len(file)-3])},
		{id, "../n.md", "x"}, {id, "other.md", "x"}, {"", ".lownotes/catalog.json", "{}"}, {"", linksFile, "{"},
		{"", linkOperationsFile, `{"version":1}`}, {"", imagesFolder + "/../../x.png", "\x89PNG\r\n\x1a\n"},
		{"", imagesFolder + "/" + hashHex([]byte("text")) + ".png", "text"},
	} {
		if changed, _, err := b.Write(bad.id, bad.path, []byte(bad.data), false); err == nil || changed {
			t.Errorf("accepted %+v", bad)
		}
	}
	b.expect(before)
	picture := "\x89PNG\r\n\x1a\n..."
	path := imagesFolder + "/" + hashHex([]byte(picture)) + ".png"
	if changed, _, err := b.Write("", path, []byte(picture), false); err != nil || !changed {
		t.Fatal(err)
	}
	settle(t, a, b)
	if _, data, err := a.Read(path); err != nil || string(data) != picture {
		t.Fatal(err)
	}
}

func TestLinksMergeAndFollowTheirNotes(t *testing.T) {
	t.Parallel()
	a, b := newReplica(t, "a"), newReplica(t, "b")
	for _, path := range []string{"1.md", "2.md", "3.md"} {
		a.write(path, path)
	}
	// A list of an older version, on both devices.
	list := `{"version":1,"links":[{"source":"1.md","target":"2.md","origin":"manual"},{"source":"3.md","target":"1.md","origin":"wikilink"}]}`
	a.write(linksFile, list)
	b.write(linksFile, list)
	settle(t, a, b)
	link := func(r *replica, action, source, target string) {
		r.t.Helper()
		r.do(func(f *files) error { return f.applyLinks([]LinkOperation{{source, target, action}}, originManual) })
	}
	drawn := func(r *replica) (pairs []string) {
		r.do(func(f *files) error {
			edges, err := f.graph()
			for _, e := range edges {
				pairs = append(pairs, e.Source+">"+e.Target)
			}
			slices.Sort(pairs)
			return err
		})
		return pairs
	}
	expect := func(want ...string) {
		t.Helper()
		settle(t, a, b)
		for _, r := range []*replica{a, b} {
			if got := drawn(r); !slices.Equal(got, want) {
				t.Fatalf("%s has %q instead of %q", r.device, got, want)
			}
		}
	}
	expect("1.md>2.md")
	link(a, "add", "2.md", "3.md")
	link(b, "remove", "1.md", "2.md")
	expect("2.md>3.md")
	b.write(linksFile, list) // an old list does not bring the link back
	expect("2.md>3.md")
	a.rename("3.md", "folder/three.md")
	link(b, "add", "1.md", "3.md")
	expect("1.md>folder/three.md", "2.md>folder/three.md")
	a.delete("1.md")
	expect("2.md>folder/three.md")
	a.restore()
	expect("1.md>folder/three.md", "2.md>folder/three.md")
	if one, two := a.manifest(), b.manifest(); one[linkOperationsFile].Hash != two[linkOperationsFile].Hash {
		t.Fatal("one set, two files")
	}
	if err := a.vault.do(func(f *files) error { return f.applyLinks([]LinkOperation{{"1.md", "no.md", "add"}}, originManual) }); err == nil {
		t.Fatal("linked a missing note")
	}
}

func TestMaintenanceIsNotAnEdit(t *testing.T) {
	t.Parallel()
	doc := crdt.New(crdt.WithClientID(deterministicClient([]byte("bind:k"))))
	bindings := doc.GetMap(bindingsMap)
	doc.Transact(func(txn *crdt.Transaction) { bindings.Set(txn, "k", "v") })
	if !hasMore(doc.StateVector(), crdt.New().StateVector(), nil) ||
		hasMore(doc.StateVector(), crdt.New().StateVector(), maintenanceClients(doc)) {
		t.Fatal("link maintenance counts as writing")
	}
}

func TestNamesThatDifferOnlyInCaseAreTheSameName(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("Notes/a.md", "a")
	a.create("b.md", "b")
	text := "new"
	for _, change := range []func(f *files) error{
		func(f *files) error { return f.createItem("B.md", &text, "a") },
		func(f *files) error { return f.createItem("notes/A.md", &text, "a") },
		func(f *files) error { return f.renameItem("b.md", "Notes/A.md", "a") },
	} {
		if err := a.vault.do(change); err == nil {
			t.Error("it is accepted")
		}
	}
	a.rename("b.md", "B.md") // the same note
	a.expect(map[string]string{"Notes/": "", "Notes/a.md": "a", "B.md": "b"})
}
