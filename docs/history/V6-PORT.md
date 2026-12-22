# LowNotes 6: from Rust and Tauri to Go and Wails

Notes taken during the move, in the order it happened: decisions, differences from v0.5 and what was verified. The
first sections are of the experiment it began as, and some were overtaken by later ones. [ARCHITECTURE.md](../ARCHITECTURE.md)
describes the result. The files named `gui-*.ts`, `refs.ts` and `../*.md` were tools and papers outside this repository.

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
  vault listing (`vault.go`), Yjs documents and state files (`crdt.go`), atomic writes and path safety
  (`storage.go`), wikilinks (`links.go`), and the files listed under phase 3.
- `src/lib/native/`: the `@tauri-apps/*` modules the interface imports, mapped in `vite.config.js`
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
| Bridge for AI apps (the installer needs it) | `go build -tags production -trimpath -buildvcs=false -ldflags="-w -s" -o bin/lownotes-mcp.exe ./cmd/lownotes-mcp` | `bin/lownotes-mcp.exe` |
| Installer of a test build, apart from the real LowNotes | `wails3 task package` | `bin/LowNotes-amd64-test-installer.exe` — needs `makensis` (see below) |
| Installer for users, which takes the place of v0.5 | `wails3 task release` | `bin/release/` — **its programs use the real settings of LowNotes** |
| Dev mode | `wails3 task dev` (Vite on :1420 with HMR, Go rebuilt on `*.go` changes) | `bin/LowNotes-dev.exe` |
| Go tests | `go test -count=1 ./...` | |
| Frontend checks | `bun run check`, `bun test` | |

Bench run: set `LOWNOTES_CONFIG_DIR`, `LOWNOTES_BENCH_OUT` (and optionally `LOWNOTES_BENCH_DELAY_MS`)
and start `bin/LowNotes.exe`. Without `LOWNOTES_CONFIG_DIR` the settings live in
`%APPDATA%\lowbloat\lownotes-v6-go\config\settings.json`, deliberately apart from the Rust app's, except in a
published build (see "From v0.5 to v6").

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
- `bin/LowNotes.exe` is now 35,030,016 bytes (phase 3 included), 28,925,952 before P2P.
- Two networks behind NAT: pairing worked in a manual test. macOS and Linux only type-check.

## P2P phase 2: live editing (2026-12-21)

- `internal/p2p/live.go` sends and receives `IdentifiedCrdt` and `Awareness`; `internal/backend/live.go`
  applies them to the vault.
- Nothing live is sent or accepted before a synchronization with the device since it was last lost.
- Delivery is confirmed by the peer closing the stream; an unconfirmed edit leads to a new
  synchronization.
- Verified with `../spikes/pairing-interop` against the real v0.5.4 app: `live.ts` (12 checks),
  `gui-live.ts` (typing in both windows), `stall.ts` (150 edits while the network path changes),
  `run.ts` (pairing). `../spikes/crdt-interop` merged 19,968 concurrent edits with yjs, yrs and ygo and
  got the same text in all three. v0.5.4 allows one instance: run these one at a time.

### Patched go-iroh

`third_party/go-iroh` is go-iroh v0.7.0 reduced to the packages the app uses, with
`third_party/go-iroh.patch` applied (`replace` in `go.mod`). Without the patch, v0.5's edits stopped
arriving in about half of the connections v0.5 opened. For QUIC multipath connections opened by a
Rust peer, the original:

1. moved path 0 to another address when a packet of a different path arrived;
2. answered on a new path through path 0's address, so the Rust side never validated the path;
3. recorded `PATH_ABANDON` but kept using the path.

`../spikes/iroh-interop/drip.sh` reproduces it: 24 of 24 connections complete with the patch, 5 of 10
without it in the same run. When upgrading go-iroh, run it before dropping the patch.

Remaining limit: on connections opened by v0.5, v6 still answers through the relay after the peer goes
direct (about 300 ms per answer here). Edits from v6 use its own connection, which does go direct.

