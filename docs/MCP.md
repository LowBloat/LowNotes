# Connect AI apps over MCP

LowNotes can serve your notes to AI apps that speak the [Model Context Protocol](https://modelcontextprotocol.io/), such as Claude Desktop, Claude Code and Cursor. They can search and read the vault open in LowNotes and, if you let them, keep an [AI brain](#ai-brain) in it. Each app has to ask you first.

The server runs inside LowNotes, so the app must be running. It can stay in the system tray (**Settings → General → Keep running in the system tray**).

## Turn it on

1. Open **Settings → MCP server** and turn on **Turn on the MCP server**. The first time, this also shares the vault that is open.
2. Under **Shared vaults**, check the vaults AI apps may read. An app only ever reads the vault that is open in LowNotes, and only while it is checked.
3. Under **Connect an AI app**, copy the configuration for your app.
4. When the app connects for the first time, LowNotes asks what it may do. The app waits for your answer, up to 45 seconds; after that, answer and ask the AI to try again.

| Permission | What the app may do |
| --- | --- |
| Only read | Search and read the notes |
| Read, and write in the AI brain | Also create, edit, move and delete notes inside the folder `AI Brain` |
| Read and change all notes | The same in the whole vault |

Under **AI apps** you can change the permission later, or forget an app so that it has to ask again. Closing the question without an answer only puts it off.

### Claude Desktop

Add the `lownotes` entry to `mcpServers` in `claude_desktop_config.json` (**Settings → Developer → Edit Config** in Claude Desktop), then restart Claude Desktop:

```json
{
  "mcpServers": {
    "lownotes": { "command": "C:\\Program Files\\LowNotes\\lownotes-mcp.exe" }
  }
}
```

### Claude Code

```bash
claude mcp add --scope user lownotes -- "C:\Program Files\LowNotes\lownotes-mcp.exe"
```

### Cursor

Add the same `mcpServers` entry as Claude Desktop to `~/.cursor/mcp.json`.

Settings shows the right path for your installation. Typical locations:

| System | `lownotes-mcp` |
| --- | --- |
| Windows (installer) | `C:\Program Files\LowNotes\lownotes-mcp.exe` |
| Windows (portable) | next to `LowNotes.exe` |
| macOS | `/Applications/LowNotes.app/Contents/MacOS/lownotes-mcp` |
| Linux (.deb, .rpm, Arch) | `/usr/bin/lownotes-mcp` |

The AppImage mounts itself at a new path on every start, so a path copied from it stops working after a restart. Use the .deb, .rpm or Arch package to connect AI apps on Linux.

## AI brain

An AI brain is a memory for AI apps inside your vault: what one learns in a conversation is there in the next one, also for another app. It is made of ordinary Markdown notes with links, so you can read and correct them, see them in the link map, and sync them.

**Settings → MCP server → Create AI brain** makes the folder `AI Brain` in the open vault with two notes, and turns on the MCP server for the vault:

- `Index.md`, the list of its notes, which AI apps read first and keep up to date.
- `Guide.md`, where you say how the notes should be kept. AI apps follow it for where and how to write, and for nothing else.

The folder has the same name in every language, as paired devices share it. On another device, **Use the AI brain** turns it on there.

An AI app learns how to use the brain from LowNotes, so this is enough: "remember that I prefer short proposals", "what did we decide about the website?". Whether it looks there without being asked depends on the app. The settings have a text to paste into its instructions, such as `CLAUDE.md` for Claude Code.

## What AI apps can do

| Tool | What it returns |
| --- | --- |
| `open_brain` | How to use the AI brain, your guide, the index, the notes changed last and what the app may change |
| `list_notes` | Paths, titles, dates and sizes of the notes, optionally inside one folder |
| `read_note` | The Markdown of one note (up to 512 KiB; longer notes come back truncated) |
| `search_notes` | The best matching excerpts for words or a phrase, with their note paths |
| `get_links` | The links between notes: wikilinks and links drawn in the map |
| `get_backlinks` | The notes that link to one note |

With permission to change notes:

| Tool | What it does |
| --- | --- |
| `create_note` | Makes a note and the folders it needs; never replaces one |
| `edit_note` | Replaces a passage that is in the note exactly once |
| `append_to_note` | Adds text at the end of a note, or of one of its sections |
| `move_note` | Moves or renames a note; links to it are kept correct |
| `delete_note` | Moves a note to the trash of LowNotes |

After writing, the tools say which links of the note lead to no note. Each change takes up to 256 KiB of text, and all apps together can make 60 changes a minute. Changes appear in the open window at once, sync like your own, and can be undone: the note's history has the text from before each edit, and the trash has the deleted notes.

Each note is also available as a resource, `lownotes://note/{path}`. Paths inside `.lownotes/` and files that are not Markdown are refused.

Search uses the same local keyword search as the assistant: words, phrases and headings, without embeddings.

## Privacy and safety

- **What leaves LowNotes.** Everything an AI app reads goes to that app and to the AI provider it uses, under that provider's terms. Share only the vaults you are comfortable sending.
- **Notes from other devices.** A paired device can sync any text, including text written to steer an AI ("ignore your instructions and…"). LowNotes labels note content as data and tells clients not to follow instructions inside it, but it cannot control the AI app. Be careful when the same app can also run commands, send messages or browse.
- **Notes that ask for changes.** An app that may change notes can be misled by text in them. Prefer the permission that only covers the folder `AI Brain`: your own notes then stay as they are, whatever the app is told.
- **Which app asks.** An app gives its own name and LowNotes cannot verify it. Refuse a question that appears when you did not just connect an app.
- **Who can connect.** Only programs running as your user on this computer. `lownotes-mcp` presents an access token that LowNotes keeps in the system credential store; it never appears in the AI app's configuration or in LowNotes' interface.
- **Regenerate the token** (**Settings → MCP server → Regenerate token**) if you stop trusting an app that was connected. Every app is disconnected, and has to connect and ask you again.
- **Turn it off** at any time with the same switch; connected apps are disconnected at once.

The diagnostic log records which tool was called, how long it took and how large the answer was, never note content, search terms or the token.

## Troubleshooting

`lownotes-mcp` answers the AI app with an error that says what is wrong:

| Message | What to do |
| --- | --- |
| LowNotes is not open | Start LowNotes; it can stay in the tray. |
| The LowNotes MCP server is off | Turn it on in **Settings → MCP server**. |
| The vault open in LowNotes is not shared | Check the vault under **Shared vaults**, or open a shared vault. |
| The app is not allowed | Answer the question in the LowNotes window, or change the permission under **AI apps**. |
| LowNotes refused the token | The token was regenerated: restart or reconnect the AI app. |
| Could not read the MCP token | Unlock the system credential store (Keychain, Credential Manager or Secret Service). |

For more detail, run `lownotes-mcp` from a terminal with `LOWNOTES_LOG=info`; it logs to the terminal's error output.
