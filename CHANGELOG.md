# Changelog

All notable changes to LowNotes are documented here. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses [Semantic Versioning](https://semver.org/).

Releases up to 0.3.5 are described on the [GitHub releases page](https://github.com/LowBloat/LowNotes/releases).

## [Unreleased]

## [6.0.0] - 2026-12-22

LowNotes now runs on Go and Wails instead of Rust and Tauri. It takes the place of version 0.5 with the same notes, settings, vaults and paired devices, and syncs with devices that still have 0.5.

### Added
- **AI brain.** **Settings → MCP server → Create AI brain** makes a folder in the vault where Claude and other AI apps keep what they should remember, as ordinary linked notes. See [how to set it up](https://github.com/LowBloat/LowNotes/blob/main/docs/MCP.md).
- **AI apps ask before they get in.** When an app connects over MCP for the first time, LowNotes asks what it may do: only read, also write in the AI brain, or change all notes. Apps that were already connected have to ask too.
- **AI apps can change notes**, with that permission: create, edit, append, move and delete to the trash. The history keeps the text from before each edit ([#105](https://github.com/LowBloat/LowNotes/issues/105)).
- **Changes made by other programs show up by themselves**, in the sidebar and in the open note.

### Changed
- **New link map.** The notes of a folder stay together in an area with its name, names no longer cover each other, and a click shows the links of a note.
- **New default theme** in the colors of the LowNotes logo. The LowBloat theme is still in **Settings**.
- **macOS 13 or later is required.** On an older macOS, stay on version 0.5.4: LowNotes 6 does not open there. Your notes are not affected.
- LowNotes 6 syncs with version 0.3.4 and later.

### Removed
- The Windows `.msi` installer. Use the setup `.exe`; installed copies update by themselves.
- The zoom level and the places of notes moved in the old map are not carried over from 0.5.

### Fixed
- **Links keep their accents.** A link such as `[[Decisões/Preço]]` was rewritten as `[[Decis%C3%B5es/Pre%C3%A7o]]`, even when nothing had moved.
- **Notes no longer disappear** when a rename only changes upper and lower case, when another folder takes the path of their folder, or when their folder leaves a folder that was deleted on another device.
- Restoring from the trash no longer hangs on folders that were moved into each other.
- Mermaid diagrams are no longer cut off with reduced motion turned on, and a failed export says why.

### Security
- npm packages with high and critical advisories were updated. The Rust packages, and their advisories, are gone.

## [0.5.4] - 2026-11-27

### Changed
- **New LowNotes logo.** The app, installer, tray and favicon icons use the new LowNotes mark from the LowBloat family: a yellow tile with a folded note.

## [0.5.3] - 2026-11-13

### Fixed
- **Folders open the way they were left.** The sidebar remembers which folders are collapsed in each vault, in the settings file, instead of opening every folder expanded at each start. Renaming a folder keeps it collapsed; folders deleted since are forgotten.
- **New versions show up within a minute.** The app checks every minute instead of every 10, and again when the window comes back from the tray. A check that hung (after sleep or a network change) no longer blocks the later ones, and checks no longer keep their discarded results in memory. After its dialog closes, a found version stays on offer in the title bar (**Restart to update**), and a newer release replaces it as soon as it is published.

## [0.5.2] - 2026-11-11

### Fixed
- **Automatic updates on Linux `.deb` and `.rpm` installs.** They were only told a new version existed: the release published no updater signature or manifest entry for them, and the app treated them as owned by the package manager. Now, when dpkg or rpm really owns the binary and it was built as that package, the update installs the new package itself (pkexec asks for the administrator password), like Windows, macOS and the AppImage. The Arch package, Flatpak, Snap and portable copies keep the download link.
- **Updates show up much sooner.** The app checked every six hours; it now checks every 10 minutes and when the window regains focus, downloads the update in the background and only then shows the dialog, whose **Restart now** installs it right away. Each version is announced once instead of at every check.

## [0.5.1] - 2026-11-10

### Changed
- The interface follows the LowBloat design system like the other LowBloat apps: Inter for text and Cascadia Mono for code, square corners, no decorative shadows, blur or entrance animations, and a green signal bar on the open note.
- New logo: the LowNotes mark from the LowBloat brand set replaces the pixel-art grimoire in the app, installer, tray, title bar and welcome screens.

### Security
- The bundled SQLite moves to 3.54.1 with rusqlite 0.41 (RUSTSEC-2026-0459); pulldown-cmark 0.13.6 fixes quadratic parsing of nested image wiki links that a synced note could trigger (RUSTSEC-2026-0433); the updater 2.14.1 unpacks bundles with zip 9 (RUSTSEC-2026-0429 and the older zip advisories); rmcp 3.9.0 clears RUSTSEC-2026-0462 ([#120](https://github.com/LowBloat/LowNotes/pull/120)).

## [0.5.0] - 2026-10-29

### Added
- Excalidraw drawings inside notes. **Drawing** in the editor toolbar adds one and opens a full-screen canvas; the preview shows it and opens it on click. Drawings are stored as `excalidraw` code blocks, sync and merge like the rest of the note, and are embedded in Word and PDF exports ([#98](https://github.com/LowBloat/LowNotes/issues/98)).
- An MCP server for AI apps such as Claude Desktop, Claude Code and Cursor. It is off by default; **Settings → MCP server** turns it on, chooses the shared vaults and shows the configuration to copy. Apps launch the bundled `lownotes-mcp` program and can list, search and read the open vault and its links, read-only, while LowNotes runs or sits in the tray. The access token stays in the system credential store ([#101](https://github.com/LowBloat/LowNotes/issues/101), [#102](https://github.com/LowBloat/LowNotes/issues/102), [#103](https://github.com/LowBloat/LowNotes/issues/103), [#104](https://github.com/LowBloat/LowNotes/issues/104)).

### Security
- pulldown-cmark 0.13.5 fixes RUSTSEC-2026-0414, where crafted wiki links in a synced note could make the link index parse for an exponential time ([#110](https://github.com/LowBloat/LowNotes/issues/110)); nanoid 3.3.20 replaces the vulnerable copies pinned by Excalidraw.

## [0.4.2] - 2026-10-24

### Added
- A title bar in the LowBloat style with File, Edit, View and Help menus and themed window buttons on Windows and Linux. macOS keeps its traffic lights and gets the same menus in the menu bar. Alt or F10 moves to the menus; Ctrl+N creates a note and Ctrl+, opens Settings; Help → Check for updates works even with automatic checks off ([#84](https://github.com/LowBloat/LowNotes/issues/84)).
- Right-click menus in the note tree (new note or folder here, rename, duplicate, copy link, show in folder, delete), the vault list, the editor (clipboard, formatting, links, find) and the preview (open or copy links and remote images). They work from the keyboard, and the WebView's own menu no longer appears outside text fields ([#85](https://github.com/LowBloat/LowNotes/issues/85)).

### Fixed
- The window no longer flashes white or jumps in size on startup: it stays hidden until the themed interface is ready ([#83](https://github.com/LowBloat/LowNotes/issues/83)).
- Ctrl+B and Ctrl+I format the selection in the editor, as the toolbar tooltips promised ([#85](https://github.com/LowBloat/LowNotes/issues/85)).

## [0.4.1] - 2026-10-21

### Added
- "Open with LowNotes" in the file manager for folders and Markdown files on Windows and Linux, off by default (Settings → System integration). Launching LowNotes with a folder or note opens it, and asks before turning a new folder into a vault ([#75](https://github.com/LowBloat/LowNotes/issues/75)).

### Fixed
- The update dialog renders release notes as formatted Markdown instead of raw text; their links open in the browser ([#73](https://github.com/LowBloat/LowNotes/issues/73)).

### Security
- markdown-it 15.0.3 fixes quadratic-time rendering of crafted link reference definitions and inline HTML, which synced notes could trigger; rustls-webpki and the bundled root certificates no longer trust distrusted intermediates ([#79](https://github.com/LowBloat/LowNotes/pull/79)).

### Development
- The Linux release build can run on a self-hosted runner chosen by the `LINUX_RELEASE_RUNNER` repository variable; `.github/runner` describes the container. The Arch package has its own job, and manual release runs can skip publishing with `dry_run` ([#76](https://github.com/LowBloat/LowNotes/issues/76)).

## [0.4.0] - 2026-10-19

### Added
- Remove a vault from the app's list; its folder and notes stay on disk. Missing folders are flagged ([#35](https://github.com/LowBloat/LowNotes/issues/35)).
- "New code" in Manage Connections invalidates every pair code shared so far ([#7](https://github.com/LowBloat/LowNotes/issues/7)).
- "Load remote images" setting, off by default ([#3](https://github.com/LowBloat/LowNotes/issues/3)).
- Diagnostic log in the app data folder, with "Open log folder" in Settings. It never contains note content, keys or pairing codes ([#23](https://github.com/LowBloat/LowNotes/issues/23)).
- Releases include `SHA256SUMS`, an SPDX SBOM and build provenance attestations ([#34](https://github.com/LowBloat/LowNotes/issues/34)).

### Changed
- Web search services are opt-in; only DuckDuckGo is on by default. Existing settings keep DuckDuckGo and any service configured with a key ([#25](https://github.com/LowBloat/LowNotes/issues/25)).
- In-app dialogs replace the native alert, confirm and prompt windows, which also fixes renaming notes and chats on macOS ([#20](https://github.com/LowBloat/LowNotes/issues/20)).
- The tray menu, the vault folder picker and the palette preview follow the interface language; counts use proper singular and plural forms ([#30](https://github.com/LowBloat/LowNotes/issues/30)).
- Modals take focus, keep Tab inside and return focus when closed; sidebar rows are plain buttons; the vault menu closes on Escape or an outside click ([#24](https://github.com/LowBloat/LowNotes/issues/24)).
- Every conflict copy stays listed until it is opened or dismissed ([#19](https://github.com/LowBloat/LowNotes/issues/19)).
- Offline peers are retried with exponential backoff and report one error instead of one per minute ([#17](https://github.com/LowBloat/LowNotes/issues/17)).
- Pair codes are single use ([#7](https://github.com/LowBloat/LowNotes/issues/7)).
- The AUR recipe is published with real checksums for every release ([#27](https://github.com/LowBloat/LowNotes/issues/27)).

### Performance
- Disk, CRDT and sync work no longer runs on the interface thread, and structural locks are per vault ([#5](https://github.com/LowBloat/LowNotes/issues/5)).
- Typing sends merged updates every 150 ms instead of one native call and durable save per keystroke; the preview follows the text with a short delay and notes are read once when opened ([#15](https://github.com/LowBloat/LowNotes/issues/15), [#16](https://github.com/LowBloat/LowNotes/issues/16)).
- Periodic sync reuses file hashes, skips unchanged CRDT documents, caches titles and slows down for idle peers ([#13](https://github.com/LowBloat/LowNotes/issues/13)).
- The resolved structural catalog is cached ([#18](https://github.com/LowBloat/LowNotes/issues/18)).
- Live collaboration reuses one connection per peer and coalesces queued updates ([#14](https://github.com/LowBloat/LowNotes/issues/14)).

### Fixed
- Links in the preview no longer navigate the app away to a blank page ([#4](https://github.com/LowBloat/LowNotes/issues/4)).
- The update dialog shows the release notes again ([#8](https://github.com/LowBloat/LowNotes/issues/8)).
- A vault identity that cannot be saved no longer goes online and gets replaced on the next start ([#23](https://github.com/LowBloat/LowNotes/issues/23)).
- Restarting the network closes the previous connection endpoint first ([#26](https://github.com/LowBloat/LowNotes/issues/26)).
- File operations on Windows tolerate brief locks from antivirus and indexers ([#50](https://github.com/LowBloat/LowNotes/issues/50)).
- Replaced secrets no longer leave orphaned entries in the OS credential store ([#31](https://github.com/LowBloat/LowNotes/issues/31)).

### Security
- Settings sent to the interface no longer contain the P2P identity, pairing tokens or provider/search API keys; key fields are write-only ([#2](https://github.com/LowBloat/LowNotes/issues/2)).
- A Content Security Policy is enforced, and remote images in notes and assistant messages load only after a click or when enabled in Settings ([#3](https://github.com/LowBloat/LowNotes/issues/3)).
- P2P: unpaired endpoints may only send a small pairing request, packets have size and time limits, the pairing request is bound to the connection identity and tokens are compared in constant time ([#6](https://github.com/LowBloat/LowNotes/issues/6)).
- Export destinations are chosen by a native dialog in the Rust process ([#11](https://github.com/LowBloat/LowNotes/issues/11)); remote images in exports must use HTTPS and public addresses ([#12](https://github.com/LowBloat/LowNotes/issues/12)).
- Dependency updates for rustls and lodash-es advisories; weekly dependency audit and Dependabot ([#10](https://github.com/LowBloat/LowNotes/issues/10)).
- The opener plugin no longer accepts custom file flags from the interface (tauri-plugin-opener 2.7).

### Development
- `bun run version:bump` and `bun run version:check` keep every version-bearing file in sync ([#22](https://github.com/LowBloat/LowNotes/issues/22)).
- CI caches dependencies, runs the interface suite once, checks `rustfmt` and `clippy`, smoke-tests bundling and is reused by the release workflow ([#21](https://github.com/LowBloat/LowNotes/issues/21)).
- Unused dependencies, template leftovers and dead Rust code were removed ([#28](https://github.com/LowBloat/LowNotes/issues/28), [#29](https://github.com/LowBloat/LowNotes/issues/29), [#31](https://github.com/LowBloat/LowNotes/issues/31)).
- Dependency updates: Tauri plugins, iroh 1.3, rusqlite 0.40, base64 0.23, html-escape 0.3 and GitHub Actions.
- Community, security and design documentation ([#32](https://github.com/LowBloat/LowNotes/issues/32), [#33](https://github.com/LowBloat/LowNotes/issues/33)).

[Unreleased]: https://github.com/LowBloat/LowNotes/compare/v6.0.0...HEAD
[6.0.0]: https://github.com/LowBloat/LowNotes/compare/v0.5.4...v6.0.0
[0.5.4]: https://github.com/LowBloat/LowNotes/compare/v0.5.3...v0.5.4
[0.5.3]: https://github.com/LowBloat/LowNotes/compare/v0.5.2...v0.5.3
[0.5.2]: https://github.com/LowBloat/LowNotes/compare/v0.5.1...v0.5.2
[0.5.1]: https://github.com/LowBloat/LowNotes/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/LowBloat/LowNotes/compare/v0.4.2...v0.5.0
[0.4.2]: https://github.com/LowBloat/LowNotes/compare/v0.4.1...v0.4.2
[0.4.1]: https://github.com/LowBloat/LowNotes/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/LowBloat/LowNotes/compare/v0.3.5...v0.4.0
