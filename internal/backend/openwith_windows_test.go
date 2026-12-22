package backend

import (
	"os"
	"testing"

	"golang.org/x/sys/windows/registry"
)

func TestExplorerEntriesComeAndGo(t *testing.T) {
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	real, parent := classesKey, `Software\LowNotesTest-`+randomID()[:12]
	classesKey = parent + `\Classes`
	t.Cleanup(func() {
		classesKey = real
		for _, key := range []string{`\Classes\Directory\Background\shell`, `\Classes\Directory\Background`, `\Classes\Directory\shell`, `\Classes\Directory`,
			`\Classes\SystemFileAssociations\.md\shell`, `\Classes\SystemFileAssociations\.md`, `\Classes\SystemFileAssociations\.markdown\shell`,
			`\Classes\SystemFileAssociations\.markdown`, `\Classes\SystemFileAssociations`, `\Classes`, ``} {
			if err := registry.DeleteKey(registry.CURRENT_USER, parent+key); err != nil {
				t.Errorf("%s stays: %v", key, err)
			}
		}
	})
	read := func(path string) string {
		key, err := registry.OpenKey(registry.CURRENT_USER, classesKey+path, registry.QUERY_VALUE)
		if err != nil {
			return ""
		}
		defer key.Close()
		value, _, _ := key.GetStringValue("")
		return value
	}
	a := New(&fakeHost{})
	save := func(enabled bool, language string) {
		t.Helper()
		must0(t, asError(invoke(a, "save_context_menu", obj{"enabled": enabled, "language": language}, nil)))
		if a.settings.ContextMenu != enabled {
			t.Fatal("the setting was not saved")
		}
	}
	program := must(os.Executable())
	for _, language := range []string{"en-US", "pt-BR"} { // again, with another label
		save(true, language)
		for _, entry := range menuEntries {
			if label, command := read(entry[0]), read(entry[0]+`\command`); label != menuLabel(language) || command != `"`+program+`" "`+entry[1]+`"` {
				t.Errorf("%s: %q runs %s", entry[0], label, command)
			}
		}
	}
	for range 2 {
		save(false, "pt-BR")
		for _, entry := range menuEntries {
			if read(entry[0]) != "" || read(entry[0]+`\command`) != "" {
				t.Errorf("%s stays", entry[0])
			}
		}
	}
}
