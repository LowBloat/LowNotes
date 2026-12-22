package backend

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"lownotes/internal/diagnostics"
	"lownotes/internal/local"
	"lownotes/internal/p2p"
)

// Host is what the backend needs from the desktop runtime.
type Host interface {
	Emit(name string, data any)
	WindowPainted(background string)
	PickFolder(title string) (string, error)
	// PickSave asks where to save a file; label names the only type offered.
	PickSave(name, label, extension string) (string, error)
	OpenURL(url string) error
	SetTrayLabels(open, quit string)
	// SetMenuBar shows the menus on macOS. The chosen entry goes to the page as the
	// event "app:menu", with its ID.
	SetMenuBar(menus []MenuEntry)
	// ShowWindow brings the window to the front, also from the tray.
	ShowWindow()
	Quit()
	Relaunch()
}

// MenuEntry is an entry of the menu bar, or a menu with entries.
type MenuEntry struct {
	ID       string      `json:"id"`
	Label    string      `json:"label"`
	Role     string      `json:"role"` // of a standard entry, which macOS runs
	Shortcut string      `json:"shortcut"`
	Disabled bool        `json:"disabled"`
	Checked  *bool       `json:"checked"` // nil when it has no mark
	Entries  []MenuEntry `json:"entries"`
}

type App struct {
	mu       sync.RWMutex // guards settings
	settings AppSettings
	host     Host

	vaultsMu sync.Mutex
	vaults   map[string]*openVault // by folder

	exports exportTargets

	requested atomic.Pointer[string] // see Launched

	web      *http.Client // for the assistant; nil is the default one
	searches atomic.Uint32

	mcp mcpService

	updates foundUpdates

	failures sync.Map // the last one of each command

	netMu   sync.Mutex // serializes network restarts; taken before mu
	bind    p2p.BindFunc
	network atomic.Pointer[p2p.Service]
}

func New(host Host) *App {
	return &App{settings: loadSettings(), host: host, vaults: map[string]*openVault{}}
}

type initialState struct {
	Settings    AppSettings   `json:"settings"`
	ActiveVault *VaultConfig  `json:"active_vault"`
	Items       []VaultItem   `json:"items"`
	PairInfo    *p2p.PairInfo `json:"pair_info"`
}

type handler func(a *App, raw json.RawMessage) (any, error)

func decode[T any](raw json.RawMessage) (T, error) {
	var value T
	if len(raw) == 0 || string(raw) == "null" {
		return value, nil
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return value, fmt.Errorf("invalid arguments: %v", err)
	}
	return value, nil
}

// cmd adapts a typed handler: args arrive as the camelCase object api.ts sends.
func cmd[T any](run func(a *App, args T) (any, error)) handler {
	return func(a *App, raw json.RawMessage) (any, error) {
		args, err := decode[T](raw)
		if err != nil {
			return nil, err
		}
		return run(a, args)
	}
}

func value(v any) handler { return func(*App, json.RawMessage) (any, error) { return v, nil } }

// Invoke runs one interface command by name.
func (a *App) Invoke(name string, raw json.RawMessage) (any, error) {
	run, ok := commands[name]
	if !ok {
		return nil, fmt.Errorf("unknown command %s", name)
	}
	result, err := run(a, raw)
	a.logFailure(name, err)
	return result, wrap(err)
}

// logFailure writes why a command failed, once while it goes on failing the same
// way: looking for updates without a network is tried every minute.
func (a *App) logFailure(command string, err error) {
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	if last, _ := a.failures.Swap(command, reason); err != nil && last != reason {
		slog.Warn("a command failed", "command", command, "error", err)
	}
}

// open returns the one object that may touch a vault's files.
func (a *App) open(root, id string) *openVault {
	a.vaultsMu.Lock()
	defer a.vaultsMu.Unlock()
	root = filepath.Clean(root)
	if a.vaults[root] == nil {
		v := newOpenVault(root)
		v.files.rewrote = func(path string, state []byte) { a.emitCrdt(v.id.Load().(string), path, state) }
		a.vaults[root] = v
	}
	a.vaults[root].id.Store(id)
	return a.vaults[root]
}

// active is the open vault, and this device's id in its history.
type activeVault struct {
	*openVault
	id, device string
}

