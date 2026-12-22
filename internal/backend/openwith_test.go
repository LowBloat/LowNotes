package backend

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLaunchArgumentsNameFoldersAndNotes(t *testing.T) {
	folder := t.TempDir()
	must0(t, os.WriteFile(filepath.Join(folder, "note.md"), []byte("# Note"), 0o600))
	must0(t, os.WriteFile(filepath.Join(folder, "image.png"), nil, 0o600))
	for args, want := range map[string]string{
		"lownotes note.md": filepath.Join(folder, "note.md"), "lownotes --flag .": folder, "lownotes image.png": "",
		"lownotes missing.md": "", "lownotes": "", "": "", "lownotes image.png note.md": filepath.Join(folder, "note.md"),
		"lownotes|" + filepath.Join(folder, "note.md"): filepath.Join(folder, "note.md"),
	} {
		list := strings.Fields(args)
		if strings.Contains(args, "|") {
			list = strings.Split(args, "|")
		}
		if got := requestedPath(list, folder); got != want {
			t.Errorf("%q: %q instead of %q", args, got, want)
		}
	}
}

func TestALaunchOpensTheVaultThatHasTheNote(t *testing.T) {
	a, _, _ := onlineApp(t)
	root := must(a.activeRoot())
	inner, outside := filepath.Join(root, "Projects", "inner"), t.TempDir()
	write(t, a, "Projects/Ideas/plan.md", "x")
	write(t, a, "Projects/inner/a.md", "x")
	must0(t, os.WriteFile(filepath.Join(outside, "loose.md"), nil, 0o600))
	must0(t, os.MkdirAll(root+"-old", 0o755))
	t.Cleanup(func() { _ = os.Remove(root + "-old") })
	a.settings.Vaults = append(a.settings.Vaults, VaultConfig{ID: "inner", Path: inner})

	note := func(path string) *string { return &path }
	for path, want := range map[string]OpenRequest{
		filepath.Join(root, "Projects/Ideas/plan.md"): {root, note("Projects/Ideas/plan.md"), true},
		filepath.Join(root, "Projects/Ideas"):         {root, nil, true},
		root:                                          {root, nil, true},
		filepath.Join(inner, "a.md"):                  {inner, note("a.md"), true}, // the innermost
		filepath.Join(outside, "loose.md"):            {outside, note("loose.md"), false},
		outside:                                       {outside, nil, false},
		root + "-old":                                 {root + "-old", nil, false}, // only looks like it
	} {
		a.Launched([]string{"lownotes", path}, outside)
		var got *OpenRequest
		must0(t, asError(invoke(a, "take_open_request", nil, &got)))
		if got == nil || got.VaultPath != want.VaultPath || got.KnownVault != want.KnownVault ||
			(got.NotePath == nil) != (want.NotePath == nil) || got.NotePath != nil && *got.NotePath != *want.NotePath {
			t.Errorf("%s: %+v", path, got)
		}
		must0(t, asError(invoke(a, "take_open_request", nil, &got)))
		if got != nil {
			t.Errorf("%s was opened twice", path)
		}
	}
}

func TestTrayFollowsTheLanguage(t *testing.T) {
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	host := &fakeHost{}
	a := New(host)
	for language, want := range map[string]string{"pt-BR": "Abrir LowNotes|Sair do LowNotes", "es-ES": "Abrir LowNotes|Salir de LowNotes", "": "Open LowNotes|Quit LowNotes"} {
		must0(t, asError(invoke(a, "set_tray_language", obj{"language": language}, nil)))
		if host.tray != want {
			t.Errorf("%q: %s", language, host.tray)
		}
	}
	if !a.ClosesToTray() {
		t.Error("closing does not keep it in the tray by default")
	}
	must0(t, asError(invoke(a, "save_close_to_tray", obj{"closeToTray": false}, nil)))
	if a.ClosesToTray() {
		t.Error("the setting is ignored")
	}
}

func TestDesktopEntry(t *testing.T) {
	for path, want := range map[string]string{
		"/opt/Low Notes/lownotes": `"/opt/Low Notes/lownotes"`, "/a/$b`c\"d": `"/a/\\$b\\` + "`" + `c\\"d"`, `/a\b`: `"/a\\\\b"`, "/100%/x": `"/100%%/x"`,
	} {
		if got := execArgument(path); got != want {
			t.Errorf("%s: %s", path, got)
		}
	}
	entry := desktopEntry("/opt/LowNotes.AppImage", "Open with LowNotes")
	for _, line := range []string{"Exec=\"/opt/LowNotes.AppImage\" %f\n", "NoDisplay=true\n", "MimeType=inode/directory;text/markdown;text/x-markdown;\n"} {
		if !strings.Contains(entry, line) {
			t.Errorf("no %q in %s", line, entry)
		}
	}
}
