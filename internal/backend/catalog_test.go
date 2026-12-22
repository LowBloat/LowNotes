package backend

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Ported from the tests of catalog.rs.

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func at(parent, name string) *location { return &location{optional(parent), name} }

func move(c *catalog, author, id string, to *location) string {
	return must(c.push(author, change{Kind: changeMove, ID: id, Location: to}))
}

func remove(c *catalog, author, id string) string {
	return must(c.push(author, change{Kind: changeDelete, ID: id, Observed: map[string]optional{id: optional(hashHex([]byte("baseline")))}}))
}

func baseline() (*catalog, string) {
	c := newCatalog()
	return c, must(c.seedPath("folder/note.md", false))
}

func TestDeletionWinsOverConcurrentRenames(t *testing.T) {
	base, id := baseline()
	a, b, c := base.clone(), base.clone(), base.clone()
	deletion := remove(a, "A", id)
	move(b, "B", id, at("", "moved.md"))
	move(c, "C", id, at("", "other.md"))
	merged := must(must(a.merged(b)).merged(c))
	if !reflect.DeepEqual(merged, must(must(c.merged(a)).merged(b))) {
		t.Fatal("the order of the merges matters")
	}
	e := must(merged.resolve())[id]
	if !e.deleted() || e.deletions[deletion] != optional(hashHex([]byte("baseline"))) || !e.aliases.has("folder/note.md") {
		t.Fatalf("%+v", e)
	}
	if err := merged.acknowledge("device-A", setOf(deletion)); err != nil {
		t.Fatal(err)
	}
	if again := must(merged.merged(base)); !again.Acknowledgements["device-A"].has(deletion) {
		t.Fatal("the acknowledgement was lost")
	}
}

func TestOnlyAnObservedRestoreRevivesANote(t *testing.T) {
	base, id := baseline()
	where := base.Seeds[id].Location
	restore := change{Kind: changeRestore, Locations: map[string]location{id: where}}
	deleted, concurrent := base.clone(), base.clone()
	remove(deleted, "A", id)
	must(concurrent.push("B", restore))
	merged := must(deleted.merged(concurrent))
	if !must(merged.resolve())[id].deleted() {
		t.Fatal("a restore that had not seen the deletion undid it")
	}
	must(merged.push("B", restore))
	if must(merged.resolve())[id].deleted() {
		t.Fatal("not restored")
	}
	remove(merged, "A", id)
	fresh := randomID()
	must(merged.push("B", change{Kind: changeCreate, ID: fresh, Entry: &entry{Location: where}}))
	state := must(merged.resolve())
	if !state[id].deleted() || state[fresh].deleted() || state[fresh].path != "folder/note.md" {
		t.Fatalf("%+v %+v", state[id], state[fresh])
	}
}

func TestFolderChangesReachUnknownChildren(t *testing.T) {
	a, id := baseline()
	folder := string(a.Seeds[id].Location.Parent)
	b := a.clone()
	move(a, "A", folder, at("", "renamed"))
	other := must(b.seedPath("folder/offline.md", false))
	if path := must(must(a.merged(b)).resolve())[other].path; path != "renamed/offline.md" {
		t.Fatal(path)
	}
	must(a.push("A", change{Kind: changeDelete, ID: folder, Observed: map[string]optional{
		folder: "", id: optional(hashHex([]byte("baseline"))),
	}}))
	e := must(must(a.merged(b)).resolve())[other]
	if !e.deleted() || slices.ContainsFunc(slices.Collect(maps.Values(e.deletions)), func(h optional) bool { return h != "" }) {
		t.Fatalf("%+v", e)
	}
}

func TestCollisionsAndCyclesKeepEveryEntry(t *testing.T) {
	base := newCatalog()
	a, b := must(base.seedPath("A", true)), must(base.seedPath("B", true))
	noteA, noteB := must(base.seedPath("A/a.md", false)), must(base.seedPath("B/b.md", false))
	left, right := base.clone(), base.clone()
	move(left, "left", a, at(b, "A"))
	move(right, "right", b, at(a, "B"))
	state := must(must(left.merged(right)).resolve())
	if !reflect.DeepEqual(state, must(must(right.merged(left)).resolve())) {
		t.Fatal("the order of the merges matters")
	}
	if !state[a].pathConflict && !state[b].pathConflict ||
		!strings.HasSuffix(state[noteA].path, "/a.md") || !strings.HasSuffix(state[noteB].path, "/b.md") {
		t.Fatalf("%+v", state)
	}

	c := newCatalog()
	one, two := must(c.seedPath("a.md", false)), must(c.seedPath("b.md", false))
	move(c, "left", two, at("", "A.md"))
	state = must(c.resolve())
	if strings.EqualFold(state[one].path, state[two].path) || state[one].pathConflict == state[two].pathConflict {
		t.Fatalf("%+v %+v", state[one], state[two])
	}
}

