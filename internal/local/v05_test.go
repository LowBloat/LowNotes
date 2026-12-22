package local

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestOnlyPublishedBuildsUseTheFoldersOfV05(t *testing.T) {
	previous := Published
	defer func() { Published = previous }()
	for _, name := range []string{"APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "HOME"} {
		t.Setenv(name, filepath.Join(t.TempDir(), name))
	}
	t.Setenv("LOWNOTES_CONFIG_DIR", "")
	Published = ""
	config, data := v05Folders()
	if ReplacesV05() || ConfigDir() == config || DataDir() != ConfigDir() {
		t.Errorf("a test build uses %s and %s", ConfigDir(), DataDir())
	}
	Published = "yes"
	if !ReplacesV05() || ConfigDir() != config || DataDir() != data {
		t.Errorf("a published build uses %s and %s", ConfigDir(), DataDir())
	}
	folder := t.TempDir()
	t.Setenv("LOWNOTES_CONFIG_DIR", folder)
	if ReplacesV05() || ConfigDir() != folder || DataDir() != folder {
		t.Errorf("a test uses %s and %s", ConfigDir(), DataDir())
	}
}

// As in the "directories" library of v0.5.
func TestFoldersOfV05(t *testing.T) {
	home := "/home/ana"
	if runtime.GOOS == "windows" {
		home = `C:\Users\ana`
	}
	other := filepath.Join(home, "other")
	none := func(string) string { return "" }
	all := func(string) string { return other }
	relative := func(string) string { return "other" }
	join := filepath.Join
	for _, test := range []struct {
		system       string
		env          func(string) string
		config, data string
	}{
		{"windows", none, join(home, "AppData/Roaming/lowbloat/lownotes/config"), join(home, "AppData/Local/lowbloat/lownotes/data")},
		{"windows", all, join(other, "lowbloat/lownotes/config"), join(other, "lowbloat/lownotes/data")},
		{"linux", none, join(home, ".config/lownotes"), join(home, ".local/share/lownotes")},
		{"linux", all, join(other, "lownotes"), join(other, "lownotes")},
		{"linux", relative, join(home, ".config/lownotes"), join(home, ".local/share/lownotes")},
		{"darwin", all, join(home, "Library/Application Support/dev.lowbloat.lownotes"), join(home, "Library/Application Support/dev.lowbloat.lownotes")},
	} {
		if config, data := foldersOf(test.system, test.env, home); config != test.config || data != test.data {
			t.Errorf("%s: %s and %s", test.system, config, data)
		}
	}
}
