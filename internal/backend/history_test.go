package backend

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func (r *replica) id(path string) (id string) {
	r.t.Helper()
	r.do(func(f *files) error { id = findPath(must(f.entries()), path).id; return nil })
	return id
}

func (r *replica) versions(note string) (list []versionSummary) {
	r.t.Helper()
	r.do(func(f *files) (err error) { list, err = f.versions(note); return err })
	return list
}

// texts are the contents of the versions of a note, the newest first.
func (r *replica) texts(note string) (texts []string) {
	r.t.Helper()
	for _, summary := range r.versions(note) {
		r.do(func(f *files) error { texts = append(texts, must(f.version(note, summary.ID)).Content); return nil })
	}
	return texts
}

func (r *replica) trashed() (list []trashEntry) {
	r.t.Helper()
	r.do(func(f *files) (err error) { list, err = f.trashList(); return err })
	return list
}

func (r *replica) apply(note, content, seen string) error {
	return r.vault.do(func(f *files) error {
		_, _, _, err := f.applyText(note, content, hashHex([]byte(seen)))
		return err
	})
}

func (r *replica) clean(peers []string, apply bool, now uint64) (report cleanupReport) {
	r.t.Helper()
	r.do(func(f *files) (err error) { report, err = f.cleanHistory(peers, apply, now); return err })
	return report
}

func equalTexts(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%q instead of %q", got, want)
	}
}

func days(n uint32) *uint32 { return &n }

func TestTypingKeepsOneVersionAMinute(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("n.md", "original 🙂")
	id := a.id("n.md")
	for _, text := range []string{"one", "two", "three"} {
		a.edit("n.md", text)
	}
	equalTexts(t, a.texts(id), "original 🙂")
	if v := a.versions(id)[0]; v.Characters != 10 || v.Path != "n.md" || v.NoteID != id {
		t.Fatalf("%+v", v)
	}
	a.restart()
	a.edit("n.md", "four")
	equalTexts(t, a.texts(id), "original 🙂")

	// A minute later, and with a clock that was wrong before.
	for _, created := range []uint64{nowMs() - 61_000, nowMs() + 3_600_000} {
		a.do(func(f *files) error { f.kept[id] = lastVersion{created, "another"}; return nil })
		a.edit("n.md", "after "+string(rune('a'+len(a.versions(id)))))
	}
	if got := len(a.versions(id)); got != 3 {
		t.Fatal(got, "versions")
	}
}

func TestVersionsFollowTheNote(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("n.md", "original")
	id := a.id("n.md")
	a.edit("n.md", "edited")
	a.rename("n.md", "moved.md")
	equalTexts(t, a.texts(id), "original")
	must0(t, a.apply(id, "original", "edited"))
	a.expect(map[string]string{"moved.md": "original"})
	equalTexts(t, a.texts(id), "edited", "original")

	// Another note with the first name has its own versions at once.
	a.create("n.md", "new")
	a.edit("n.md", "new edited")
	equalTexts(t, a.texts(a.id("n.md")), "new")
}

func TestVersionsOfAVaultWithoutCatalog(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.write("folder/n.md", "from another program")
	a.edit("folder/n.md", "edited")
	a.do(func(f *files) error { return f.prepare("a") })
	equalTexts(t, a.texts(a.id("folder/n.md")), "from another program")
}

func TestVersionsOfTheSameMillisecondKeepTheirOrder(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("n.md", "0")
	want := []string{}
	a.do(func(f *files) error {
		for i := range 9 {
			must0(t, f.keepVersion("n.md", []byte{'0' + byte(i)}, "x", true))
			want = append([]string{string('0' + rune(i))}, want...)
		}
		return nil
	})
	equalTexts(t, a.texts(a.id("n.md")), want...)
}

func TestStaleTextIsNotReplaced(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("n.md", "start")
	id := a.id("n.md")
	a.edit("n.md", "newer")
	if err := a.apply(id, "start", "start"); !errors.Is(err, cmdError("history.noteChanged")) {
		t.Fatal(err)
	}
	a.write("n.md", "by another program")
	if err := a.apply(id, "start", "newer"); !errors.Is(err, cmdError("history.noteChanged")) {
		t.Fatal(err)
	}
	a.expect(map[string]string{"n.md": "by another program"})
	a.delete("n.md")
	a.create("n.md", "another note")
	if err := a.apply(id, "start", "another note"); !errors.Is(err, errHistoryUnavailable) {
		t.Fatal(err)
	}
	a.expect(map[string]string{"n.md": "another note"})
}