Phase 3 added two changes to `iroh/endpoint.go`. The original tried only the last good address for 5 s,
on every connection to a device that had restarted: now that address gets a head start and the others
follow. It also resumed sessions with early data, which a restarted peer rejects, ending the connection:
now it does not resume.

## P2P phase 3: structure and files (2026-12-21)

Creating, editing, renaming, deleting and restoring notes and folders, and links, reach the other
devices, with v0.5.4 and between two v6. v6 speaks only `lownotes/sync/5` (v0.3.4 and later) besides
pairing: older versions pair but do not synchronize.

| File in `internal/backend` | From Rust | Holds |
| --- | --- | --- |
| `catalog.go` | `catalog.rs` | history of names and places, merged the same way on every device |
| `files.go` | `catalog_sync.rs` | one lock per open vault, recovery on first use and after any error |
| `structure.go` | `catalog_sync.rs`, `structural.rs`, `creation.rs` | applying moves, deletions and restores, with a journal |
| `notetx.go`, `crdt.go` | `note_transaction.rs`, `crdt.rs` | writing a text and its history together, conflict copies |
| `linkops.go`, `images.go` | `link_operations.rs`, `local_images.rs` | link set, pictures passed on to other devices |
| `live.go` | `network.rs` | what `internal/p2p/sync.go` asks of a vault |

Different from v0.5 on purpose:

- Texts typed at the same time while the devices are in contact are merged, even when a synchronization
  runs meanwhile. v0.5 makes a conflict copy then. Edits made apart still give a copy.
- One bad file does not stop the others; the round is repeated later.
- A first failure is retried after 2 s before the interface hears of it.
- Renaming a folder takes along notes that belong to a deleted folder of the same path.

Tests:

- `go test -count=1 ./...`. **Keep `-count=1`**: without it `go` checks every file the tests opened,
  a great many, and seems to hang.
- `TestDevicesConvergeWhateverHappens` runs random histories on three devices, with interruptions at
  random steps, and requires equal vaults and no lost text. `LOWNOTES_FUZZ_FROM=<n>` runs 20 others.
  Seeds from 600, 700, 800 and 900 (80 histories) passed after the last fix.
- `LOWNOTES_SCALE=300 go test -run LargeVault -v ./internal/backend` prints timings.
- `../spikes/pairing-interop`: `structure.ts` (create, rename, delete, restore, links, pictures, changes
  made apart, then rounds that must change nothing), `big.ts` (two large vaults), `live.ts`, `run.ts`,
  `gui-live.ts`, `stall.ts`. Pass `v6` instead of the v0.5 executable to `structure.ts` and `big.ts` for
  two v6.

300 notes on each side, on one computer: 11 s between two v6, 41 s with v0.5.4 (measured before the last
speedup). A round with nothing to do takes 0.8 to 1.5 s with 600 notes, a new note about 1 s to arrive.

Known limits:

- **v0.5.4 defect on Windows**: when it receives a rename that only changes the case (`Note` to `note`),
  it takes the renamed note for a new file at the old name and moves it away, leaving a
  `(recreated conflict ...)` copy (`catalog_sync.rs`, last loop with `preserve_recreated_source`). The
  cause is in v0.5's own code, whoever sends the rename. v6 receives such renames correctly.
- v0.5.4 forgets a request to synchronize made during another one; the change then goes out within a
  minute.
- Pictures are stored and passed on, not displayed.
- Unfinished `pending-moves` and `pending-create` of v0.5 are reported, not completed: close v0.5
  normally before opening its vault with v6.

## Phase 4: hardening (2026-12-21)

- **Settings.** A damaged `settings.json` is recovered from its backup, keeping the vault identity.
- **Content policy.** SvelteKit writes it into the page (`vite.config.js`, hash mode). In the real
  Windows window the app works without violations, and inline scripts, `on...` handlers, `new Function`
  and outside requests are blocked. `tests/e2e/csp.pw.ts` checks the built page.
