package backend

import (
	"bytes"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lownotes/internal/p2p"
)

// What a paired device sends is as untrusted as any input: it may be damaged,
// or come from a program that is not LowNotes.

const victimText = "text of the victim\n"

var _ p2p.Vault = (*syncedVault)(nil)

// victim is a vault with a note in a folder, a link and a picture, beside a file
// that no other device may reach.
func victim(t testing.TB) (v *syncedVault, noteID string) {
	t.Helper()
	outside := t.TempDir()
	root := filepath.Join(outside, "vault")
	must0(t, os.MkdirAll(filepath.Join(root, "folder"), 0o755))
	must0(t, os.WriteFile(filepath.Join(outside, "outside.md"), []byte("outside"), 0o644))
	must0(t, os.WriteFile(filepath.Join(root, "folder", "note.md"), []byte(victimText), 0o644))
	must0(t, os.WriteFile(filepath.Join(root, "other.md"), []byte("[[note]]\n"), 0o644))
	v = &syncedVault{app: &App{host: &fakeHost{}}, vault: newOpenVault(root), vaultID: "v", device: "victim"}
	_, err := v.Catalog()
	must0(t, err)
	must0(t, v.vault.do(func(f *files) error {
		entries, err := f.entries()
		noteID = findPath(entries, "folder/note.md").id
		return err
	}))
	return v, noteID
}

// unharmed checks that the vault still works, holds the text somewhere and
// nothing left it.
func (v *syncedVault) unharmed(t testing.TB) {
	t.Helper()
	if _, err := v.Catalog(); err != nil {
		t.Fatalf("the vault does not open any more: %v", err)
	}
	if _, _, err := v.Manifest(); err != nil {
		t.Fatalf("the vault does not list any more: %v", err)
	}
	root := v.vault.files.root
	entries, err := os.ReadDir(filepath.Dir(root))
	must0(t, err)
	if data, _ := os.ReadFile(filepath.Join(filepath.Dir(root), "outside.md")); len(entries) != 2 || string(data) != "outside" {
		t.Fatalf("something left the vault: %v", entries)
	}
	kept := false
	must0(t, filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && !kept {
			data, _ := os.ReadFile(path)
			kept = strings.Contains(string(data), strings.TrimSpace(victimText))
		}
		return err
	}))
	if !kept {
		t.Fatal("the text is gone")
	}
}

// damage changes bytes: as many inputs still make sense, it goes deep.
func damage(random *rand.Rand, data []byte) []byte {
	data = bytes.Clone(data)
	for range 1 + random.IntN(3) {
		at := random.IntN(len(data) + 1)
		switch random.IntN(5) {
		case 0: // a huge length
			data = slices.Insert(data, at, 0xff, 0xff, 0xff, 0xff, byte(random.IntN(128)))
		case 1:
			data = data[:at]
		case 2:
			data = slices.Insert(data, at, data[random.IntN(len(data)+1):]...)
		default:
			if at < len(data) {
				data[at] = byte(random.IntN(256))
			}
		}
		if len(data) == 0 {
			break
		}
	}
	return data
}

var hostileNames = []any{
	"..", "../outside.md", "a/b", `a\b`, "C:", "CON", ".lownotes", "", " ", "x.", "note.md:stream", "NOTE.MD", "note.md", "folder",
	strings.Repeat("x", 300), "\u202e", "\x00", -1, 1e300, uint64(1) << 63, nil, true, []any{}, map[string]any{},
}

// damageJSON changes values and moves them around, so the result still parses.
func damageJSON(random *rand.Rand, data []byte) []byte {
	var root any
	if json.Unmarshal(data, &root) != nil {
		panic("the original must be valid")
	}
	type place struct {
		get any
		set func(any)
	}
	for range 1 + random.IntN(3) {
		var places []place
		var visit func(value any)
		visit = func(value any) {
			switch value := value.(type) {
			case map[string]any:
				for _, key := range slices.Sorted(maps.Keys(value)) {
					places = append(places, place{value[key], func(v any) { value[key] = v }},
						place{key, func(v any) { // the name of a member
							moved := value[key]
							delete(value, key)
							if name, ok := v.(string); ok {
								value[name] = moved
							}
						}})
					visit(value[key])
				}
			case []any:
				for i := range value {
					places = append(places, place{value[i], func(v any) { value[i] = v }})
					visit(value[i])
				}
			}
		}
		visit(root)
		if len(places) == 0 {
			break
		}
		value := places[random.IntN(len(places))].get
		if random.IntN(2) == 0 {
			value = hostileNames[random.IntN(len(hostileNames))]
		}
		copied, _ := json.Marshal(value) // or a value could contain itself
		_ = json.Unmarshal(copied, &value)
		places[random.IntN(len(places))].set(value)
	}
	data, _ = json.Marshal(root)
	return data
}

// hostileRounds are the seeds to try: a few, or 250 from
// LOWNOTES_HOSTILE_FROM=n.
func hostileRounds() (from, count uint64) {
	if from, err := strconv.ParseUint(os.Getenv("LOWNOTES_HOSTILE_FROM"), 10, 64); err == nil {
		return from, 250
	}
	return 0, 60
}