func (a *App) active() (activeVault, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	vault := a.settings.activeVault()
	if vault == nil {
		return activeVault{}, cmdError("errors.noActiveVault")
	}
	device := "local"
	if secret, err := p2p.DecodeSecretKey(vault.SecretKey); err == nil {
		device = p2p.EndpointID(secret)
	}
	return activeVault{a.open(vault.Path, vault.ID), vault.ID, device}, nil
}

// inVault adapts a command that changes or reads the active vault.
func inVault[T any](run func(a *App, v activeVault, f *files, args T) (any, error)) handler {
	return cmd(func(a *App, args T) (any, error) {
		v, err := a.active()
		if err != nil {
			return nil, err
		}
		var result any
		err = v.do(func(f *files) (err error) {
			result, err = run(a, v, f, args)
			return err
		})
		return result, err
	})
}

// inNamedVault is inVault for a command that says which vault it is for: the
// user may have opened another one meanwhile.
func inNamedVault[T any](run func(a *App, v activeVault, f *files, args T) (any, error)) handler {
	return func(a *App, raw json.RawMessage) (any, error) {
		named, err := decode[struct{ VaultID string }](raw)
		if err != nil {
			return nil, err
		}
		return inVault(func(a *App, v activeVault, f *files, args T) (any, error) {
			if v.id != named.VaultID {
				return nil, cmdError("ai.vaultChanged")
			}
			return run(a, v, f, args)
		})(a, raw)
	}
}

// restructure is inVault for a change that other devices learn by
// synchronizing.
func restructure[T any](run func(a *App, f *files, device string, args T) (any, error)) handler {
	return inVault(func(a *App, v activeVault, f *files, args T) (any, error) {
		result, err := run(a, f, v.device, args)
		if err == nil {
			a.syncNow(v.id)
		}
		return result, err
	})
}

func (a *App) activeRoot() (string, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	vault := a.settings.activeVault()
	if vault == nil {
		return "", cmdError("errors.noActiveVault")
	}
	return vault.Path, nil
}

func (a *App) initialState() (any, error) {
	a.mu.RLock()
	settings := a.settings.forFrontend()
	var active *VaultConfig
	if vault := a.settings.activeVault(); vault != nil {
		public := vault.forFrontend()
		active = &public
	}
	a.mu.RUnlock()
	items := []VaultItem{}
	if active != nil {
		var err error
		if items, err = a.open(active.Path, active.ID).itemsForPage(); err != nil {
			return nil, err
		}
	}
	return initialState{Settings: settings, ActiveVault: active, Items: items, PairInfo: a.pairInfo()}, nil
}

// update changes settings under the lock and saves them; on failure the
// previous settings stay in memory.
func (a *App) update(change func(s *AppSettings) error) (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	previous := a.settings.clone()
	err := change(&a.settings)
	if err == nil {
		err = a.settings.save()
	}
	if err != nil {
		a.settings = previous
		return nil, err
	}
	return nil, nil
}

func setting[T any](apply func(s *AppSettings, v T)) handler {
	return func(a *App, raw json.RawMessage) (any, error) {
		var args map[string]T
		if err := json.Unmarshal(raw, &args); err != nil || len(args) != 1 {
			return nil, fmt.Errorf("invalid arguments")
		}
		for _, v := range args {
			return a.update(func(s *AppSettings) error { apply(s, v); return nil })
		}
		return nil, nil
	}
}

// showInFileManager opens a folder, or the folder of a file with it selected
// where the system can.
func showInFileManager(system, path string, isFile bool) *exec.Cmd {
	switch {
	case system == "windows" && isFile:
		return exec.Command("explorer", "/select,", path)
	case system == "windows":
		return exec.Command("explorer", path)
	case system == "darwin" && isFile:
		return exec.Command("open", "-R", path)
	case system == "darwin":
		return exec.Command("open", path)
	case isFile:
		path = filepath.Dir(path)
	}
	open := exec.Command("xdg-open", path)
	open.Env = local.SystemEnvironment()
	return open
}

func (a *App) emitCrdt(vaultID, path string, state []byte) {
	a.host.Emit("p2p:crdt-update", map[string]any{
		"type": "RemoteCrdtUpdate", "vault_id": vaultID, "note_path": path, "update": p2p.Numbers(state),
	})
}

func benchOut() string { return os.Getenv("LOWNOTES_BENCH_OUT") }

// FilesPrefix begins the addresses that Files answers.
const FilesPrefix = "/lownotes-"

// Files serves the page what is made of bytes. Invoke would carry them as text.
func (a *App) Files() http.Handler {
	routes := http.NewServeMux()
	a.serveImages(routes)
	a.serveExports(routes)
	return routes
}