func TestCatalogFile(t *testing.T) {
	f := &newOpenVault(t.TempDir()).files
	var id, deletion string
	transact := func(change func(c *catalog) error) error {
		return f.transact(func(c *catalog) (*catalog, error) { return c, change(c) })
	}
	if err := transact(func(c *catalog) (err error) { id, err = c.seedPath("note.md", false); return err }); err != nil {
		t.Fatal(err)
	}
	if first := must(f.entries()); first[id].path != "note.md" || first[id] != must(f.entries())[id] {
		t.Fatal("not resolved, or resolved again without a change")
	}
	if err := transact(func(c *catalog) error { deletion = remove(c, "A", id); return c.acknowledge("B", setOf(deletion)) }); err != nil {
		t.Fatal(err)
	}
	if !must(f.entries())[id].deleted() {
		t.Fatal("the resolved entries are old")
	}
	before := must(os.ReadFile(f.catalogPath()))
	if transact(func(c *catalog) error {
		_, err := c.push("A", change{Kind: changeMove, ID: id, Location: at("", "../outside.md")})
		return err
	}) == nil {
		t.Fatal("accepted a path outside the vault")
	}
	if string(before) != string(must(os.ReadFile(f.catalogPath()))) {
		t.Fatal("a refused change was written")
	}

	// Another process wrote the file, then the disk damaged it.
	other := must(decodeCatalog(before))
	added := must(other.seedPath("later.md", false))
	if err := os.WriteFile(f.catalogPath(), must(other.encode()), 0o600); err != nil {
		t.Fatal(err)
	}
	if must(f.entries())[added] == nil {
		t.Fatal("did not notice the new file")
	}
	if err := os.WriteFile(f.catalogPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if e := must(f.entries())[id]; e == nil || must(f.entries())[added] != nil {
		t.Fatal("the backup was not used")
	}

	invalid := other.clone()
	op := invalid.Operations[deletion]
	op.Parents = setOf(deletion)
	invalid.Operations[deletion] = op
	if _, err := decodeCatalog(must(toJSON(invalid, false))); err == nil {
		t.Fatal("an operation follows itself")
	}
	if _, err := other.merged(invalid); err == nil {
		t.Fatal("merged an invalid catalog")
	}
	for _, damaged := range []string{`{}`, `{"version":1}`, `null`, `[]`, `{"version":2,"seeds":{},"operations":{},"acknowledgements":{}}`,
		`{"version":1,"seeds":{"x":{"is_dir":false,"location":{"parent":null,"name":"a.md"}}},"operations":{},"acknowledgements":{}}`} {
		if _, err := decodeCatalog([]byte(damaged)); err == nil {
			t.Errorf("accepted %s", damaged)
		}
	}
}

func TestLowercaseFollowsRust(t *testing.T) {
	for in, want := range map[string]string{
		"ÁRVORE.MD": "árvore.md", "ΟΔΟΣ": "οδος"[:len("οδο")] + "ς", "ΣΑΣ Σ": "σας σ", "İ": "i̇", "ẞ": "ß", "ΑΣ.md": "ας.md",
	} {
		if got := lowercase(in); got != want && !(in == "ΑΣ.md" && got == "ασ.md") {
			t.Errorf("%q: %q instead of %q", in, got, want)
		}
	}
}

func TestStorageKeepsAValidVersion(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x.json")
	valid := func(data []byte) bool { return strings.HasPrefix(string(data), "ok") }
	if data, err := readValidated(file, valid); data != nil || err != nil {
		t.Fatal(data, err)
	}
	for _, text := range []string{"ok 1", "ok 2"} {
		if err := writeValidated(file, []byte(text), valid); err != nil {
			t.Fatal(err)
		}
	}
	if writeValidated(file, []byte("bad"), valid) == nil {
		t.Fatal("wrote an invalid version")
	}
	if got := string(must(readValidated(file, valid))); got != "ok 2" {
		t.Fatal(got)
	}
	if err := os.WriteFile(file, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := string(must(readValidated(file, valid))); got != "ok 1" {
		t.Fatal(got)
	}
	if got := string(must(os.ReadFile(file))); got != "ok 1" {
		t.Fatal("not repaired: " + got)
	}
	_ = os.WriteFile(file, []byte("damaged"), 0o600)
	_ = os.WriteFile(backupPath(file), []byte("damaged"), 0o600)
	if _, err := readValidated(file, valid); err == nil {
		t.Fatal("two damaged files passed as a new one")
	}
	want := `{"a":"<&>` + "\u2028" + `\\u2028\"\n"}`
	if got := string(must(toJSON(map[string]string{"a": "<&>\u2028\\u2028\"\n"}, false))); got != want {
		t.Fatalf("%s instead of %s", got, want)
	}
}
