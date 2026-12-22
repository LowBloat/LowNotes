package backend

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestScanReferences(t *testing.T) {
	for content, want := range map[string][]string{
		"É 🙂 [**plano**](<folder/a b.md#seção> \"Título\")\r\n[[ folder/B#etapa |Meu rótulo]]\n[p](a\\(b\\).md#x \"T\")\n![foto](../image.png)\n":                   {"folder/a b.md#seção", "folder/B#etapa", `a\(b\).md#x`, "../image.png"},
		"[Descrição][id]\n[id][] e [id]\n\n[id]: <../note.md#x> 'Título'\n":                                                                                         {"../note.md#x"},
		"`[code](old.md)` e `[[old]]`\n\\[escaped](old.md)\n\n~~~~\n```\n[code](old.md)\n[[old]]\n~~~~\n\n    [indented](old.md)\n\n[um [rótulo] e `]`](note.md)\n": {"note.md"},
		"![[folder/note#section|rótulo]]\n[texto][STRASSE]\n\n[straße]: <folder/note.md>\n":                                                                         {"folder/note#section", "folder/note.md"},
		"<!-- [[hidden]] [a](b.md) -->\n\n<div>\n[[hidden]]\n</div>\n":                                                                                              nil,
		"> [a](b.md)\n> - [[c]]\n\n| x | y |\n|---|---|\n| [d](e.md) | [[f]] |\n":                                                                                   {"b.md", "c", "e.md", "f"},
		"text[^1]\n\n[^1]: [a](b.md)\n":      {"b.md"},
		"[id]: end.md":                       {"end.md"},
		"[]() [[]] [[|x]] [[unclosed [a](\n": nil,
	} {
		var found []string
		for _, r := range scanReferences(content) {
			found = append(found, content[r.start:r.end])
		}
		slices.Sort(found)
		slices.Sort(want)
		if !slices.Equal(found, want) {
			t.Errorf("%q: %q", content, found)
		}
	}
}

const linkingNote = "É 🙂 [**rótulo**](target.md#seção \"Título\")\r\n[[folder/target#etapa|alias]]\n[referência][id]\n\n[id]: <target.md#ref> 'título'\n\n`[exemplo](target.md)`\n~~~~\n[[folder/target]]\n~~~~\n![foto](../asset.png)\n"

func linkingVault(t *testing.T) *files {
	t.Helper()
	root := t.TempDir()
	must0(t, os.MkdirAll(filepath.Join(root, "folder"), 0o755))
	for path, content := range map[string]string{"folder/target.md": "# Destino\n", "folder/source.md": linkingNote, "asset.png": "\x00\xff "} {
		must0(t, os.WriteFile(filepath.Join(root, filepath.FromSlash(path)), []byte(content), 0o644))
	}
	return &newOpenVault(root).files
}

func (f *files) read(t *testing.T, path string) string {
	t.Helper()
	content, err := readNoteFile(f.root, path)
	must0(t, err)
	if doc, err := f.noteDoc(path); err != nil || textOf(doc) != content {
		t.Errorf("the history of %s does not have its text: %v", path, err)
	}
	return content
}

func (f *files) identity(t *testing.T, path string) string {
	t.Helper()
	entries, err := f.entries()
	must0(t, err)
	e := findPath(entries, path)
	if e == nil {
		t.Fatalf("no identity for %s", path)
	}
	return e.id
}

func TestLinksFollowRenames(t *testing.T) {
	f := linkingVault(t)
	shown := map[string]string{}
	f.rewrote = func(path string, state []byte) {
		doc, err := docFromState(state)
		must0(t, err)
		shown[path] = textOf(doc)
	}
	has := func(path string, parts ...string) {
		t.Helper()
		content := f.read(t, path)
		for _, part := range append(parts, "`[exemplo](target.md)`\n~~~~\n[[folder/target]]\n~~~~") {
			if !strings.Contains(content, part) {
				t.Errorf("%s lacks %q: %q", path, part, content)
			}
		}
		if shown[path] != content {
			t.Errorf("the window was not told: %q", shown[path])
		}
	}
	must0(t, f.renameItem("folder/target.md", "folder/a b.md", "local"))
	has("folder/source.md", "[**rótulo**](a%20b.md#seção \"Título\")\r\n", "[[folder/a b#etapa|alias]]", "[id]: <a%20b.md#ref> 'título'")
	must0(t, f.renameItem("folder", "moved", "local"))
	has("moved/source.md", "[[moved/a b#etapa|alias]]")
	must0(t, f.renameItem("moved/source.md", "source.md", "local"))
	has("source.md", "[**rótulo**](moved/a%20b.md#seção \"Título\")", "[id]: <moved/a%20b.md#ref> 'título'", "![foto](asset.png)")

	// Nothing is left to do, and doing it again changes nothing.
	before := f.read(t, "source.md")
	clear(shown)
	must0(t, f.prepare("local"))
	_, err := f.materialize("local")
	must0(t, err)
	if f.read(t, "source.md") != before || len(shown) > 0 {
		t.Error("changed again")
	}
}

