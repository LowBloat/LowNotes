package backend

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheOldDefaultThemeGivesWayOnce(t *testing.T) {
	folder := t.TempDir()
	t.Setenv("LOWNOTES_CONFIG_DIR", folder)
	active := func() string { return loadSettings().ThemePalettes.ActivePaletteID }
	if active() != defaultPalette {
		t.Error("a new installation has another theme")
	}
	for saved, want := range map[string]string{
		`{"theme_palettes":{"active_palette_id":"lowbloat","custom_palettes":[]}}`: defaultPalette,
		`{"theme_palettes":{"active_palette_id":"megumin","custom_palettes":[]}}`:  "megumin",
		`{}`: defaultPalette,
	} {
		must0(t, os.MkdirAll(filepath.Dir(settingsFile()), 0o700))
		must0(t, os.WriteFile(settingsFile(), []byte(saved), 0o600))
		if got := active(); got != want {
			t.Errorf("%s became %s", saved, got)
		}
	}
	app := New(&fakeHost{})
	if _, err := app.Invoke("save_theme_palettes", []byte(`{"themePalettes":{"active_palette_id":"lowbloat","custom_palettes":[]}}`)); err != nil {
		t.Fatal(err)
	}
	if active() != "lowbloat" {
		t.Error("LowBloat was chosen, and is gone")
	}
}
