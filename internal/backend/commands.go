package backend

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"

	"lownotes/internal/p2p"
)

// Host is what the backend needs from the desktop runtime.
type Host interface {
	Emit(name string, data any)
	WindowPainted(background string)
	PickFolder(title string) (string, error)
	OpenURL(url string) error
	Quit()
	Relaunch()
}

type App struct {
	mu       sync.RWMutex // guards settings
	settings AppSettings
	crdt     *crdtManager
	host     Host

	netMu   sync.Mutex // serializes network restarts; taken before mu
	bind    p2p.BindFunc
	network atomic.Pointer[p2p.Service]
}

func New(host Host) *App {
	return &App{settings: loadSettings(), crdt: newCrdtManager(), host: host}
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

func reject(message string) handler {
	return func(*App, json.RawMessage) (any, error) { return nil, cmdError(message) }
}

// Invoke runs one interface command by name.
func (a *App) Invoke(name string, raw json.RawMessage) (any, error) {
	run, ok := commands[name]
	if !ok {
		return nil, fmt.Errorf("unknown command %s", name)
	}
	result, err := run(a, raw)
	return result, wrap(err)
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

// activeVault returns the folder and id of the open vault.
func (a *App) activeVault() (root, id string, err error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	vault := a.settings.activeVault()
	if vault == nil {
		return "", "", cmdError("errors.noActiveVault")
	}
	return vault.Path, vault.ID, nil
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
		if items, err = listVaultItems(active.Path); err != nil {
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

func openInFileManager(args ...string) error {
	return exec.Command("explorer", args...).Start()
}

func (a *App) emitCrdt(vaultID, path string, state []byte) {
	a.host.Emit("p2p:crdt-update", map[string]any{
		"type": "RemoteCrdtUpdate", "vault_id": vaultID, "note_path": path, "update": p2p.Numbers(state),
	})
}

func benchOut() string { return os.Getenv("LOWNOTES_BENCH_OUT") }

var commands map[string]handler

func init() {
	notPorted := reject("not ported")
	ok := value(nil)
	commands = map[string]handler{
		// Window and shell.
		"window_painted": cmd(func(a *App, args struct{ Background string }) (any, error) {
			a.host.WindowPainted(args.Background)
			return nil, nil
		}),
		"set_tray_language": ok,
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
				return nil, openInFileManager(root)
			}
			target, err := safeJoin(root, args.Path)
			if err != nil {
				return nil, err
			}
			return nil, openInFileManager("/select,", target)
		}),
		"open_log_folder": cmd(func(a *App, _ struct{}) (any, error) { return nil, openInFileManager(ConfigDir()) }),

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
			root, err := a.activeRoot()
			if err != nil {
				return nil, err
			}
			return listVaultItems(root)
		}),
		"read_note": cmd(func(a *App, args struct{ Path string }) (any, error) {
			root, err := a.activeRoot()
			if err != nil {
				return nil, err
			}
			content, err := readNoteFile(root, args.Path)
			if err != nil {
				return nil, err
			}
			state, err := a.crdt.state(root, args.Path)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"content": content, "crdt_update_base64": base64.RawURLEncoding.EncodeToString(state), "note_id": nil,
			}, nil
		}),
		"save_note": cmd(func(a *App, args struct{ Path, Content string }) (any, error) {
			root, vaultID, err := a.activeVault()
			if err != nil {
				return nil, err
			}
			state, changed, err := a.crdt.replaceNote(root, args.Path, args.Content)
			if err == nil && changed {
				a.emitCrdt(vaultID, args.Path, state)
				a.broadcastNote(vaultID, args.Path)
			}
			return nil, err
		}),
		"crdt_apply_client_update": cmd(func(a *App, args struct {
			NotePath     string
			UpdateBase64 string
			VaultID      *string
		}) (any, error) {
			update, err := base64.RawURLEncoding.DecodeString(args.UpdateBase64)
			if err != nil {
				return nil, cmdError("errors.invalidBase64")
			}
			root, id, err := a.activeVault()
			if err != nil {
				return nil, err
			}
			if args.VaultID != nil && *args.VaultID != "" && *args.VaultID != id {
				return nil, cmdError("ai.vaultChanged")
			}
			_, changed, err := a.crdt.applyUpdate(root, args.NotePath, update)
			if err == nil && changed {
				a.broadcastNote(id, args.NotePath)
			}
			return nil, err
		}),
		"create_note": cmd(func(a *App, args struct {
			Path  string
			Title *string
		}) (any, error) {
			root, err := a.activeRoot()
			if err != nil {
				return nil, err
			}
			a.mu.RLock()
			content := defaultNoteContent(a.settings.Language)
			a.mu.RUnlock()
			if args.Title != nil {
				content = "# " + *args.Title + "\n\n"
			}
			created, err := createNoteFile(root, args.Path, content)
			if err == nil {
				a.crdt.forget(root, created)
			}
			return created, err
		}),
		"duplicate_note": cmd(func(a *App, args struct{ Path, NewPath string }) (any, error) {
			root, err := a.activeRoot()
			if err != nil {
				return nil, err
			}
			content, err := readNoteFile(root, args.Path)
			if err != nil {
				return nil, err
			}
			created, err := createNoteFile(root, args.NewPath, content)
			if err == nil {
				a.crdt.forget(root, created)
			}
			return created, err
		}),
		"create_folder": cmd(func(a *App, args struct{ Path string }) (any, error) {
			root, err := a.activeRoot()
			if err != nil {
				return nil, err
			}
			return nil, createFolder(root, args.Path)
		}),
		"rename_item": cmd(func(a *App, args struct{ OldPath, NewPath string }) (any, error) {
			root, err := a.activeRoot()
			if err != nil {
				return nil, err
			}
			from, err := safeJoin(root, args.OldPath)
			if err != nil {
				return nil, err
			}
			to, err := safeJoin(root, args.NewPath)
			if err != nil {
				return nil, err
			}
			if _, err := os.Lstat(from); err != nil {
				return nil, cmdError("errors.sourceNotFound")
			}
			if _, err := os.Lstat(to); err == nil && !sameFile(from, to) {
				return nil, cmdError("errors.targetExists")
			}
			return nil, a.crdt.exclusive(root, args.OldPath, func() error {
				if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
					return err
				}
				if err := renamePath(from, to); err != nil {
					return err
				}
				moveStates(root, cleanRel(args.OldPath), cleanRel(args.NewPath))
				return nil
			})
		}),
		"delete_item": cmd(func(a *App, args struct{ Path string }) (any, error) {
			root, err := a.activeRoot()
			if err != nil {
				return nil, err
			}
			return nil, a.crdt.exclusive(root, args.Path, func() error { return trashItem(root, args.Path) })
		}),
		"undo_last_delete": cmd(func(a *App, _ struct{}) (any, error) {
			root, err := a.activeRoot()
			if err != nil {
				return nil, err
			}
			entry, more, err := restoreLatest(root)
			if err != nil || entry == nil {
				return nil, err
			}
			a.crdt.forget(root, entry.Path)
			return map[string]any{"path": entry.Path, "is_dir": entry.IsDir, "has_more": more}, nil
		}),

		// Links and chat history.
		"links_get": cmd(func(a *App, _ struct{}) (any, error) {
			root, err := a.activeRoot()
			if err != nil {
				return nil, err
			}
			return graphLinks(root)
		}),
		"links_apply": cmd(func(a *App, args struct {
			Operations []LinkOperation
			Origin     string
		}) (any, error) {
			root, err := a.activeRoot()
			if err != nil {
				return nil, err
			}
			return nil, applyLinkOperations(root, args.Operations, args.Origin)
		}),
		"chat_history_get": cmd(func(a *App, args struct{ VaultID string }) (any, error) {
			file, err := a.chatFile(args.VaultID)
			if err != nil {
				return nil, err
			}
			data, err := os.ReadFile(file)
			if err != nil {
				return json.RawMessage(`{"version":1,"activeConversationId":null,"conversations":[],"memory":""}`), nil
			}
			return json.RawMessage(data), nil
		}),
		"chat_history_save": cmd(func(a *App, args struct {
			VaultID string
			History json.RawMessage
		}) (any, error) {
			file, err := a.chatFile(args.VaultID)
			if err != nil {
				return nil, err
			}
			return nil, writeAtomic(file, args.History)
		}),

		// Preferences.
		"save_theme":          setting(func(s *AppSettings, v string) { s.Theme = v }),
		"save_theme_palettes": setting(func(s *AppSettings, v ThemePalettesSettings) { s.ThemePalettes = v }),
		"save_view_mode":      setting(func(s *AppSettings, v string) { s.ViewMode = v }),
		"save_line_wrapping":  setting(func(s *AppSettings, v bool) { s.LineWrapping = v }),
		"save_remote_images":  setting(func(s *AppSettings, v bool) { s.LoadRemoteImages = v }),
		"save_language":       setting(func(s *AppSettings, v string) { s.Language = v }),
		"save_close_to_tray":  setting(func(s *AppSettings, v bool) { s.CloseToTray = v }),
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
		"save_ai_settings": setting(func(s *AppSettings, v AiSettings) {
			for i := range v.Providers {
				v.Providers[i].APIKey, v.Providers[i].HasAPIKey = "", false
			}
			s.Ai = v
		}),
		"save_web_search_settings": setting(func(s *AppSettings, v WebSearchSettings) {
			for i := range v.Sources {
				v.Sources[i].APIKey, v.Sources[i].HasAPIKey = "", false
			}
			v.OptInApplied = true
			s.WebSearch = v
		}),
		"save_image_upload_settings": setting(func(s *AppSettings, v ImageUploadSettings) { s.ImageUpload = v }),

		// Stubs: not ported in this experiment.
		"take_recovery_notices":  value([]any{}),
		"take_open_request":      value(nil),
		"context_menu_supported": value(false),
		"save_context_menu":      ok,
		"save_mcp_settings":      ok,
		"mcp_regenerate_token":   ok,
		"history_retention_save": ok,
		"mcp_status": value(map[string]any{
			"running": false, "requests": 0, "bridge_path": nil, "bridge_path_temporary": false,
		}),
		"get_update_policy": value(map[string]any{
			"channel": "portable", "can_install": false, "updater_target": nil,
		}),
		"check_external_update": value(nil),
		// P2P. Synchronization itself is not ported yet, only pairing.
		"network_get_pair_info": cmd(func(a *App, _ struct{}) (any, error) { return a.waitPairInfo(), nil }),
		"network_broadcast_awareness": cmd(func(a *App, args struct {
			NotePath string
			Update   p2p.Numbers
		}) (any, error) {
			return a.service(func(s *p2p.Service) error { s.BroadcastPresence(args.NotePath, args.Update); return nil })
		}),
		"network_sync_now": cmd(func(a *App, _ struct{}) (any, error) {
			return a.service(func(*p2p.Service) error { return cmdError("not ported") })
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
		"history_list": value(map[string]any{
			"note": nil, "versions": []any{}, "trash": []any{},
			"retention": map[string]any{"versions_days": nil, "trash_days": nil},
		}),
		"search_vault_rag":          value([]any{}),
		"history_version":           notPorted,
		"history_apply":             notPorted,
		"history_trash_read":        notPorted,
		"history_trash_restore":     notPorted,
		"history_cleanup":           notPorted,
		"upload_clipboard_image":    notPorted,
		"fetch_ai_models":           notPorted,
		"ai_chat_query":             notPorted,
		"ai_save_draft":             notPorted,
		"ai_apply_edit":             notPorted,
		"ai_suggest_links":          notPorted,
		"export_choose_destination": notPorted,
		"export_document":           notPorted,
		"load_export_image":         notPorted,
	}
}

func (a *App) chatFile(vaultID string) (string, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, v := range a.settings.Vaults {
		if v.ID == vaultID {
			return filepath.Join(v.Path, ".lownotes", "chat-history.json"), nil
		}
	}
	return "", cmdError("errors.vaultNotFound")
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
	clean, _ := normalizedPath(filepath.ToSlash(path))
	return clean
}

// sameFile allows a case-only rename on a case-insensitive file system.
func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}