- **Links on rename.** `references.go` finds `[[wikilinks]]` and Markdown links with a CommonMark parser
  (goldmark); `refsync.go` ports `reference_sync.rs`. The rewrite must be the same on every device, down
  to the Yjs operations, or documents diverge. `../spikes/reference-interop/compare.sh` compares it with
  v0.5's own code: identical documents in 4,800 random histories. In 40,000 texts with odd syntax,
  90,974 links matched; v0.5 alone saw 3,612 and v6 alone 48.
  600 notes with links: 5 to 6 s the first time the vault is opened, then 0.03 s; renaming a note 0.4 s,
  a folder 1.3 to 2.5 s.
- **Sleep and network changes.** The local addresses are checked every 5 s, and a gap in the clock means
  the computer slept; both reconnect at once. `../spikes/pairing-interop/sleep.ts` freezes one process
  for 45 s: the edit made meanwhile arrived 0.15 s after it resumed.
- **Hostile peers.** Damaged histories, catalogs and link sets (`hostile_test.go`, seeds from
  `LOWNOTES_HOSTILE_FROM`) must not crash, hang or leave the vault. A catalog with names this system
  cannot create is refused before anything is written. A panic becomes an error of that one exchange.
- **Lost notes, found by the random histories (seed 1006) and fixed.** When a folder was deleted and its
  notes went to another folder with the same path, they followed the old folder to the trash.
  `TestNotesOutliveTheFolderTheyLeft` covers it. v0.5 has the same condition in `materialize`
  (`catalog_sync.rs`), not confirmed there with a test. 40 other histories passed after the fix.
- **macOS and Linux.** Both compile from Windows with the `purego` build tag, which is experimental in
  Wails v3.1.0. Nothing ran on them.

Not tested: synchronization and live editing across two real networks (only pairing was), real sleep of
a computer, macOS and Linux at run time, including the content policy on their origin.

## History, trash and retention (2026-12-21)

- `history.go` ports `note_history.rs` and the trash part of `history_commands.rs`; `retention.go` ports
  `retention.rs`. Same files in the vault: `.lownotes/versions/`, `trash/`, `history-settings.json`.
  They stay on the device.
- The text a save replaces is kept once a minute while typing, and always before a version or a merge is
  applied. Applying one is a new edit, which other devices merge.
- Nothing expires unless the user sets a number of days. Then the app checks when it starts and every
  15 minutes. Trash that a paired device does not know of yet is kept.
- Different from v0.5 on purpose: a damaged version does not stop the note from being saved; trash is
  checked before the catalog changes, so a damaged item cannot leave the vault half restored; damaged
  or unexpected files are counted as protected and never removed; a clock that was ahead does not stop
  new versions; damaged retention settings mean "keep everything".
- As in v0.5, a change made by another program is not kept as a version: what it replaced was already gone.
- Tests: `history_test.go`; `../spikes/pairing-interop/history.ts` (v0.5.4 and v6 open the same vault in
  turns, read the same history, restore and clean up what the other left, then restore on paired
  devices); `gui-history.ts` (the dialog in the real window).

## Pictures in notes (2026-12-22)

- `images.go` (store, addresses for the page), `shrink.go`, `imagehosts.go` (Catbox, Imgur) and
  `oldimages.go` port `local_images.rs` and `image_upload.rs`. Links in notes are the same.
- Each picture is a file, `.lownotes/images/<hash>.<format>`, instead of a row in an SQLite file. The
  database of v0.5 is read, never written, by a small reader of our own: every picture is checked
  against its hash. Its pictures are copied when first needed, so an old vault takes the space twice
  until someone removes `images.sqlite3`. v0.5 does not see what v6 pastes into the same folder; it
  does get it by synchronizing.
- The page loads them from `/lownotes-image/<vault>/<name>` and posts pasted bytes to `/lownotes-image`,
  both on its own origin: no exception in the content policy, and no 50 MB inside JSON.
- PNG and BMP become lossless WebP when that is smaller; the result is decoded and compared first.
  Different from v0.5 on purpose: JPEG, GIF and WebP are never encoded again, nor is a PNG with 16
  bits, a colour profile or an orientation. v0.5 reduces 16 bits to 8.
