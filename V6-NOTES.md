# LowNotes v6 experiment: Go + Wails v3

Local experiment on branch `exp/v6-go-wails` (from `exp/v6-baseline`). Never pushed. Scope follows
`../PORT-SPEC.md`: the Svelte interface is unchanged apart from a shim, `src-tauri/` is gone, and a
Go backend implements the spec's "core slice".

## Versions

| Tool / library | Version |
| --- | --- |
| Go | 1.27.5 windows/amd64, `CGO_ENABLED=0` (pure Go, no C toolchain) |
| Wails | v3.1.0 (`wails3` CLI and `github.com/wailsapp/wails/v3`), `@wailsio/runtime` 3.1.0 |
| Yjs | `github.com/reearth/ygo` v1.65.0 (pure Go, V1 wire format compatible with yjs/yrs) |
| BLAKE3 | `lukechampine.com/blake3` v1.5.3 |
| Bun | 1.5.0 (frontend build) |
| WebView | system WebView2 (Evergreen) |

## Layout

- `main.go`: Wails app, frameless window (hidden, maximized, min 640x480), the `Bridge` service with a
  single `Invoke(command, args)` method, and the host actions (events, show window, folder picker,
  open URL, quit, relaunch).
- `internal/backend/`: commands (`commands.go`), settings with the Rust field names (`settings.go`),
  vault listing/create/rename/trash (`vault.go`), Yjs documents and state files (`crdt.go`), atomic
  writes and path safety (`storage.go`), wikilinks and `links.json` (`links.go`), tests.
- `src/lib/native/`: the `@tauri-apps/*` modules the interface imports, mapped in `svelte.config.js`
  `kit.alias` (that sets the Vite alias and the TypeScript paths). Calls go through
  `Call.ByName('main.Bridge.Invoke', cmd, args)`; errors reject with the plain message string.
  `data-tauri-drag-region` becomes `--wails-draggable: drag` (children `no-drag`).
- `Taskfile.yml` (run with `wails3 task <name>`), `packaging/wails/` (icon, manifest, version info,
  NSIS script, `dev.yml` for `wails3 dev`).
- The interface is embedded from `build/` (`//go:embed all:build`) into one executable.

## Commands

Prepend Go to PATH in a fresh shell if needed: `C:\Program Files\Go\bin` and `%USERPROFILE%\go\bin`.

| What | Command | Output |
| --- | --- | --- |
| Install deps | `bun install --frozen-lockfile` (Go modules download on first build) | |
| Release build | `wails3 task build` (= `bun run build`, `wails3 generate syso`, `go build -tags production -trimpath -buildvcs=false -ldflags="-w -s -H windowsgui"`) | `bin/LowNotes.exe` |
| Backend-only release build | `wails3 task backend` | `bin/LowNotes.exe` |
| Installer | `wails3 task package` | `bin/LowNotes-amd64-installer.exe` — needs `makensis` (see below) |
| Dev mode | `wails3 task dev` (Vite on :1420 with HMR, Go rebuilt on `*.go` changes) | `bin/LowNotes-dev.exe` |
| Go tests | `go test ./internal/...` | |
| Frontend checks | `bun run check`, `bun test` | |

Bench run: set `LOWNOTES_CONFIG_DIR`, `LOWNOTES_BENCH_OUT` (and optionally `LOWNOTES_BENCH_DELAY_MS`)
and start `bin/LowNotes.exe`. Without `LOWNOTES_CONFIG_DIR` the settings live in
`%APPDATA%\lowbloat\lownotes-v6-go\config\settings.json`, deliberately apart from the Rust app's.

## Verified

- `bun run build`, `bun run check` (0 errors), `bun test` (120 pass), `go vet ./...`, `gofmt -l` (clean),
  `go test ./internal/...` pass.
- Artifacts: `bin/LowNotes.exe` 28,925,952 bytes (interface embedded; `build/` is 18 MB),
  `bin/LowNotes-amd64-installer.exe` 12,680,917 bytes.
- `wails3 task dev` starts Vite on :1420, builds `bin/LowNotes-dev.exe` and shows the window (about 24 s
  on a loaded machine, cold Vite dependency optimization included).
- The release binary opens maximized and visible after `window_painted`, with one `msedgewebview2.exe`
  tree; closing the window exits the process.
