# Notes for coding agents

LowNotes is a Go desktop app with Wails 3: Svelte 5 + TypeScript in `src/`, Go in `main.go`, `internal/` and `cmd/`. Read [CONTRIBUTING.md](CONTRIBUTING.md) and [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) before changing code.

## Verify every change

```bash
bun install --frozen-lockfile
bun run version:check
bun run check
bun run check:e2e
bun test
python -m unittest discover -s .github/scripts -p "test_*.py"
bun run build
gofmt -l *.go internal cmd
go vet . ./internal/... ./cmd/...
go test . ./internal/... ./cmd/...
bun run test:e2e
```

`bun run build` comes before the Go commands: the program embeds `build/`. Set `CGO_ENABLED=0`. `gofmt` must print nothing. On Linux and macOS add `-tags production,purego,gtk3` or `-tags production,purego` to `go vet` and `go test`. Run `bunx playwright install chromium` once before the e2e suite.

## Rules

- **Locales:** user-facing strings live in `src/lib/i18n/locales/{en-US,pt-BR,es-ES}.ts`. Add every key to all three files; `tests/i18n.test.ts` enforces parity. Counts can use `key_one` variants.
- **Language:** code, comments, documentation, issues and pull requests are in English.
- **Versions:** never edit version numbers by hand. Use `bun run version:bump X.Y.Z`; it updates `package.json` and `packaging/wails/info.json`.
- **Secrets:** never send keys, the vault identity or pairing tokens to the webview. Settings reach the interface through `AppSettings.forFrontend()`.
- **Commands:** the interface calls them by name through `src/lib/api.ts`; they are listed in `internal/backend/commands.go`. They run at the same time, so shared state needs its lock.
- **Your own settings:** never run a published build (`wails3 task release`) for a test without `LOWNOTES_CONFIG_DIR`: it uses the settings of the installed LowNotes. Other builds keep their own.
- **Dialogs:** use `appAlert`, `appConfirm` and `appPrompt` from `src/lib/dialogs.svelte.ts`, never the native `alert`/`confirm`/`prompt`.
- **Menus:** right-click menus go through `openContextMenu` in `src/lib/context-menu.svelte.ts`; outside text fields the WebView's own menu is suppressed.
- **Logging:** use `log/slog` in Go, never `fmt.Print`; never log note content, keys or pairing codes.
- **Page state:** shell state (P2P session, presence, updates, recovery notices) lives in `src/lib/state/`.
- **Windows file operations:** rename and remove through `renamePath`, `removeFile` and `removeAll` in `storage.go`, which retry transient Windows locks.
- **Storage:** writes go through `storage.go` (atomic replace with validated backups) and every change of a vault through `openVault.do`; keep crash recovery working.
- **Sync protocol:** read [docs/SYNC-PROTOCOL.md](docs/SYNC-PROTOCOL.md) before touching `internal/p2p`. Older peers must keep syncing.
- **Dependencies:** keep dependency and version changes separate from fixes. `third_party/go-iroh.patch` has the changes to go-iroh: keep it equal to the copy.