- The encoder (`nativewebp`, pure Go) is slow: 2.5 s for 1920x1080 from paste to preview. Above 2.5
  million pixels PNG is used instead, which gives bigger files than v0.5.
- A damaged picture is set aside as `.damaged`, and a paired device sends it again.
- Tests: `images_test.go`; `../spikes/pairing-interop/images.ts` (a vault of v0.5.4 opened in v6, then
  both paired) and `gui-images.ts` (pasting in the real window). Uploads were tested against a local
  server only, never the real Catbox or Imgur.

## Found by the random histories (2026-12-22)

- Fixed: restoring from folders that two devices moved into each other never ended and kept the vault
  locked (`restore` in `structure.go`, seed 1718, `TestRestoringFromFoldersMovedIntoEachOther`).
- Fixed: a live note without a file (seed 1609). A conflict copy made in a folder that was deleted once
  and restored got two identities: one derived from its name, which counted as deleted from the start,
  and the real one. When the folder moved, the first came to life empty and took the name, so the real
  copy was shown with "(path conflict ...)". No text was lost (`seedGenerated` in `catalog.go`,
  `TestACopyInARestoredFolderHasOneIdentity`). v0.5 derives the same identity (`seed_generated`), so a
  device with it can still send an empty one.

- Seed 2013: one device deletes a folder while another moves a subfolder out of it and makes a note there. The
  subfolder was deleted and the note was not, so the note was taken away with the folder or left on one device.
  Whoever merges the two histories now restores the subfolder (`reopenFolders`), with only what the deletion had
  not seen. v0.5 has the same rule and gets the operation from v6. Test: `TestANewNoteInAFolderMovedOutOfADeletedOne`,
  and the same case in `structure.ts` with v0.5.4.
  It looks at the resolved tree: by the locations alone, folders moved into each other would undo a deletion.

## Export to Word and PDF (2026-12-22)

- The page still makes the document. `export.go` opens the save dialog, gives the page a token that works
  once for 15 minutes, and writes what comes with it if it has the right type and at most 32 MB.
- `App.Files` serves everything made of bytes (`/lownotes-image`, `/lownotes-export`), outside `Invoke`.
- Pictures of a note come from the pasted ones, a file really inside the vault, or an HTTPS address that
  is public; each connection is checked, so names and redirects cannot lead to the local network. No proxy.
- Different from v0.5: a name typed without extension never replaces an existing file ("a (2).pdf").
- Found in the real window and fixed. The last two are in the interface that v0.5 has too:
  - Wails reports a cancelled dialog as an error on Windows (`picked` in `main.go`; also when choosing a folder).
  - With animations turned off in the system, Mermaid diagrams were cropped, in the preview and the export:
    `transition-duration: .01ms` left `transition-property: all`, so blocks were measured before they moved.
  - The message of a failed export was hidden by the bar of the editor, which scrolls. It is a dialog now.
- Tests: `export_test.go`, `tests/e2e/export.pw.ts`, and `gui-export.ts` in the spikes folder, which answers the
  real save dialog of Windows. Not tried: the dialogs of macOS and Linux, and opening the .docx in Word.

## Assistant (2026-12-22)

- Port of `rag.rs`, `assistant.rs`, `web_search.rs` and `chat_history.rs`: `assistant.go` (messages, proposals,
  related notes), `provider.go` (any OpenAI-compatible service), `notesearch.go`, `websearch.go`, `chathistory.go`.
  The instructions in `skills/` are copies of v0.5's.
- Drafts and edits are proposals. An edit is accepted only for text the model was given, in one place of a note
  that still exists, and goes through the history of the note, so the open editor and the other devices get it.
- Saving the AI or web search settings used to drop the API keys here. They are kept now, go to the credential
  store, and never reach the page; a key is sent to another address only when the page names its provider.