func TestRestoredVersionMergesWithAnUnseenEdit(t *testing.T) {
	t.Parallel()
	a, b := newReplica(t, "a"), newReplica(t, "b")
	a.create("n.md", "original")
	settle(t, a, b)
	id := a.id("n.md")
	a.edit("n.md", "current")
	settle(t, a, b)

	var update []byte
	b.do(func(f *files) error {
		doc := must(docFromState(must(f.state("n.md"))))
		text := doc.GetText(textName)
		doc.Transact(func(txn *crdt.Transaction) { text.Insert(txn, len("current"), " + offline", nil) })
		update = doc.EncodeStateAsUpdate()
		return nil
	})
	must0(t, a.apply(id, "original", "current"))
	a.do(func(f *files) error { _, _, err := f.applyUpdate("n.md", update); return err })
	if got := a.tree()["n.md"]; !strings.Contains(got, "original") || !strings.Contains(got, "+ offline") {
		t.Fatalf("%q", got)
	}
	settle(t, a, b)
}

func TestADamagedVersionStopsNothing(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("n.md", "one")
	id := a.id("n.md")
	a.edit("n.md", "two")
	must0(t, a.apply(id, "three", "two"))
	list := a.versions(id)
	file := a.vault.files.versionFile(id, list[0].ID)
	must0(t, os.WriteFile(file, []byte(`{"version":1`), 0o600))
	a.restart()
	equalTexts(t, a.texts(id), "one")
	a.edit("n.md", "four")
	if err := a.vault.do(func(f *files) error { _, err := f.version(id, list[0].ID); return err }); err == nil {
		t.Fatal("a damaged version was read")
	}
	a.do(func(f *files) error { return f.saveRetention(retentionPolicy{VersionsDays: days(1)}) })
	if report := a.clean(nil, true, nowMs()+2*86_400_000); report.Protected != 1 {
		t.Fatalf("%+v", report)
	}
	if !exists(file) {
		t.Fatal("the damaged version was removed")
	}
	for _, id := range []string{"../../n", strings.Repeat("g", 64), ""} {
		if err := a.vault.do(func(f *files) error { _, err := f.version(id, id); return err }); err == nil {
			t.Fatal(id)
		}
	}
}

func TestVersionsStayOnThisDevice(t *testing.T) {
	t.Parallel()
	a, b := newReplica(t, "a"), newReplica(t, "b")
	a.create("n.md", "one")
	a.edit("n.md", "two")
	a.do(func(f *files) error { return f.saveRetention(retentionPolicy{TrashDays: days(5)}) })
	for path := range a.manifest() {
		if strings.Contains(path, "versions") || strings.Contains(path, "history") {
			t.Fatal(path)
		}
	}
	settle(t, a, b)
	if exists(filepath.Join(b.root(), ".lownotes", "versions")) {
		t.Fatal("versions travelled")
	}
	// What another device replaces here is kept here.
	b.edit("n.md", "from b")
	settle(t, a, b)
	id := a.id("n.md")
	a.do(func(f *files) error { delete(f.kept, id); return nil })
	equalTexts(t, a.texts(id), "one")
}

func TestSelectedTrashComesBackAlone(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("a.md", "text a")
	a.create("b.md", "text b")
	a.create("f/x/n.md", "inside")
	a.write("f/picture.png", "png")
	a.edit("a.md", "text a, edited")
	id := a.id("a.md")
	a.delete("a.md")
	a.delete("b.md")
	a.delete("f")
	a.create("a.md", "another")
	list := a.trashed()
	if len(list) != 3 || list[0].Path != "f" || !list[0].IsDir || list[0].Items != 3 || list[2].Path != "a.md" || list[2].Items != 1 {
		t.Fatalf("%+v", list)
	}
	read := func(e trashEntry) (text string, err error) {
		err = a.vault.do(func(f *files) (err error) { text, err = f.readTrash(e.RecordID, e.NoteID); return err })
		return text, err
	}
	if text := must(read(list[2])); text != "text a, edited" {
		t.Fatalf("%q", text)
	}
	if _, err := read(trashEntry{RecordID: list[1].RecordID, NoteID: list[2].NoteID}); !errors.Is(err, errHistoryUnavailable) {
		t.Fatal(err)
	}
	restore := func(e trashEntry) (item *restoredItem) {
		a.do(func(f *files) (err error) { item, err = f.restoreSelected(e.RecordID, e.NoteID, "a"); return err })
		return item
	}
	item := restore(list[2])
	if item.Path == "a.md" || a.id(item.Path) != id {
		t.Fatalf("%+v", item)
	}
	a.expect(map[string]string{"a.md": "another", item.Path: "text a, edited"})
	equalTexts(t, a.texts(id), "text a")
	restore(list[0])
	a.expect(map[string]string{"a.md": "another", item.Path: "text a, edited", "f/": "", "f/x/": "", "f/x/n.md": "inside", "f/picture.png": "png"})
	if left := a.trashed(); len(left) != 1 || left[0].Path != "b.md" {
		t.Fatalf("%+v", left)
	}
}