func TestLinksKeepTheirAccents(t *testing.T) {
	root := t.TempDir()
	must0(t, os.MkdirAll(filepath.Join(root, "Decisões"), 0o755))
	must0(t, os.WriteFile(filepath.Join(root, "Decisões", "Preço.md"), []byte("# x\n"), 0o644))
	note := "[[Decisões/Preço|a]] [[Decis%C3%B5es/Pre%C3%A7o#seção]] [b](Decisões/Preço.md) [c](Decis%C3%B5es/Pre%C3%A7o.md)\n"
	must0(t, os.WriteFile(filepath.Join(root, "note.md"), []byte(note), 0o644))
	f := &newOpenVault(root).files
	settled := func() {
		t.Helper()
		must0(t, f.prepare("local"))
		_, err := f.materialize("local")
		must0(t, err)
	}
	settled()
	settled()
	if got := f.read(t, "note.md"); got != note {
		t.Errorf("nothing moved: %s", got)
	}
	must0(t, f.renameItem("Decisões/Preço.md", "Decisões/Preço 100%.md", "local"))
	settled()
	want := "[[Decisões/Preço 100%25|a]] [[Decisões/Preço 100%25#seção]] [b](Decis%C3%B5es/Pre%C3%A7o%20100%25.md) [c](Decis%C3%B5es/Pre%C3%A7o%20100%25.md)\n"
	if got := f.read(t, "note.md"); got != want {
		t.Errorf("%s", got)
	}
	if links := f.linksOf("note.md"); links.follows == nil {
		t.Error("looked at again in every change")
	}
}

func TestPicturesFollowTheirFolder(t *testing.T) {
	root := t.TempDir()
	must0(t, os.MkdirAll(filepath.Join(root, "notes"), 0o755))
	must0(t, os.MkdirAll(filepath.Join(root, "assets", "deep"), 0o755))
	must0(t, os.WriteFile(filepath.Join(root, "assets", "deep", "image.png"), []byte{1}, 0o644))
	must0(t, os.WriteFile(filepath.Join(root, "notes", "note.md"), []byte("![foto](../assets/deep/image.png \"legenda\")\n"), 0o644))
	f := &newOpenVault(root).files
	must0(t, f.renameItem("notes/note.md", "note.md", "local"))
	if got := f.read(t, "note.md"); got != "![foto](assets/deep/image.png \"legenda\")\n" {
		t.Error(got)
	}
	must0(t, f.renameItem("assets", "pictures", "local"))
	if got := f.read(t, "note.md"); got != "![foto](pictures/deep/image.png \"legenda\")\n" {
		t.Error(got)
	}
}

func TestLinksThatTheUserChangedStay(t *testing.T) {
	f := linkingVault(t)
	must0(t, os.WriteFile(f.path("folder/other.md"), []byte("# Outra\n"), 0o644))
	must0(t, f.prepare("local"))
	content := strings.Replace(linkingNote, "target.md#seção", "https://example.org/#seção", 1)
	content = strings.Replace(content, "[[folder/target#etapa|alias]]", "texto simples [novo](other.md)", 1)
	_, _, err := f.replaceNote("folder/source.md", content)
	must0(t, err)
	must0(t, f.renameItem("folder/target.md", "folder/new.md", "local"))
	must0(t, f.renameItem("folder/other.md", "folder/final.md", "local"))
	content = strings.Replace(strings.Replace(content, "<target.md#ref>", "<new.md#ref>", 1), "(other.md)", "(final.md)", 1)
	if got := f.read(t, "folder/source.md"); got != content {
		t.Errorf("%q", got)
	}
}

func TestLinkByTitleAndLinkToANewNote(t *testing.T) {
	f := linkingVault(t)
	must0(t, os.WriteFile(f.path("list.md"), []byte("[[destino]] and [[later]] and [x](later.md)"), 0o644))
	must0(t, f.prepare("local"))
	text := "# Later"
	must0(t, f.createItem("later.md", &text, "local"))
	must0(t, f.renameItem("later.md", "sooner.md", "local"))
	must0(t, f.renameItem("folder/target.md", "folder/new.md", "local"))
	if got := f.read(t, "list.md"); got != "[[folder/new]] and [[sooner]] and [x](sooner.md)" {
		t.Error(got)
	}
}