- Conversations are in `<config>/chat-history/<blake3 of the vault id>.json`, no longer in the vault. What an
  earlier build left in `.lownotes/chat-history.json` is not read.
- Different from v0.5: an answer without content is an error; a web search logs no address, which has the query;
  only the proxy of the environment is used, not the one of the Windows settings.
- Tests: `assistant_test.go` with a simulated provider and simulated search services, and `gui-ai.ts` in the spikes
  folder in the real window. DuckDuckGo was tried for real. Not tried: a real model, and the other six services.

## Tray, second launch and "Open with" (2026-12-22)

- `main.go`: tray icon with "Open" and "Quit" in the language of the interface, closing to the tray, and one
  LowNotes for each settings folder. A second launch hands over its folder or note and leaves before it touches a
  setting; a relaunch waits for the process it replaces (`LOWNOTES_AFTER`).
- `openwith.go`: port of `context_menu.rs`. The Explorer keys and the Linux desktop entry are the ones of v0.5, so
  the last one of the two that turns the preference on is what "Open with LowNotes" starts, and turning it off in
  one removes it for both.
- The window appears after 5 seconds even when the page does not load, as in v0.5.
- Tests: `openwith_test.go`, `openwith_windows_test.go` (a registry key of its own) and `gui-tray.ts` in the spikes
  folder. Not tried: the entry clicked in Explorer, Linux and macOS.

## MCP server for AI apps (2026-12-22)

- `internal/backend/mcp.go`: port of `mcp.rs` with the official Go SDK (`modelcontextprotocol/go-sdk` 1.9.1): the same
  five read-only tools, resource, limits and messages. `internal/mcplink`: the pipe or socket, the token and the bridge.
  `cmd/lownotes-mcp`: the program AI apps start, 3.4 MB. `internal/local`: settings folder and credential store,
  which the app and the bridge share. `docs/MCP.md` still describes it.
- Different from v0.5: the pipe has another name for each settings folder, so both versions can serve at the same time;
  the ninth client is told that there are too many; on Linux and macOS the socket is in `config/mcp`, as the runtime
  folder of v0.5 depends on a variable that AI apps may not pass to the bridge.
- `LowNotes.exe` grew from 36,730,368 to 38,901,760 bytes.
- With 1,500 notes in the real app: 43 ms to connect, 40 ms or less to read a note, about 0.2 s to list them and 0.5 s
  to search or to get the links.
- Tests: `mcp_test.go`, `link_windows_test.go`, and `gui-mcp.ts` in the spikes folder. Not tried: a real AI app,
  Linux and macOS.

## Updater (2026-12-22)

- `internal/updates`: the same `latest.json`, key, signatures and rules by kind of installation as v0.5.
  `internal/backend/updates.go`: the commands. The package is verified after the download and again before installing.
- **A build looks for updates only when it is made to be published**, or it would replace itself by a published v0.5:
  `-ldflags "-X lownotes/internal/local.Published=yes"`, as `wails3 task release` does.
  The .deb, .rpm and AppImage builds also need `-X lownotes/internal/updates.Package=deb` (or `rpm`, `appimage`).
  `packaging/package.py` does it.
- Different from v0.5: a signature without a version, or with another one, is refused, so releases must be signed with
  `tauri signer sign --app-version`; .deb and .rpm are installed only through `pkexec`, and LowNotes never asks for
  the password itself; on macOS an application folder that the user cannot write is not updated, as there is no
  request for an administrator.
- Windows: `project.nsi` takes `/UPDATE`: it asks nothing, waits up to 30 s for LowNotes to end, replaces it in the same
  folder, also when an AI app is running `lownotes-mcp.exe`, and opens the new version. The installer stays in the
  temporary folder until the next start.
- The progress in the dialog now moves: v0.5 reads the size from a property that Tauri's `Update` does not have.
- Tests: `updates_test.go` in both packages, two e2e tests, and `gui-update.ts` in the spikes folder: a test build with
  its own name, key and local server updated itself from 0.5.4 to 9.9.9, 4.8 s from the click to the new window,
  with a package signed by Tauri's tool. Not tried: the published `latest.json`, Linux and macOS, where only the
  replacement of files was tested, on Windows.