func TestDamagedTrashChangesNothing(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("f/n.md", "text")
	a.create("f/m.md", "text")
	id := a.id("f/n.md")
	a.delete("f")
	e := a.trashed()[0]
	state := savedState(a.vault.files.trash(e.RecordID), id)
	must0(t, os.WriteFile(state, []byte("damaged"), 0o600))
	before := len(must(a.vault.files.catalog()).Operations)
	for _, try := range []func(f *files) error{
		func(f *files) error { _, err := f.restoreSelected(e.RecordID, e.NoteID, "a"); return err },
		func(f *files) error { _, err := f.restoreLatest("a"); return err },
	} {
		if err := a.vault.do(try); !errors.Is(err, errHistoryUnavailable) {
			t.Fatal(err)
		}
	}
	if before != len(must(a.vault.files.catalog()).Operations) || string(must(os.ReadFile(state))) != "damaged" {
		t.Fatal("something changed")
	}
	a.create("other.md", "the vault still works")
	a.do(func(f *files) error { return f.saveRetention(retentionPolicy{TrashDays: days(1)}) })
	if report := a.clean(nil, true, nowMs()+2*86_400_000); report.Archives != 0 || report.Protected != 1 {
		t.Fatalf("%+v", report)
	}
}

func TestRetention(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("n.md", "original")
	id := a.id("n.md")
	a.edit("n.md", "edited")
	a.delete("n.md")
	now := nowMs()
	later, peers := now+2*86_400_000, []string{"away"}
	if report := a.clean(peers, true, later); report != (cleanupReport{}) {
		t.Fatalf("by default: %+v", report)
	}
	for _, wrong := range []uint32{0, 36_501} {
		if err := a.vault.do(func(f *files) error { return f.saveRetention(retentionPolicy{VersionsDays: &wrong}) }); !errors.Is(err, cmdError("history.invalidRetention")) {
			t.Fatal(err)
		}
	}
	a.do(func(f *files) error { return f.saveRetention(retentionPolicy{days(1), days(1)}) })
	a.restart()
	if report := a.clean(peers, true, now); report != (cleanupReport{}) {
		t.Fatalf("too early: %+v", report)
	}
	if report := a.clean(peers, false, later); report != (cleanupReport{Versions: 1, Protected: 1}) {
		t.Fatalf("a device does not know yet: %+v", report)
	}
	if len(a.versions(id)) != 1 || len(a.trashed()) != 1 {
		t.Fatal("a preview removed something")
	}
	a.do(func(f *files) error {
		return f.transact(func(c *catalog) (*catalog, error) { return c, c.acknowledge("away", c.operationIDs()) })
	})
	operations := len(must(a.vault.files.catalog()).Operations)
	if report := a.clean(peers, true, later); report != (cleanupReport{Versions: 1, Archives: 1}) {
		t.Fatalf("%+v", report)
	}
	if len(a.versions(id)) != 0 || len(a.trashed()) != 0 {
		t.Fatal("something stayed")
	}
	if !must(a.vault.files.entries())[id].deleted() || len(must(a.vault.files.catalog()).Operations) != operations {
		t.Fatal("the deletion was forgotten")
	}
}

func TestRetentionLeavesWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	must0(t, os.WriteFile(filepath.Join(outside, "important.bin"), []byte("keep"), 0o600))
	link := func(at string) {
		t.Helper()
		if runtime.GOOS == "windows" { // needs no permission, unlike a symbolic link
			if out, err := exec.Command("cmd", "/C", "mklink", "/J", at, outside).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			return
		}
		must0(t, os.Symlink(outside, at))
	}
	for name, spoil := range map[string]func(r *replica, record, versions string){
		"recovered file": func(_ *replica, record, _ string) {
			must0(t, os.MkdirAll(filepath.Join(record, "external"), 0o755))
		},
		"link in the trash": func(_ *replica, record, _ string) { link(filepath.Join(record, "link")) },
		"different text":    func(_ *replica, record, _ string) { spoilItem(t, record) },
		"damaged intent": func(_ *replica, record, _ string) {
			must0(t, os.WriteFile(filepath.Join(record, "intent.json"), nil, 0o600))
		},
		"link among versions": func(_ *replica, record, versions string) {
			must0(t, os.MkdirAll(filepath.Join(record, "external"), 0o755))
			must0(t, os.RemoveAll(versions))
			link(versions)
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newReplica(t, "a")
			a.create("n.md", "original")
			id := a.id("n.md")
			a.edit("n.md", "edited")
			a.delete("n.md")
			record := a.vault.files.trash(a.trashed()[0].RecordID)
			a.do(func(f *files) error {
				return f.saveRetention(retentionPolicy{TrashDays: days(1), VersionsDays: days(1)})
			})
			a.restart()
			spoil(a, record, filepath.Join(a.root(), ".lownotes", "versions", id))
			report := a.clean(nil, true, nowMs()+2*86_400_000)
			if report.Archives != 0 || report.Protected == 0 || !exists(record) {
				t.Fatalf("%+v", report)
			}
			if string(must(os.ReadFile(filepath.Join(outside, "important.bin")))) != "keep" {
				t.Fatal("a file outside the vault is gone")
			}
		})
	}
}