- Bench run on a 4-note vault wrote a report with `crdt_roundtrip_ok: true` and no `error`.
- Every `.lownotes/crdt/*.bin` written by Go decodes in `yjs` (the interface's library) to exactly the
  Markdown on disk, including accents and an emoji (UTF-16 offsets).
- `internal/backend/commands_test.go` drives the commands with the JSON the interface sends: create
  vault, create note/folder (and `errors.noteExists`), list order and titles, an incremental Yjs update
  from a client doc, `save_note` emitting `p2p:crdt-update`, wikilink and manual links, folder rename
  moving CRDT state, `errors.targetExists`, delete, late update refused (`errors.noteNotFound`), undo,
  preferences persisted without API keys, path escape / hidden path errors, stubs, reload from disk.

## P2P phase 1: pairing (2026-12-21)

- `internal/p2p/`: `Transport` interface (`transport.go`), go-iroh behind it (`iroh.go`, the only file
  that imports it), packet framing (`packet.go`), codes and identity checks (`pairing.go`), service
  (`service.go`). `internal/backend/network.go` connects it to the settings and commands.
- Secrets moved out of `settings.json` to the OS credential store (`credentials.go`), under the service
  `dev.lowbloat.lownotes.v6`. Entries of v0.5 (`dev.lowbloat.lownotes`) are read but never deleted.
- Differences from Rust: the dialer accepts only the identity proven by the connection (Rust saves the
  one written in the answer); pairing again refreshes the saved address; the refusal and timeout
  messages reach the interface instead of a generic failure; the requester is saved before the
  responder waits for the connection to close.
- Verified with `../spikes/pairing-interop`: `run.ts` pairs the real v0.5.4 app with this backend in both
  directions, and opens a copy of its settings with the same identity; `gui.ts` accepts a request in
  the real window. `cmd/headless` is the backend without a window, used by both.
- Synchronization is refused: a paired v0.5 device sees a failed sync until phase 2 and 3.
- `bin/LowNotes.exe` is now 34,534,400 bytes (+5.6 MB).
- Not verified: two networks behind NAT, macOS and Linux at run time (they only type-check).
- Damaged `settings.json` still falls back to defaults, which loses the vault identity. The Rust app
  recovers it from a backup; port that before using real vaults.

## Not done, incomplete or different from the Rust app

- Out of scope per the spec (stubbed): P2P synchronization (pairing works, see below), catalog identities and structural recovery, note
  transactions, history/retention, MCP, updater, SQLite image store and local
  images (`convertFileSrc` points at an unserved path), AI/RAG/web search, export, "Open with",
  tray (`close_to_tray` is saved but closing always quits), single-instance, macOS menu bar.
- No Content-Security-Policy: Tauri injected one from `tauri.conf.json`; Wails serves assets without
  it. The Tauri CSP tests (`tests/window-config.test.ts`, the CSP case in `tests/markdown.test.ts`,
  `tests/e2e/csp.pw.ts`) were removed with `src-tauri/`.
- `bun run version:check` / `version:bump` still point at `src-tauri/` files and fail; versions here
  are in `package.json` and `packaging/wails/info.json` / `nsis/wails_tools.nsh`.
- CRDT simplifications: no durable save intent (Markdown then state, each atomic), no conflict copy
  when the state is newer than divergent Markdown (the Markdown always wins), and the cache does not
  re-import a state file changed by another process.
- Wikilinks use a light scanner (fences, inline code, `![[embeds]]` skipped) instead of a CommonMark
  parser, and Markdown `[x](note.md)` links are not graph edges. `links.json` holds only the
  `{version, links}` projection, not the Rust operation history.
- Trash is `.lownotes/trash/<unix-ms>/<path>` plus `.entry.json`, not the Rust catalog archives.
- Installer: NSIS is not installed system-wide; `packaging/wails/make-installer.ps1` uses `makensis` from
  PATH or from Tauri's cache (`%LOCALAPPDATA%\tauri\NSIS`, created by the baseline's Tauri bundle). With
  that cache present `wails3 task package` produced `bin/LowNotes-amd64-installer.exe` (12,680,917 bytes,
  per-user install, embeds the WebView2 bootstrapper). Without it the task fails with "makensis not found".
- Interface not exercised by hand (no screenshots): drag region, window buttons, dialogs and the
  folder picker were wired but only the bench path and the command layer were verified.