## From v0.5 to v6 (2026-12-22)

- `local.Published`, set by the linker in the app and the bridge, makes a build take the place of v0.5: the same
  settings, conversations and credential entries, written as v0.5 writes them. Nothing is copied, so on Windows going
  back to v0.5 works too. Other builds keep their own folder and credentials.
- With `-DLOWNOTES_RELEASE` the installer uses the folder, uninstall entry and shortcuts of Tauri's, so the programs
  keep their paths: pinned icons, "Open with" and the AI apps go on working. It understands what v0.5's updater
  passes (`/P /UPDATE /R /ARGS`). Without it, it installs "LowNotes v6 test", which used to replace the shortcuts of
  the real one.
- The uninstaller deletes only its own files; it used to delete the whole folder, whatever the user had in it. It
  leaves the "Open with" entries of another LowNotes alone.
- A published build started while a v0.5 is open hands over to it and ends (`openV05`, Windows only): both would use
  the same identities. The opposite is not covered: v0.5 opens beside a running v6.
- The data of the window is now in `webview` beside the settings (in the local data folder when published), not in
  `%APPDATA%\LowNotes.exe`.
- **Not carried over:** the zoom level and the positions of notes dragged in the graph, which v0.5 keeps inside its
  WebView, for another address. Its folder `%LOCALAPPDATA%\dev.lowbloat.lownotes` stays. Nor does v6 complete a move
  that a crash of v0.5 interrupted (`pending-moves`); v0.5 does when it opens that vault.
- Verified with `gui-passage.ts` in the spikes folder: the real v0.5.4 in Tauri's installer with another name, replaced
  as its updater does it, put back, and v6 installed by hand and removed (21 checks). `handover.ts` with
  `handover_test.go.txt` (a test added with `-overlay`): v0.5.4 is asked to open the folder. Not tried: the button of
  v0.5's updater itself, as its address and key are fixed in the program; Linux and macOS.

## Diagnostic log (2026-12-22)

- `internal/diagnostics`: port of `logging.rs`. `logs/lownotes.log` beside the conversations with the assistant
  (`local.DataDir`), so a published build goes on with the file of v0.5. 2 MiB and three older files.
  `LOWNOTES_LOG=debug` tells more about LowNotes; from the libraries there are only warnings and errors.
- Different from v0.5: the size is kept while LowNotes runs too, not only at the start; a crash of Go is written with
  its stack; there is a line for the end, for the failed commands (once while they go on failing the same way) and
  for each recovered file. The format is the one of `slog`.
- What must not be there: of a network error only the host stays, as the rest of the address may have a search or a
  key; of a panic only its type, unless it is of the Go runtime. **Never give Wails a more detailed logger**: at the
  debug level it writes the arguments and results of every command, with notes and keys.
- Tests: `diagnostics_test.go` (one crashes a process of its own) and `gui-log.ts` in the spikes folder: notes, keys,
  prompts and searches do not appear, in detail either. Not tried: Linux and macOS.

## Menu bar and window of macOS (2026-12-22)

- `src/lib/native/menu.ts` stands for `@tauri-apps/api/menu`: the entries go to the backend as data (`set_menu_bar`)
  and the chosen one comes back as the event `app:menu`. `menubar.go` makes the native menus; `app-menu.ts` only
  got a check: two quick changes could leave the older menus, with entries disabled. v0.5 has the same code.
- The page sends the menus for each note that is opened. Only what changed is written to the native entries, as
  making them again would close a menu that is open and leak entries in Wails; they are made again for a new language.
- Wails changes the mark of an entry when it is chosen; `restoreMark` leaves that to the page.
- An entry chosen while the window is closed to the tray brings the window back, which v0.5 did not do.
- The window has the native buttons over the title bar of the page (`windowOptions`), as `tauri.macos.conf.json` had.
- As in v0.5: the entries of macOS itself (Hide, Minimize...) are in English, and Command+H replaces text instead of
  hiding LowNotes while a note is open.