func spoilItem(t *testing.T, record string) {
	items := must(os.ReadDir(filepath.Join(record, "items")))
	must0(t, os.WriteFile(filepath.Join(record, "items", items[0].Name()), []byte("not reviewed"), 0o600))
}

func TestDamagedRetentionKeepsEverything(t *testing.T) {
	t.Parallel()
	a := newReplica(t, "a")
	a.create("n.md", "original")
	a.edit("n.md", "edited")
	must0(t, os.WriteFile(a.vault.files.path(retentionFile), []byte(`{"version":1,"policy":{"versions_days":0}}`), 0o600))
	if err := a.vault.do(func(f *files) error { _, err := f.cleanHistory(nil, true, nowMs()*2); return err }); err == nil {
		t.Fatal("damaged settings were used")
	}
	a.do(func(f *files) error {
		listing := must(f.history("n.md", "a"))
		if len(listing.Versions) != 1 || listing.Retention != (retentionPolicy{}) {
			t.Errorf("%+v", listing)
		}
		return f.saveRetention(retentionPolicy{VersionsDays: days(30)})
	})
	a.do(func(f *files) error {
		if got := must(f.retention()); got.VersionsDays == nil || *got.VersionsDays != 30 {
			t.Errorf("%+v", got)
		}
		return nil
	})
}

func TestHistoryCommands(t *testing.T) {
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	host := &fakeHost{}
	app := New(host)
	call(t, app, "create_vault", map[string]any{"pathStr": filepath.Join(t.TempDir(), "Vault"), "name": "V"})
	vault := app.settings.Vaults[0].ID
	call(t, app, "create_note", map[string]any{"path": "n.md", "title": "n"})
	call(t, app, "save_note", map[string]any{"path": "n.md", "content": "edited"})
	list := func(path any) map[string]any {
		return roundTrip(t, call(t, app, "history_list", map[string]any{"vaultId": vault, "path": path}))
	}
	listing := list("n.md")
	note := listing["note"].(map[string]any)
	version := listing["versions"].([]any)[0].(map[string]any)
	if note["content"] != "edited" || len(listing["trash"].([]any)) != 0 || listing["retention"].(map[string]any)["trash_days"] != nil {
		t.Fatalf("%v", listing)
	}
	args := map[string]any{"vaultId": vault, "noteId": note["note_id"], "versionId": version["id"], "expectedHash": note["hash"], "content": nil}
	old := roundTrip(t, call(t, app, "history_version", args))["content"].(string)
	if path := call(t, app, "history_apply", args); path != "n.md" {
		t.Fatal(path)
	}
	if got := list("n.md"); got["note"].(map[string]any)["content"] != old || len(got["versions"].([]any)) != 2 {
		t.Fatalf("%v", got)
	}
	if e := callErr(app, "history_apply", args); e != "history.noteChanged" {
		t.Fatal(e)
	}
	args["vaultId"] = "another"
	if e := callErr(app, "history_apply", args); e != "ai.vaultChanged" {
		t.Fatal(e)
	}
	call(t, app, "delete_item", map[string]any{"path": "n.md"})
	listing = list(nil)
	if listing["note"] != nil || len(listing["versions"].([]any)) != 0 {
		t.Fatalf("%v", listing)
	}
	trash := listing["trash"].([]any)[0].(map[string]any)
	args = map[string]any{"vaultId": vault, "recordId": trash["record_id"], "noteId": trash["note_id"]}
	if text := call(t, app, "history_trash_read", args); text != old {
		t.Fatal(text)
	}
	if restored := roundTrip(t, call(t, app, "history_trash_restore", args)); restored["path"] != "n.md" || restored["is_dir"] != false {
		t.Fatal(restored)
	}
	if e := callErr(app, "history_trash_restore", args); e != "history.unavailable" {
		t.Fatal(e)
	}
	call(t, app, "history_retention_save", map[string]any{"vaultId": vault, "policy": map[string]any{"versions_days": 30, "trash_days": nil}})
	if got := list("n.md")["retention"].(map[string]any); got["versions_days"] != 30.0 || got["trash_days"] != nil {
		t.Fatal(got)
	}
	report := roundTrip(t, call(t, app, "history_cleanup", map[string]any{"vaultId": vault, "apply": true}))
	if report["versions"] != 0.0 || report["archives"] != 0.0 || report["protected"] != 0.0 {
		t.Fatal(report)
	}
}