// reply answers with a text, or with an error as Invoke would.
func reply(w http.ResponseWriter, text string, err error) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		text = err.Error()
	}
	_, _ = io.WriteString(w, text)
}

// readNote returns the text of a note, its collaborative state and its id, which
// is empty while there is no catalog: the note is known by its path then.
func (f *files) readNote(path string) (text string, state []byte, id optional, err error) {
	if state, err = f.state(path); err != nil {
		return "", nil, "", err
	}
	entries, err := f.entries()
	if err != nil {
		return "", nil, "", err
	}
	if e := findPath(entries, path); e != nil {
		id = optional(e.id)
	}
	return textOf(f.docs[path]), state, id, nil
}

var commands map[string]handler

func init() {
	commands = map[string]handler{
		// Window and shell.
		"set_menu_bar": cmd(func(a *App, args struct{ Menus []MenuEntry }) (any, error) {
			a.host.SetMenuBar(args.Menus)
			return nil, nil
		}),
		"window_painted": cmd(func(a *App, args struct{ Background string }) (any, error) {
			a.host.WindowPainted(args.Background)
			return nil, nil
		}),
		"dialog_pick_folder": cmd(func(a *App, args struct{ Title string }) (any, error) {
			path, err := a.host.PickFolder(args.Title)
			if err != nil || path == "" {
				return nil, err
			}
			return path, nil
		}),
		"open_url":     cmd(func(a *App, args struct{ URL string }) (any, error) { return nil, a.host.OpenURL(args.URL) }),
		"app_exit":     cmd(func(a *App, _ struct{}) (any, error) { a.host.Quit(); return nil, nil }),
		"app_relaunch": cmd(func(a *App, _ struct{}) (any, error) { a.host.Relaunch(); return nil, nil }),
		"show_in_folder": cmd(func(a *App, args struct{ VaultID, Path string }) (any, error) {
			a.mu.RLock()
			var root string
			for _, v := range a.settings.Vaults {
				if v.ID == args.VaultID {
					root = v.Path
				}
			}
			a.mu.RUnlock()
			if root == "" {
				return nil, cmdError("errors.vaultNotFound")
			}
			if args.Path == "" {
				return nil, showInFileManager(runtime.GOOS, root, false).Start()
			}
			target, err := safeJoin(root, args.Path)
			if err != nil {
				return nil, err
			}
			return nil, showInFileManager(runtime.GOOS, target, true).Start()
		}),
		"open_log_folder": cmd(func(a *App, _ struct{}) (any, error) {
			if err := os.MkdirAll(diagnostics.Folder(), 0o700); err != nil {
				return nil, err
			}
			return nil, showInFileManager(runtime.GOOS, diagnostics.Folder(), false).Start()
		}),

		// Bench harness.
		"bench_config": cmd(func(a *App, _ struct{}) (any, error) {
			if benchOut() == "" {
				return nil, nil
			}
			delay, err := strconv.Atoi(os.Getenv("LOWNOTES_BENCH_DELAY_MS"))
			if err != nil {
				delay = 1500
			}
			return map[string]any{"runtime": "go-wails", "delay_ms": delay}, nil
		}),
		"bench_report": cmd(func(a *App, args struct{ Report string }) (any, error) {
			if benchOut() == "" {
				return nil, cmdError("bench disabled")
			}
			return nil, os.WriteFile(benchOut(), []byte(args.Report), 0o644)
		}),

		// Vaults.
		"get_app_state": cmd(func(a *App, _ struct{}) (any, error) { return a.initialState() }),
		"retry_credentials": cmd(func(a *App, _ struct{}) (any, error) {
			a.mu.Lock()
			a.settings.hydrate()
			locked := a.settings.CredentialError
			public := a.settings.forFrontend()
			a.mu.Unlock()
			if locked != "" {
				return nil, cmdError(locked)
			}
			a.restartNetwork()
			return public, nil
		}),
		"select_vault": cmd(func(a *App, args struct{ PathStr string }) (any, error) {
			if info, err := os.Stat(args.PathStr); err != nil || !info.IsDir() {
				return nil, cmdError("errors.invalidFolderPath")
			}
			if _, err := a.update(func(s *AppSettings) error {
				id := ""
				for _, v := range s.Vaults {
					if filepath.Clean(v.Path) == filepath.Clean(args.PathStr) {
						id = v.ID
					}
				}
				if id == "" {
					id = newVaultID()
					s.Vaults = append(s.Vaults, VaultConfig{ID: id, Name: vaultName(args.PathStr, ""), Path: args.PathStr,
						Peers: []PeerConfig{}, CollapsedFolders: []string{}})
				}
				s.ActiveVaultID = &id
				return nil
			}); err != nil {
				return nil, err
			}
			a.restartNetwork()
			return a.initialState()
		}),
		"create_vault": cmd(func(a *App, args struct {
			PathStr string
			Name    *string
		}) (any, error) {
			if err := os.MkdirAll(args.PathStr, 0o755); err != nil {
				return nil, err
			}
			name := ""
			if args.Name != nil {
				name = *args.Name
			}
			if _, err := a.update(func(s *AppSettings) error {
				id := newVaultID()
				s.Vaults = append(s.Vaults, VaultConfig{ID: id, Name: vaultName(args.PathStr, name), Path: args.PathStr,
					Peers: []PeerConfig{}, CollapsedFolders: []string{}})
				s.ActiveVaultID = &id
				return nil
			}); err != nil {
				return nil, err
			}
			a.restartNetwork()
			return a.initialState()
		}),
		"forget_vault": cmd(func(a *App, args struct{ VaultID string }) (any, error) {
			if _, err := a.update(func(s *AppSettings) error {
				for i, v := range s.Vaults {
					if v.ID == args.VaultID {
						s.Vaults = append(s.Vaults[:i], s.Vaults[i+1:]...)
						if s.ActiveVaultID != nil && *s.ActiveVaultID == args.VaultID {
							s.ActiveVaultID = nil
							if len(s.Vaults) > 0 {
								s.ActiveVaultID = &s.Vaults[0].ID
							}
						}
						return nil
					}
				}
				return cmdError("errors.vaultNotFound")
			}); err != nil {
				return nil, err
			}
			a.restartNetwork()
			return a.initialState()
		}),
		"save_collapsed_folders": cmd(func(a *App, args struct {
			VaultID string
			Folders []string
		}) (any, error) {
			return a.update(func(s *AppSettings) error {
				for i := range s.Vaults {
					if s.Vaults[i].ID == args.VaultID {
						kept := []string{}
						seen := map[string]bool{}
						for _, folder := range args.Folders {
							target, err := safeJoin(s.Vaults[i].Path, folder)
							if info, statErr := os.Stat(target); err == nil && statErr == nil && info.IsDir() && !seen[folder] {
								seen[folder] = true
								kept = append(kept, folder)
							}
						}
						s.Vaults[i].CollapsedFolders = kept
						return nil
					}
				}
				return cmdError("errors.vaultNotFound")
			})
		}),

		// Notes.
		"list_notes": cmd(func(a *App, _ struct{}) (any, error) {
			v, err := a.active()
			if err != nil {
				return nil, err
			}
			return v.itemsForPage()
		}),
		"read_note": inVault(func(a *App, _ activeVault, f *files, args struct{ Path string }) (any, error) {
			text, state, id, err := f.readNote(cleanRel(args.Path))
			if err != nil {
				return nil, err
			}
			f.reading = cleanRel(args.Path)
			return map[string]any{
				"content": text, "crdt_update_base64": base64.RawURLEncoding.EncodeToString(state), "note_id": id,
			}, nil
		}),
		"save_note": inVault(func(a *App, v activeVault, f *files, args struct{ Path, Content string }) (any, error) {
			path := cleanRel(args.Path)
			state, changed, err := f.replaceNote(path, args.Content)
			if err == nil && changed {
				a.emitCrdt(v.id, path, state)
				a.broadcastNote(v.id, path)
			}
			return nil, err
		}),
		"crdt_apply_client_update": inVault(func(a *App, v activeVault, f *files, args struct {
			NotePath       string
			UpdateBase64   string
			VaultID        *string
			NoteID         *string
			RecoveryUpdate bool
		}) (any, error) {
			update, err := base64.RawURLEncoding.DecodeString(args.UpdateBase64)
			if err != nil {
				return nil, cmdError("errors.invalidBase64")
			}
			if args.VaultID != nil && *args.VaultID != "" && *args.VaultID != v.id {
				return nil, cmdError("ai.vaultChanged")
			}
			if args.NoteID == nil || *args.NoteID == "" {
				path := cleanRel(args.NotePath)
				_, changed, err := f.applyUpdate(path, update)
				if err == nil && changed {
					a.broadcastNote(v.id, path)
				}
				return nil, err
			}
			r, err := f.applyEditor(*args.NoteID, cleanRel(args.NotePath), update, args.RecoveryUpdate)
			switch {
			case err != nil:
			case r.copy != "":
				a.host.Emit("p2p:conflict", p2p.Event{Type: "Conflict", NotePath: r.note, ConflictPath: r.copy})
				a.syncNow(v.id)
			case r.changed:
				a.broadcastNote(v.id, r.note)
			}
			return nil, err
		}),
		"create_note": restructure(func(a *App, f *files, device string, args struct {
			Path  string
			Title *string
		}) (any, error) {
			a.mu.RLock()
			content := defaultNoteContent(a.settings.Language)
			a.mu.RUnlock()
			if args.Title != nil {
				content = "# " + *args.Title + "\n\n"
			}
			path := notePath(args.Path)
			err := f.createItem(path, &content, device)
			if err == nil {
				a.linkNewNote(path)
			}
			return path, err
		}),
		"duplicate_note": restructure(func(a *App, f *files, device string, args struct{ Path, NewPath string }) (any, error) {
			content, err := readNoteFile(f.root, args.Path)
			if err != nil {
				return nil, err
			}
			path := notePath(args.NewPath)
			return path, f.createItem(path, &content, device)
		}),
		"create_folder": restructure(func(a *App, f *files, device string, args struct{ Path string }) (any, error) {
			return nil, f.createItem(cleanRel(args.Path), nil, device)
		}),
		"rename_item": restructure(func(a *App, f *files, device string, args struct{ OldPath, NewPath string }) (any, error) {
			return nil, f.renameItem(cleanRel(args.OldPath), cleanRel(args.NewPath), device)
		}),
		"delete_item": restructure(func(a *App, f *files, device string, args struct{ Path string }) (any, error) {
			return nil, f.deleteItem(cleanRel(args.Path), device)
		}),
		"undo_last_delete": restructure(func(a *App, f *files, device string, _ struct{}) (any, error) {
			item, err := f.restoreLatest(device)
			if item == nil {
				return nil, err
			}
			return item, err
		}),

		// Links.
		"links_get": inVault(func(a *App, _ activeVault, f *files, _ struct{}) (any, error) { return f.graph() }),
		"links_apply": restructure(func(a *App, f *files, _ string, args struct {
			Operations []LinkOperation
			Origin     string
		}) (any, error) {
			return nil, f.applyLinks(args.Operations, cmp.Or(args.Origin, originManual))
		}),
		"take_recovery_notices": cmd(func(a *App, _ struct{}) (any, error) { return takeNotices(), nil }),

		// Preferences.
		"save_theme": setting(func(s *AppSettings, v string) { s.Theme = v }),
		"save_theme_palettes": setting(func(s *AppSettings, v ThemePalettesSettings) {
			v.LogoDefaultApplied = true // the interface does not know of it
			s.ThemePalettes = v
		}),
		"save_view_mode":     setting(func(s *AppSettings, v string) { s.ViewMode = v }),
		"save_line_wrapping": setting(func(s *AppSettings, v bool) { s.LineWrapping = v }),
		"save_remote_images": setting(func(s *AppSettings, v bool) { s.LoadRemoteImages = v }),
		"save_language":      setting(func(s *AppSettings, v string) { s.Language = v }),
		"save_close_to_tray": setting(func(s *AppSettings, v bool) { s.CloseToTray = v }),
		"save_update_prefs": cmd(func(a *App, args struct {
			UpdateCheck    bool
			SkippedVersion string
		}) (any, error) {
			return a.update(func(s *AppSettings) error {
				s.UpdateCheck, s.SkippedVersion = args.UpdateCheck, args.SkippedVersion
				return nil
			})
		}),
		"mark_welcome_seen": cmd(func(a *App, _ struct{}) (any, error) {
			return a.update(func(s *AppSettings) error { s.HasSeenWelcome = true; return nil })
		}),
		"save_image_upload_settings": cmd(func(a *App, args struct{ Settings ImageUploadSettings }) (any, error) {
			if err := args.Settings.check(); err != nil {
				return nil, err
			}
			return a.update(func(s *AppSettings) error { s.ImageUpload = args.Settings; return nil })
		}),

		// The document itself and its pictures go through App.Files.
		"export_choose_destination": cmd(func(a *App, args struct{ FileName, Format string }) (any, error) {
			return a.chooseExport(args.FileName, args.Format)
		}),

		// Versions and trash.
		"history_list": inNamedVault(func(a *App, v activeVault, f *files, args struct{ Path string }) (any, error) {
			return f.history(cleanRel(args.Path), v.device)
		}),
		"history_version": inNamedVault(func(a *App, v activeVault, f *files, args struct{ NoteID, VersionID string }) (any, error) {
			version, err := f.version(args.NoteID, args.VersionID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"summary": version.summary(), "content": version.Content}, nil
		}),
		"history_apply": inNamedVault(func(a *App, v activeVault, f *files, args struct {
			NoteID, ExpectedHash string
			VersionID, Content   *string
		}) (any, error) {
			if (args.VersionID == nil) == (args.Content == nil) {
				return nil, errors.New("invalid history action")
			}
			if args.VersionID != nil {
				version, err := f.version(args.NoteID, *args.VersionID)
				if err != nil {
					return nil, err
				}
				args.Content = &version.Content
			}
			path, state, changed, err := f.applyText(args.NoteID, *args.Content, args.ExpectedHash)
			if err == nil && changed {
				a.emitCrdt(v.id, path, state)
				a.broadcastNote(v.id, path)
				a.syncNow(v.id)
			}
			return path, err
		}),
		"history_trash_read": inNamedVault(func(a *App, v activeVault, f *files, args struct{ RecordID, NoteID string }) (any, error) {
			return f.readTrash(args.RecordID, args.NoteID)
		}),
		"history_trash_restore": inNamedVault(func(a *App, v activeVault, f *files, args struct{ RecordID, NoteID string }) (any, error) {
			restored, err := f.restoreSelected(args.RecordID, args.NoteID, v.device)
			if err != nil {
				return nil, err
			}
			a.syncNow(v.id)
			return restored, nil
		}),
		"history_retention_save": inNamedVault(func(a *App, v activeVault, f *files, args struct{ Policy retentionPolicy }) (any, error) {
			return nil, f.saveRetention(args.Policy)
		}),
		"history_cleanup": inNamedVault(func(a *App, v activeVault, f *files, args struct{ Apply bool }) (any, error) {
			return f.cleanHistory(a.vaultPeers(v.id), args.Apply, nowMs())
		}),

		// P2P.
		"network_get_pair_info": cmd(func(a *App, _ struct{}) (any, error) { return a.waitPairInfo(), nil }),
		"network_broadcast_awareness": cmd(func(a *App, args struct {
			NotePath string
			Update   p2p.Numbers
		}) (any, error) {
			return a.service(func(s *p2p.Service) error { s.BroadcastPresence(args.NotePath, args.Update); return nil })
		}),
		"network_sync_now": cmd(func(a *App, _ struct{}) (any, error) {
			return a.service(func(s *p2p.Service) error { s.SyncNow(); return nil })
		}),
		"network_request_pair": cmd(func(a *App, args struct{ PairCode string }) (any, error) {
			invite, err := p2p.DecodePairCode(args.PairCode)
			if err != nil {
				return nil, err
			}
			return a.service(func(s *p2p.Service) error { return s.RequestPair(invite) })
		}),
		"network_answer_pair": cmd(func(a *App, args struct {
			RequestID string
			Accept    bool
		}) (any, error) {
			return a.service(func(s *p2p.Service) error { s.AnswerPair(args.RequestID, args.Accept); return nil })
		}),
		"network_regenerate_pair_code": cmd(func(a *App, _ struct{}) (any, error) { return a.regeneratePairCode() }),
		"network_remove_peer": cmd(func(a *App, args struct{ EndpointID string }) (any, error) {
			return a.removePeer(args.EndpointID)
		}),
	}
	maps.Copy(commands, assistantCommands)
	maps.Copy(commands, shellCommands)
	maps.Copy(commands, mcpCommands)
	maps.Copy(commands, updateCommands)
}

func vaultName(path, name string) string {
	if name != "" {
		return name
	}
	if base := filepath.Base(filepath.Clean(path)); base != "" && base != "." && base != string(filepath.Separator) {
		return base
	}
	return "Vault"
}

func cleanRel(path string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	if clean, ok := normalizedPath(path); ok && clean != "" && !strings.HasPrefix(path, "/") {
		return clean
	}
	return path // refused by whoever uses it
}

// sameFile allows a case-only rename on a case-insensitive file system.
func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}