- Tests: `menubar_test.go` and `mac-menu.pw.ts`; it builds for arm64 and amd64 with the `purego` tag. **It never ran on a
  Mac.**

## Theme in the colours of the logo (2026-12-22)

- Every LowBloat app has the same design system in the colours of its own logo. `lownotes` is the default palette:
  yellow, ink and paper of `static/favicon.svg`, the other surfaces mixed from them. `lowbloat` can still be chosen.
- Settings of v0.5 name `lowbloat` even when nobody chose it, so it gives way once (`logo_default_applied`); who chooses
  it again keeps it. The other palettes and the light or dark mode stay.
- Tests: every text has a contrast of 4.5 or more on every surface (`themes.test.ts`), `palette_test.go`, e2e.

## Not done, incomplete or different from the Rust app

- **Windows Defender blocks the published `lownotes-mcp.exe`** (2026-12-22, `Trojan:Win32/Bearfoos.A!ml`, a verdict of
  its machine learning), minutes after it was built and used in the tests. The same source without `local.Published`
  is not blocked, `go mod verify` passes and its only dependencies are go-winio, wincred, go-keyring and x/sys, so a
  false positive is likely, not proven. While it lasts, `wails3 task release` fails here. Nothing was excluded from
  the scan. Before publishing: sign the programs and send the file to Microsoft for analysis.
- The link graph (`links.go`) uses a light scanner, not the parser of `references.go`, and Markdown
  `[x](note.md)` links are not graph edges.
- Installer: NSIS is not installed system-wide; `packaging/wails/make-installer.ps1` uses `makensis` from
  PATH or from Tauri's cache (`%LOCALAPPDATA%\tauri\NSIS`, created by the baseline's Tauri bundle). With
  that cache present `wails3 task package` produced `bin/LowNotes-amd64-installer.exe` (12,680,917 bytes,
  per-user install, embeds the WebView2 bootstrapper). Without it the task fails with "makensis not found".
- Interface not exercised by hand (no screenshots): drag region, window buttons, dialogs and the
  folder picker were wired but only the bench path and the command layer were verified.

## Packages for Linux and macOS, and the release (2026-12-22)

- `packaging/package.py linux|appimage|macos` (or `wails3 task package:linux` and so on) makes the downloads in `dist/` with the
  names of v0.5, as published builds that take its place. `--test` makes a LowNotes apart: a portable archive or another
  application. The .deb, .rpm, Arch package, portable archive and `.app.tar.gz` are also made on Windows, in 40 s.
- **GTK 3 and WebKitGTK 4.1, not the GTK 4 that Wails prefers** (tags `purego gtk3`): v0.5 needs the same, and its updater runs
  `dpkg -i` or `rpm -U`, which bring no new dependency. Wails says that it will remove GTK 3: look at this before updating it.
- The .deb and .rpm are called `low-notes`, with the programs, icons and `LowNotes.desktop` where Tauri put them, so they replace
  v0.5. The Arch package now comes from the same script, without Docker. The entry no longer claims `lownotes://`, which
  nothing answered.
- The AppImage takes the libraries of the Linux it is made on (Ubuntu 22.04, as before). It uses a part of Wails that is still an
  experiment (`WAILS_EXP_USE_WAKE`), as the usual command does not know programs that load GTK by themselves. Its start script
  changes the folder and the library path: `local.LaunchFolder` and `local.SystemEnvironment` keep that from the arguments
  and from the browser.
- macOS: universal, with an ad-hoc seal of the whole application, so that it should not be called damaged; not signed by Apple. **It
  needs macOS 13**, as Go 1.27 does. The updater of v0.5 does not look at that: on an older macOS it would install an
  application that does not open. A .dmg made on Windows has programs without permission to run, so it is not made there.