// hostile gives each damaged input to a vault that has never seen one.
func hostile(t *testing.T, receive func(t *testing.T, random *rand.Rand, v *syncedVault, noteID string)) {
	from, count := hostileRounds()
	for seed := from; seed < from+count; seed++ {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			v, id := victim(t)
			receive(t, rand.New(rand.NewPCG(seed, 0)), v, id)
			v.unharmed(t)
			if elapsed := time.Since(start); elapsed > 30*time.Second {
				t.Errorf("took %v", elapsed)
			}
		})
	}
}

func TestDamagedHistories(t *testing.T) {
	hostile(t, func(t *testing.T, random *rand.Rand, v *syncedVault, id string) {
		const path = "folder/note.md"
		_, state, err := v.State(path)
		must0(t, err)
		if random.IntN(2) == 0 {
			doc, err := docFromState(state)
			must0(t, err)
			replaceText(doc, "edited there 🙂\n"+victimText)
			state = doc.EncodeStateAsUpdate()
		}
		state = damage(random, state)
		_ = v.Merge(id, path, state)
		_, _, _ = v.Write(id, stateRelative(path), encodeStateFile(path, state), random.IntN(2) == 0)
		_, _, _ = v.Write(id, stateRelative(path), damage(random, encodeStateFile(path, state)), random.IntN(2) == 0)
	})
}

func TestDamagedCatalogs(t *testing.T) {
	var accepted atomic.Int32
	t.Run("seed", func(t *testing.T) {
		hostile(t, func(t *testing.T, random *rand.Rand, v *syncedVault, _ string) {
			// What another device has after it changed the same vault.
			there, _ := victim(t)
			must0(t, there.vault.do(func(f *files) error {
				return inOrder(
					func() error { return f.renameItem("folder", "moved", "remote") },
					func() error { return f.deleteItem("other.md", "remote") },
					func() error { _, err := f.restoreLatest("remote"); return err },
				)
			}))
			raw, err := there.Catalog()
			must0(t, err)
			for range 4 {
				if _, _, err := v.MergeCatalog(damageJSON(random, raw)); err == nil {
					accepted.Add(1)
				}
			}
		})
	})
	if accepted.Load() == 0 {
		t.Error("no damaged catalog was plausible enough to test anything")
	}
}

func TestNamesThisSystemCannotHaveAreRefused(t *testing.T) {
	names := map[string]bool{"fine": true, "a?b": false, strings.Repeat("🙂", 200): false}
	for _, name := range []string{" ", "x.", "x ", "NUL"} {
		names[name] = runtime.GOOS != "windows"
	}
	for name, fine := range names {
		v, _ := victim(t)
		there, _ := victim(t)
		must0(t, there.vault.do(func(f *files) error { return f.renameItem("folder", "moved", "remote") }))
		raw, err := there.Catalog()
		must0(t, err)
		quoted, _ := json.Marshal(name)
		raw = []byte(strings.ReplaceAll(string(raw), `"moved"`, string(quoted)))
		if _, _, err := v.MergeCatalog(raw); (err == nil) != fine {
			t.Errorf("%q: %v", name, err)
		}
		v.unharmed(t)
	}
}

func TestDamagedLinks(t *testing.T) {
	hostile(t, func(t *testing.T, random *rand.Rand, v *syncedVault, _ string) {
		there, _ := victim(t)
		must0(t, there.vault.do(func(f *files) error {
			return f.applyLinks([]LinkOperation{{Source: "other.md", Target: "folder/note.md", Action: "add"}}, "manual")
		}))
		for _, path := range []string{linksFile, linkOperationsFile} {
			data, err := os.ReadFile(there.vault.files.path(path))
			must0(t, err)
			_, _, _ = v.Write("", path, damageJSON(random, data), false)
			_, _, _ = v.Write("", path, damage(random, data), false)
		}
		must0(t, v.vault.do(func(f *files) error { _, err := f.graph(); return err }))
	})
}

func TestReceivedPathsStayInTheVault(t *testing.T) {
	v, id := victim(t)
	for _, path := range []string{
		"../outside.md", "..\\outside.md", "folder/../../outside.md", "/outside.md", "C:/outside.md", "C:outside.md",
		".lownotes/catalog.json", ".lownotes/images/../../../outside.md", ".lownotes/images/..\\..\\..\\outside.md",
		".lownotes/crdt/../../../outside.bin", "note.md:stream", "NUL", "folder", "", ".",
	} {
		for _, identity := range []string{id, "", hashHex([]byte("unknown")), "../outside"} {
			if changed, _, err := v.Write(identity, path, []byte("hostile"), true); changed && err == nil {
				t.Errorf("wrote %q", path)
			}
			if err := v.Merge(identity, path, []byte("hostile")); err == nil {
				t.Errorf("merged %q", path)
			}
			_, _, _ = v.Write(identity, stateRelative(path), encodeStateFile(path, seedState(path, "hostile")), true)
		}
		if _, data, err := v.Read(path); err == nil && string(data) == "outside" {
			t.Errorf("read %q", path)
		}
	}
	v.unharmed(t)
}
