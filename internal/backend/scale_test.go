package backend

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestLargeVault prints what synchronizing many notes costs, with
// LOWNOTES_SCALE notes on each side. It is no check.
func TestLargeVault(t *testing.T) {
	count, err := strconv.Atoi(os.Getenv("LOWNOTES_SCALE"))
	if err != nil {
		t.Skip("set LOWNOTES_SCALE")
	}
	a, b := newReplica(t, "a"), newReplica(t, "b")
	for _, r := range []*replica{a, b} {
		for i := range count {
			path := filepath.Join(r.vault.files.root, fmt.Sprintf("%s %d", r.device, i%20), fmt.Sprintf("note %d.md", i))
			_ = os.MkdirAll(filepath.Dir(path), 0o755)
			if err := os.WriteFile(path, fmt.Appendf(nil, "# %s %d\n\nText.\n", r.device, i), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	timed := func(what string, run func()) {
		start := time.Now()
		run()
		t.Logf("%-28s %v", what, time.Since(start).Round(time.Millisecond))
	}
	timed("find and list the notes", func() { must(a.Catalog()); _, _, _ = a.Manifest(); must(b.Catalog()); _, _, _ = b.Manifest() })
	timed("first synchronization", func() { synchronize(a, b) })
	timed("second", func() { synchronize(a, b) })
	timed("nothing to do", func() { synchronize(a, b) })
	text := "new\n"
	timed("create a note", func() {
		if err := a.vault.do(func(f *files) error { return f.createItem("new.md", &text, "a") }); err != nil {
			t.Fatal(err)
		}
	})
	timed("synchronize it", func() { synchronize(a, b) })
	timed("edit it", func() {
		_ = a.vault.do(func(f *files) error { _, _, err := f.replaceNote("new.md", "newer\n"); return err })
	})
}