- On Linux the application ID is one for each settings folder; the default of Wails would join two LowNotes with different settings.
- `.github/`: the release, checks, packages and advisories for Go, **written here and never run**. The release checks the signatures
  with the code of the updater before publishing (`release_test.go`). `bundle.yml` opens the .deb, the AppImage and the
  macOS application and keeps a picture of the screen. There is no `.msi` anymore.
- Verified on Windows, reading the packages with other code: names, dependencies, permissions, the hashes of the signatures of
  both architectures. The AppImage was only made with empty libraries. **Nothing was installed or opened on Linux or macOS.**

## Link map, and changes made by other programs (2026-12-22)

- The map is new (`graph-layout.ts` arranges, `graph-canvas.ts` draws on a canvas, `GraphView.svelte` has the controls). The notes of
  a folder stay together in an area with its name; the first folder in which the notes differ counts. The names that fit
  are shown, the most linked notes first, and more with zoom. A click selects a note and shows its links, a double click opens it.
- **Eight folders have a color, the largest ones; the others are gray**: more colors could not be told apart, and one that
  repeats would say that two folders are the same. The name is on every area.
- Places chosen in the map before are not read: they had other measures.
- Creating a link in the map failed in v6 ("invalid link operation history"), as the page leaves out the origin; now it is
  `manual` then. Links written in a note have no remove button anymore: it did nothing.
- `outside.go`: what other programs do in the vault's folder appears by itself, also in the open note, about 1.5 s later. A file
  counts when two looks in a row found it the same, so one that is still being written waits. Paired devices are then synchronized.
- Listing 10,000 notes takes 0.4 to 0.6 s on Windows, so there it waits for a notice of the system and costs nothing meanwhile.
  Linux and macOS list again every second, or less often in large vaults. **That was not tried on either.**
- Verified in the real window with `spikes/pairing-interop/gui-map.ts` on a copy of 143 notes.

## AI brain and permission of AI apps (2026-12-22)

- `brain.go`: `open_brain` and the five tools that change notes, from the proposal for v0.5 (#127), and the notes a brain starts
  with. `skills/brain.md` is what an AI reads about keeping it. `mcpaccess.go`: the permission of each app, kept in
  `mcp.clients` of the settings, by the name in `clientInfo`. An app that nobody decided about waits up to 45 s for the
  answer, as AI apps give up after a minute; the window comes to the front with its first request, not when it connects.
- **A permission by app instead of the "Allow changes" switch of #127**, and one that only covers the folder `AI Brain`. The tools are always
  listed: a refused call tells the AI what the user can change, which a missing tool does not.
- Turning a brain on does not give any app a permission. Regenerating the token takes them all back.
- **`[[Name]]` finds a note of another folder by its path or title, not by its file name**, unlike Obsidian, so AIs write links that lead
  nowhere. The tools answer with `links_without_note`. The rule itself cannot change without v0.5: devices rewrite links alike.
- Names that differ only in case are refused on Linux too: a new `B.md` beside `b.md` renamed the older note there.
- The first checks on GitHub found that, a socket address too long for macOS (now in `/tmp`), and two tests that assumed too much.
- Verified in the real window with `spikes/pairing-interop/gui-brain.ts`, and by three AIs in turn that had only the tools (`ai.ts`):
  what the first one saved, the second one, which knew nothing, used in its answers. `append_to_note` with a heading, `not_in_index` and the
  text about notes of the user come from what they stumbled on. **Not tried with Claude Desktop, Claude Code or another real AI app.**
- **Links keep their accents.** v0.5 writes `[[Decis%C3%B5es/x]]` for every link with a letter outside ASCII, even when nothing moved. Now a
  link that leads to the right note stays as it was written, and a rename writes the letters. When two devices wrote a link at the
  same time the result is spelled as in v0.5: with two opinions, both versions would correct each other for ever. A paired v0.5 still
  encodes them. Tried with `refs.ts`, v0.5 with v6 and v6 with v6.
- Closing the window to the tray on a Linux without a tray (no `StatusNotifierWatcher`, as in GNOME) leaves only starting LowNotes again to
  get it back, as in v0.5.
