package backend

import (
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// "Open with LowNotes" in the file manager, and opening the folder or note
// LowNotes was launched with. Port of context_menu.rs: the entries are per user,
// the same as v0.5's, and off by default. macOS builds Finder's list from the
// app bundle, so the preference is hidden there.

// menuLabel falls back to English, as trayLabels does.
func menuLabel(language string) string {
	switch language {
	case "pt-BR":
		return "Abrir com LowNotes"
	case "es-ES":
		return "Abrir con LowNotes"
	}
	return "Open with LowNotes"
}

// trayLabels are the entries of the tray menu.
func trayLabels(language string) (open, quit string) {
	switch language {
	case "pt-BR":
		return "Abrir LowNotes", "Sair do LowNotes"
	case "es-ES":
		return "Abrir LowNotes", "Salir de LowNotes"
	}
	return "Open LowNotes", "Quit LowNotes"
}

// TrayLabels are for the language that was saved, until the interface tells the
// one it chose.
func (a *App) TrayLabels() (open, quit string) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return trayLabels(a.settings.Language)
}

// ClosesToTray tells whether closing the window only hides it.
func (a *App) ClosesToTray() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.settings.CloseToTray
}

// launcher is the program that the entries start: the AppImage file rather than
// its temporary mount.
func launcher() (string, error) {
	if image := os.Getenv("APPIMAGE"); runtime.GOOS == "linux" && image != "" {
		if info, err := os.Stat(image); err == nil && info.Mode().IsRegular() {
			return image, nil
		}
	}
	return os.Executable()
}

// setMenuEntries adds or removes the entries. Adding again refreshes the label
// and the program, which moves with a portable copy.
func setMenuEntries(enabled bool, language string) error {
	if !enabled {
		return removeMenuEntries()
	}
	program, err := launcher()
	if err != nil {
		return err
	}
	return addMenuEntries(program, menuLabel(language))
}

// OpenRequest is a folder or note to show.
type OpenRequest struct {
	VaultPath string  `json:"vault_path"`
	NotePath  *string `json:"note_path"` // relative to the vault
	// KnownVault is false for a folder that is no vault yet: the interface asks.
	KnownVault bool `json:"known_vault"`
}

// Launched keeps the folder or note of a launch, of this process or of one that
// found it running, until the interface takes it.
func (a *App) Launched(args []string, folder string) {
	if path := requestedPath(args, folder); path != "" {
		a.requested.Store(&path)
		a.host.Emit("app:open-request", nil)
	}
}

// requestedPath is the first argument after the program that names an existing
// folder or Markdown file.
func requestedPath(args []string, folder string) string {
	for _, arg := range args[min(1, len(args)):] {
		if arg == "" || strings.HasPrefix(arg, "-") {
			continue
		}
		if !filepath.IsAbs(arg) {
			arg = filepath.Join(folder, arg)
		}
		if info, err := os.Stat(arg); err == nil && (info.IsDir() || info.Mode().IsRegular() && isMarkdown(arg)) {
			return arg
		}
	}
	return ""
}

// openRequest finds the vault that contains a path. Inside a known vault it is
// that one, so that no vault is made inside another; otherwise the folder, or
// the one of the note, is proposed.
func openRequest(path string, vaults []VaultConfig) *OpenRequest {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil
	}
	var found *OpenRequest
	inside := ""
	for _, vault := range vaults {
		root, err := filepath.EvalSymlinks(vault.Path)
		if err != nil {
			continue
		}
		relative, err := filepath.Rel(root, target)
		if err != nil || !filepath.IsLocal(relative) || found != nil && len(relative) >= len(inside) {
			continue
		}
		found, inside = &OpenRequest{VaultPath: vault.Path, KnownVault: true}, relative
	}
	if found != nil {
		if !info.IsDir() {
			note := filepath.ToSlash(inside)
			found.NotePath = &note
		}
		return found
	}
	if info.IsDir() {
		return &OpenRequest{VaultPath: path}
	}
	note := filepath.Base(path)
	return &OpenRequest{VaultPath: filepath.Dir(path), NotePath: &note}
}

var shellCommands = map[string]handler{
	"set_tray_language": cmd(func(a *App, args struct{ Language string }) (any, error) {
		a.host.SetTrayLabels(trayLabels(args.Language))
		a.mu.RLock()
		enabled := a.settings.ContextMenu
		a.mu.RUnlock()
		if enabled && menuSupported {
			go func() {
				if err := setMenuEntries(true, args.Language); err != nil {
					slog.Warn("could not refresh the file manager entries", "error", err)
				}
			}()
		}
		return nil, nil
	}),
	"context_menu_supported": value(menuSupported),
	"save_context_menu": cmd(func(a *App, args struct {
		Enabled  bool
		Language string
	}) (any, error) {
		if err := setMenuEntries(args.Enabled, args.Language); err != nil {
			slog.Warn("could not update the file manager entries", "error", err)
			return nil, cmdError("errors.contextMenu")
		}
		previous := false
		_, err := a.update(func(s *AppSettings) error {
			previous, s.ContextMenu = s.ContextMenu, args.Enabled
			return nil
		})
		if err != nil {
			_ = setMenuEntries(previous, args.Language)
		}
		return nil, err
	}),
	"take_open_request": cmd(func(a *App, _ struct{}) (any, error) {
		path := a.requested.Swap(nil)
		if path == nil {
			return nil, nil
		}
		a.mu.RLock()
		vaults := a.settings.clone().Vaults
		a.mu.RUnlock()
		if request := openRequest(*path, vaults); request != nil {
			return request, nil
		}
		return nil, nil
	}),
}

// desktopEntry is a hidden entry that offers LowNotes for folders and notes.
func desktopEntry(program, label string) string {
	return "[Desktop Entry]\nType=Application\nName=LowNotes\nComment=" + label + "\nExec=" + execArgument(program) +
		" %f\nIcon=lownotes\nTerminal=false\nNoDisplay=true\nMimeType=inode/directory;text/markdown;text/x-markdown;\n"
}

// execArgument quotes a path for "Exec=": some characters are escaped inside the
// quotes, and then every backslash again, as in any string of the file.
func execArgument(path string) string {
	quoted := strings.NewReplacer(`"`, `\"`, "`", "\\`", `$`, `\$`, `\`, `\\`, `%`, `%%`).Replace(path)
	return strings.ReplaceAll(`"`+quoted+`"`, `\`, `\\`)
}