// Two devices rename and edit while apart. Each rewrites the links by itself.
func TestDevicesRewriteTheSameLinkOnce(t *testing.T) {
	a := linkingVault(t)
	must0(t, a.prepare("a"))
	source, target := a.identity(t, "folder/source.md"), a.identity(t, "folder/target.md")
	doc, err := a.noteDoc("folder/source.md")
	must0(t, err)
	state, folder := doc.EncodeStateAsUpdate(), a.identity(t, "folder")
	original, err := a.catalog()
	must0(t, err)

	device := func(client crdt.ClientID, at int, text, name string) (*catalog, *crdt.Doc) {
		c := original.clone()
		_, err := c.push(name, change{Kind: changeMove, ID: target, Location: &location{optional(folder), name}})
		must0(t, err)
		doc := crdt.New(crdt.WithClientID(client))
		must0(t, crdt.ApplyUpdateV1(doc, state, nil))
		body := doc.GetText(textName)
		doc.Transact(func(txn *crdt.Transaction) { body.Insert(txn, at, text, nil) })
		return c, doc
	}
	follow := func(doc *crdt.Doc, c *catalog) *crdt.Doc {
		entries, err := c.resolve()
		must0(t, err)
		doc, err = followRenames(doc, source, entries)
		must0(t, err)
		return doc
	}
	merge := func(x, y *crdt.Doc) *crdt.Doc {
		doc, err := cloneAs(x, 1)
		must0(t, err)
		must0(t, crdt.ApplyUpdateV1(doc, y.EncodeStateAsUpdate(), nil))
		return doc
	}
	c, left := device(123, 0, "Antes 🙂\n", "new.md")
	_, right := device(456, utf16Len(linkingNote), "\nDepois\n", "new.md")
	want := "Antes 🙂\n" + strings.NewReplacer("](target.md#", "](new.md#", "[[folder/target#", "[[folder/new#", "<target.md#", "<new.md#").Replace(linkingNote) + "\nDepois\n"
	if got := textOf(merge(follow(left, c), follow(right, c))); got != want {
		t.Errorf("%q", got)
	}

	// With different names both spellings meet, and the catalog decides.
	one, left := device(123, 0, "", "one.md")
	two, right := device(456, 0, "", "two.md")
	both, err := one.merged(two)
	must0(t, err)
	entries, err := both.resolve()
	must0(t, err)
	_, name := splitPath(entries[target].path)
	want = strings.NewReplacer("](target.md#", "]("+name+"#", "[[folder/target#", "[[folder/"+strings.TrimSuffix(name, ".md")+"#", "<target.md#", "<"+name+"#").Replace(linkingNote)
	x, y := follow(left, one), follow(right, two)
	ours, theirs := follow(merge(x, y), both), follow(merge(y, x), both)
	if textOf(ours) != want || fingerprint(ours) != fingerprint(theirs) {
		t.Errorf("%q\n%q", textOf(ours), textOf(theirs))
	}
}

func TestDefinitionAtTheEndGrows(t *testing.T) {
	root := t.TempDir()
	must0(t, os.WriteFile(filepath.Join(root, "note.md"), []byte("[id]: old.md"), 0o644))
	must0(t, os.WriteFile(filepath.Join(root, "old.md"), []byte("# Destino"), 0o644))
	f := &newOpenVault(root).files
	must0(t, f.renameItem("old.md", "new.md", "local"))
	if got := f.read(t, "note.md"); got != "[id]: new.md" {
		t.Error(got)
	}
	_, _, err := f.replaceNote("note.md", "[id]: new.md\n\nTexto novo 🙂\n")
	must0(t, err)
	must0(t, f.renameItem("new.md", "final.md", "local"))
	if got := f.read(t, "note.md"); got != "[id]: final.md\n\nTexto novo 🙂\n" {
		t.Error(got)
	}
}

// Deleted characters still mark a place, as in yrs.
func TestAnchorsOfDeletedText(t *testing.T) {
	doc := crdt.New(crdt.WithClientID(7))
	insertText(doc, "0123456789")
	text := doc.GetText(textName)
	before, after := anchorAt(text, 6, -1), anchorAt(text, 6, 0) // around "5|6"
	doc.Transact(func(txn *crdt.Transaction) { text.Delete(txn, 3, 5) })
	doc.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "🙂", nil) })
	for _, a := range []anchor{before, after} {
		if at, ok := a.locate(doc); !ok || at != 5 {
			t.Errorf("%+v is at %d, %v", a, at, ok)
		}
	}
	for _, a := range []anchor{{}, {Name: "other"}, {Item: &anchorItem{9, 9}}, {Item: &anchorItem{7, 99}}} {
		if _, ok := a.locate(doc); ok {
			t.Errorf("%+v is somewhere", a)
		}
	}
}

func TestDamagedBindingsAreIgnored(t *testing.T) {
	f := linkingVault(t)
	must0(t, f.prepare("local"))
	doc, err := f.noteDoc("folder/source.md")
	must0(t, err)
	bindings, operations := doc.GetMap(bindingsMap), doc.GetMap(operationsMap)
	good, _ := bindings.Get(bindings.Keys()[0])
	key := hashHex([]byte("other"))
	doc.Transact(func(txn *crdt.Transaction) {
		bindings.Set(txn, "short", good)
		bindings.Set(txn, key, "{")
		bindings.Set(txn, hashHex([]byte("list")), []any{1})
		bindings.Set(txn, hashHex([]byte("asset")), strings.Replace(good.(string), `"asset":null`, `"asset":"../../x"`, 1))
		operations.Set(txn, "not a number", 5)
	})
	must0(t, f.commit("folder/source.md", doc))
	must0(t, f.renameItem("folder/target.md", "folder/new.md", "local"))
	if got := f.read(t, "folder/source.md"); !strings.Contains(got, "(new.md#seção") {
		t.Error(got)
	}
}
