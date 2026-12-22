# Architecture

LowNotes is a Go application with [Wails 3](https://v3.wails.io/). A Svelte 5 interface runs in the system WebView and talks to the Go process through one bound method and events. The Go process owns every file in the vault, the collaborative (CRDT) state, credentials and the P2P network. It has no C code (`CGO_ENABLED=0`), and the built interface is embedded in the program.

```mermaid
flowchart LR
    subgraph WebView["Interface (src/)"]
        Page["routes/+page.svelte<br/>app state, events"]
        Editor["Editor.svelte<br/>CodeMirror + Yjs"]
        Side["Sidebar, Graph, Settings,<br/>History, Assistant"]
    end
    subgraph Go["Go process"]
        Bridge["main.go<br/>window, tray, Bridge"]
        Cmd["backend/commands.go<br/>commands by name"]
        Struct["files.go, catalog.go, structure.go<br/>identities, moves, deletes"]
        Crdt["crdt.go, notetx.go<br/>Yjs documents, durable saves"]
        Store["storage.go<br/>atomic writes, backups"]
        Net["internal/p2p<br/>Iroh QUIC sync"]
        Cred["internal/local<br/>OS credential store"]
    end
    Page -- "invoke()" --> Bridge --> Cmd
    Net -- "events: p2p:*" --> Page
    Cmd --> Struct --> Store
    Cmd --> Crdt --> Store
    Cmd --> Cred
    Net --> Struct
    Net --> Crdt
```

## Interface (`src/`)

| Area | Files |
| --- | --- |
| Shell and layout | `src/routes/+page.svelte` |
| Shell state: P2P session, presence, updates, recovery notices, permission of AI apps | `src/lib/state/` |
| In-app dialogs | `src/lib/dialogs.svelte.ts`, `components/AppDialog.svelte` |
| Title bar and application menus | `components/TitleBar.svelte`, `src/lib/app-menu.ts`, `state/window-frame.svelte.ts`; `menubar.go` on macOS |
| Right-click menus | `src/lib/context-menu.svelte.ts`, `menu.ts`, `components/ContextMenu.svelte`, `MenuList.svelte` |
| Editor and preview, collaboration, presence | `src/lib/components/Editor.svelte`, `editor-collaboration.ts`, `presence.ts` |
| Markdown rendering (markdown-it, Mermaid) | `src/lib/markdown.ts`, `mermaid-renderer.ts`, `preview-links.ts` |
| Excalidraw drawings: blocks in notes, the canvas (React, loaded on demand), fonts served by `vite.config.js` | `src/lib/drawing-blocks.ts`, `excalidraw.ts`, `components/DrawingEditor.svelte` |
| Link map: arrangement and drawing | `src/lib/graph-layout.ts`, `graph-canvas.ts`, `components/GraphView.svelte` |
| Every command of the Go process | `src/lib/api.ts`, `src/lib/types.ts` |
| Bridge to Wails, under the names of the Tauri modules it replaced (`@tauri-apps/*`, mapped in `vite.config.js`) | `src/lib/native/` |
| Translations | `src/lib/i18n/` (en-US, pt-BR, es-ES) |
| Word/PDF export, loaded on demand | `document-export.ts`, `docx-export.ts`, `pdf-export.ts` |

The interface never reads the vault directly. Settings arrive through `AppSettings.forFrontend()`, which removes secrets.

## Go process

| Area | Files |
| --- | --- |
| Window, tray, single instance, the `Bridge` and what the backend needs from the desktop (`host`) | `main.go`, `menubar.go`, `foreground_*.go` |
| Commands of the interface, by name | `internal/backend/commands.go` |
| Settings and credentials | `settings.go`, `credentials.go`; `internal/local/` |
| "Open with LowNotes" entries and launch arguments | `openwith*.go` |
| Atomic storage and recovery notices | `storage.go` |
| Vault listing, the lock of a vault and its open files | `vault.go`, `files.go` |
| Stable note identities, deletes, moves | `catalog.go`, `structure.go` |
| Collaborative state and durable saves | `crdt.go`, `notetx.go`, `live.go` |
| Changes made by other programs in the vault's folder | `outside*.go` |
| History, trash, retention | `history.go`, `retention.go` |
| Links, references, map | `links.go`, `linkops.go`, `references.go`, `refsync.go` |
| Images | `images.go`, `imagehosts.go`, `shrink.go`, `oldimages.go`, `export.go` |
| Assistant | `assistant.go`, `provider.go`, `notesearch.go`, `websearch.go`, `chathistory.go` |
| MCP server for AI apps, their permissions and the AI brain ([MCP.md](MCP.md)) | `mcp.go`, `mcpaccess.go`, `brain.go`, `skills/brain.md` |
| The `lownotes-mcp` bridge that AI apps start | `cmd/lownotes-mcp/`, `internal/mcplink/` |
| P2P sync ([SYNC-PROTOCOL.md](SYNC-PROTOCOL.md)) | `network.go`; `internal/p2p/`, where only `iroh.go` knows the library |
| Updates | `updates.go`; `internal/updates/` |
| Diagnostic log | `internal/diagnostics/` |
| A backend without a window, for tests against another LowNotes | `cmd/headless/` |

Files without a folder are in `internal/backend/`.

`third_party/go-iroh` is a copy of go-iroh with fixes that LowNotes needs; `third_party/go-iroh.patch` has the differences.

### Goroutines and locks

- Wails runs every command in its own goroutine, never on the thread of the window.
- `openVault.do` is the only way to a vault's files. One change runs at a time: a local edit, an edit from another device or a structural change. After a change that failed, the next one begins by completing what it left.
- The settings are guarded by `App.mu`. `App.netMu`, which serializes restarts of the network, is taken before it.
- `lownotes-mcp` is a separate console process. It only passes lines between the AI app and LowNotes and never opens the vault, so every read goes through the app's locks and recovery.

### Durability

- `storage.go` writes through a temporary file and atomic replace, keeping a validated `.bak`.
- A save records a durable intent (`notetx.go`) before updating the Yjs state and the Markdown, so an interrupted save completes or is preserved on the next start.
- Creation, moves and link removals use their own pending intents under `.lownotes/`.

### Published builds

A build with `lownotes/internal/local.Published=yes`, as the release makes, uses the settings and credentials of the installed LowNotes. Every other build keeps its own, so a development build does not touch your notes' settings. `LOWNOTES_CONFIG_DIR` chooses another folder for either.

## Data on disk

| Location | Content |
| --- | --- |
| Vault folder | Markdown notes, assets |
| `.lownotes/crdt/` | Yjs document state per note |
| `.lownotes/catalog.json` | Structural history: creation, moves, deletions, restores |
| `.lownotes/link-operations.json`, `links.json` | Map link operations and their projection |
| `.lownotes/versions/`, `trash/` | Local history and trash (not synced) |
| App config dir `settings.json` | Preferences and credential references (no secrets) |
| OS credential store | Vault identity, pairing token, provider and search keys, MCP access token |
| A socket of the user (macOS, Linux) or a named pipe (Windows) | MCP endpoint while the server runs |

See [SYNC-PROTOCOL.md](SYNC-PROTOCOL.md) for how vaults converge and [THREAT-MODEL.md](THREAT-MODEL.md) for the security boundaries. [history/V6-PORT.md](history/V6-PORT.md) has the decisions of the move from Rust and Tauri to Go and Wails.
