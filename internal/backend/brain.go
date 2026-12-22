package backend

import (
	"cmp"
	_ "embed"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The AI brain: notes that AI apps keep for the user. It is a folder of the
// vault with an index and the user's guide, the tools that change notes, and
// open_brain, which gives an AI at once what it has to know to use them.

const (
	brainFolder = "AI Brain" // the same in every language, as devices share it
	brainGuide  = brainFolder + "/Guide.md"
	brainIndex  = brainFolder + "/Index.md"

	maxBrainGuide  = 16 << 10
	maxBrainIndex  = 128 << 10
	brainRecent    = 15
	mcpChangeLimit = 60 // a minute, for all clients together

	errMcpReadOnly    = cmdError("mcp.changesNotAllowed")
	errMcpOnlyBrain   = cmdError("mcp.onlyBrain")
	errMcpManyChanges = cmdError("mcp.tooManyChanges")
)

//go:embed skills/brain.md
var brainText string

// changeBudget stops an AI app that went astray from rewriting a vault at once.
type changeBudget struct {
	mu     sync.Mutex
	recent []time.Time
}

func (b *changeBudget) take(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.recent = slices.DeleteFunc(b.recent, func(at time.Time) bool { return now.Sub(at) >= time.Minute })
	if len(b.recent) >= mcpChangeLimit {
		return false
	}
	b.recent = append(b.recent, now)
	return true
}

func inBrain(path string) bool {
	folder, _, inside := strings.Cut(path, "/")
	return inside && strings.EqualFold(folder, brainFolder)
}

// mcpChange is a change that an AI app makes in the vault.
type mcpChange struct {
	mcpVault
	app *App
}

func (c mcpChange) may(path string) error {
	if c.access != accessAll && !inBrain(path) {
		return errMcpOnlyBrain
	}
	return nil
}

// existing accepts the path of a note that AI apps may change.
func (c mcpChange) existing(asked string) (string, error) {
	path, err := mcpNotePath(asked)
	if err != nil {
		return "", err
	}
	if !validVaultPath(path) {
		return "", errMcpInvalidPath
	}
	if err := c.may(path); err != nil {
		return "", err
	}
	if _, err := c.files.containedPath(path); err != nil {
		return "", err
	}
	_, err = readNoteFile(c.files.root, path) // before, so that a wrong path is no failed change
	return path, err
}

// fresh accepts the path of a note that is still to exist.
func (c mcpChange) fresh(asked string) (string, error) {
	path := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(asked), `\`, "/"), "/")
	if !isMarkdown(path) {
		path += ".md"
	}
	if err := checkDraftPath(path); err != nil {
		return "", err
	}
	return path, c.may(path)
}

// rewrite gives a note another text. Whoever has it open sees the change.
func (c mcpChange) rewrite(path string, change func(text string) (string, error)) error {
	return c.do(func(f *files) error {
		doc, err := f.noteDoc(path)
		if err != nil {
			return err
		}
		before := textOf(doc)
		text, err := change(before)
		if err != nil {
			return err
		}
		if len(text) > maxNoteBytes {
			return cmdError("errors.noteTooLarge")
		}
		// The history has the text from before every change of an AI, also when
		// it makes many in a minute.
		if err := f.keepVersion(path, []byte(before), text, true); err != nil {
			return err
		}
		state, changed, err := f.replaceNote(path, text)
		if err == nil && changed {
			c.app.emitCrdt(c.id, path, state)
			c.app.broadcastNote(c.id, path)
		}
		return err
	})
}

// written tells an AI which links of the note it wrote lead nowhere.
func (c mcpChange) written(path string) map[string]any {
	result := map[string]any{"path": path}
	text, err := readNoteFile(c.files.root, path)
	if err != nil {
		return result
	}
	tokens := wikilinkTokens(text)
	if len(tokens) == 0 {
		return result // and no link to say something about
	}
	items, err := c.items()
	if err != nil {
		return result
	}
	lost := []string{}
	for _, token := range tokens {
		if _, found := resolveTarget(items, path, token); !found && !slices.Contains(lost, token) && len(lost) < 50 {
			lost = append(lost, token)
		}
	}
	result["links_without_note"] = lost
	return result
}

// appendTo adds content at the end of the text, or of the section with a heading.
func appendTo(text, heading, content string) string {
	heading = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(heading), "#"))
	at := len(text)
	if heading != "" {
		level, offset, last, fenced := 0, 0, -1, false
		for line := range strings.Lines(text) {
			if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				fenced = !fenced
			}
			depth := 0
			if !fenced {
				depth = headingLevel(line)
			}
			if level > 0 && depth > 0 && depth <= level {
				break
			}
			if level == 0 && depth > 0 && strings.EqualFold(strings.TrimSpace(strings.Trim(strings.TrimSpace(line), "#")), heading) {
				level = depth
			}
			offset += len(line)
			if level > 0 && strings.TrimSpace(line) != "" {
				last = offset
			}
		}
		if last < 0 {
			return strings.TrimLeft(strings.TrimRight(text, "\n")+"\n\n## "+heading+"\n\n"+content+"\n", "\n")
		}
		at = last
		if line := text[strings.LastIndex(strings.TrimSuffix(text[:at], "\n"), "\n")+1 : at]; headingLevel(line) > 0 {
			content = "\n" + content // a section without text
		}
	}
	if strings.HasSuffix(text, "\n") && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return joinLines(text[:at], content) + text[at:]
}

func joinLines(before, after string) string {
	if before != "" && !strings.HasSuffix(before, "\n") {
		before += "\n"
	}
	return before + after
}

func headingLevel(line string) int {
	level := len(line) - len(strings.TrimLeft(line, "#"))
	if level > 6 || level == 0 || !strings.HasPrefix(line[level:], " ") {
		return 0
	}
	return level
}

type (
	mcpCreateArgs struct {
		Path    string `json:"path" jsonschema:"Path of the new note inside the vault, for example \"AI Brain/Projects/Website.md\". Missing folders are created."`
		Content string `json:"content" jsonschema:"The Markdown of the note, at most 256 KiB."`
	}
	mcpEditArgs struct {
		Path    string `json:"path" jsonschema:"Path of the note inside the vault, as list_notes or search_notes return it."`
		OldText string `json:"old_text" jsonschema:"Text to replace, copied exactly from the note. It must appear exactly once."`
		NewText string `json:"new_text" jsonschema:"The replacement. Empty removes old_text."`
	}
	mcpAppendArgs struct {
		Path    string `json:"path" jsonschema:"Path of the note inside the vault, as list_notes or search_notes return it."`
		Content string `json:"content" jsonschema:"Markdown to add. It starts on a new line."`
		Heading string `json:"heading,omitempty" jsonschema:"Add it at the end of the section with this heading instead, for example \"Projects\". The section is made if it is missing."`
	}
	mcpMoveArgs struct {
		Path    string `json:"path" jsonschema:"Current path of the note inside the vault."`
		NewPath string `json:"new_path" jsonschema:"New path of the note. Missing folders are created."`
	}
)

func (a *App) addBrainTools(server *mcp.Server) {
	addMcpTool(a, server, "open_brain", "Start here. Returns the AI brain of the vault: how to use it, the user's guide, the index of its notes, "+
		"the notes changed last, and what you may change. Call it at the start of a conversation that can build on earlier ones, "+
		"when the user asks about something they told an AI before, and before you save anything.",
		func(v mcpVault, _ struct{}) (map[string]any, error) { return a.openBrain(v) })

	addMcpChange(a, server, "create_note", false, "Create a Markdown note. Fails if a note already exists at the path: change that one with edit_note or append_to_note.",
		func(c mcpChange, args mcpCreateArgs) (map[string]any, error) {
			path, err := c.fresh(args.Path)
			if err != nil {
				return nil, err
			}
			if err := (NoteDraft{path, args.Content}).check(); err != nil {
				return nil, err
			}
			err = c.do(func(f *files) error { return f.createItem(path, &args.Content, c.device) })
			return c.written(path), err
		})
	addMcpChange(a, server, "edit_note", true, "Replace one passage of a note. old_text must be in the note exactly once, so read the note first. What the user types meanwhile elsewhere in the note stays.",
		func(c mcpChange, args mcpEditArgs) (map[string]any, error) {
			path, err := c.existing(args.Path)
			if err != nil {
				return nil, err
			}
			if args.OldText == "" || args.OldText == args.NewText || max(len(args.OldText), len(args.NewText)) > maxDraftBytes {
				return nil, cmdError("ai.invalidEdit")
			}
			err = c.rewrite(path, func(text string) (string, error) { return replaceOnce(text, args.OldText, args.NewText) })
			return c.written(path), err
		})
	addMcpChange(a, server, "append_to_note", false, "Add Markdown at the end of a note, or of one of its sections, such as a line under a heading of the index.",
		func(c mcpChange, args mcpAppendArgs) (map[string]any, error) {
			path, err := c.existing(args.Path)
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(args.Content) == "" || len(args.Content) > maxDraftBytes {
				return nil, cmdError("ai.invalidDraft")
			}
			err = c.rewrite(path, func(text string) (string, error) {
				return appendTo(text, args.Heading, args.Content), nil
			})
			return c.written(path), err
		})
	addMcpChange(a, server, "move_note", true, "Move or rename a note. Links to it in other notes are kept correct.",
		func(c mcpChange, args mcpMoveArgs) (map[string]any, error) {
			path, err := c.existing(args.Path)
			if err != nil {
				return nil, err
			}
			to, err := c.fresh(args.NewPath)
			if err != nil {
				return nil, err
			}
			return map[string]any{"path": to}, c.do(func(f *files) error { return f.renameItem(path, to, c.device) })
		})
	addMcpChange(a, server, "delete_note", true, "Move a note to the trash of LowNotes, where the user can restore it. Ask the user before you delete a note.",
		func(c mcpChange, args mcpNoteArgs) (map[string]any, error) {
			path, err := c.existing(args.Path)
			if err != nil {
				return nil, err
			}
			return map[string]any{"deleted": path}, c.do(func(f *files) error { return f.deleteItem(path, c.device) })
		})
}

func addMcpChange[T any](a *App, server *mcp.Server, name string, destructive bool, description string, run func(c mcpChange, args T) (map[string]any, error)) {
	closed := false
	hints := &mcp.ToolAnnotations{DestructiveHint: &destructive, OpenWorldHint: &closed}
	addMcpToolWith(a, server, name, description, hints, func(v mcpVault, args T) (map[string]any, error) {
		if v.access == accessRead {
			return nil, errMcpReadOnly
		}
		if !a.mcp.changes.take(time.Now()) {
			return nil, errMcpManyChanges
		}
		result, err := run(mcpChange{v, a}, args)
		if err == nil {
			a.host.Emit("vault:changed", nil)
			a.syncNow(v.id)
		}
		return result, err
	})
}

func hasBrain(v activeVault) bool {
	_, err := readNoteFile(v.files.root, brainIndex)
	return err == nil
}

func (a *App) openBrain(v mcpVault) (map[string]any, error) {
	items, err := v.items()
	if err != nil {
		return nil, err
	}
	notes := slices.DeleteFunc(slices.Clone(items), func(item VaultItem) bool { return item.IsDir || !isMarkdown(item.Path) })
	slices.SortStableFunc(notes, func(a, b VaultItem) int { return cmp.Compare(b.ModifiedMs, a.ModifiedMs) })
	recent := []map[string]any{}
	for _, note := range notes[:min(brainRecent, len(notes))] {
		recent = append(recent, map[string]any{"path": note.Path, "title": note.Title, "modified": time.UnixMilli(note.ModifiedMs).Format("2006-01-02 15:04")})
	}
	result := map[string]any{
		"today": time.Now().Format("2006-01-02"), "how_to_use": brainText, "folder": brainFolder, "notes_in_vault": len(notes), "recent": recent,
		"you_may_change": map[string]string{
			accessRead:  "Nothing: you can only read. The user can allow changes in LowNotes, under Settings, MCP server, AI apps.",
			accessBrain: "Only notes inside the folder \"" + brainFolder + "\". You can read all the others and link to them. For more, the user can change it in LowNotes, under Settings, MCP server, AI apps.",
			accessAll:   "All notes. Put what you save in \"" + brainFolder + "\" unless the user or the guide says otherwise.",
		}[v.access],
	}
	for name, part := range map[string]struct {
		path  string
		limit int
	}{"guide": {brainGuide, maxBrainGuide}, "index": {brainIndex, maxBrainIndex}} {
		_, text, _, err := v.mcpNote(part.path)
		switch {
		case err == nil:
			content, truncated := cutText(text, part.limit)
			result[name] = map[string]any{"path": part.path, "content": content, "truncated": truncated}
		case errors.Is(err, cmdError("errors.noteNotFound")):
			result[name] = nil
		default:
			return nil, err
		}
	}
	if index, ok := result["index"].(map[string]any); ok {
		if lost := outsideIndex(notes, index["content"].(string)); len(lost) > 0 {
			result["not_in_index"] = lost
		}
	} else {
		result["hint"] = "This vault has no AI brain yet. The user can create it in LowNotes, under Settings, MCP server. " +
			"If you may change notes and the user wants you to remember something, create \"" + brainIndex + "\"."
	}
	return result, nil
}

// outsideIndex has notes of the brain that its index does not lead to.
func outsideIndex(notes []VaultItem, index string) []string {
	listed := map[string]bool{brainIndex: true, brainGuide: true}
	for _, token := range wikilinkTokens(index) {
		if path, ok := resolveTarget(notes, brainIndex, token); ok {
			listed[path] = true
		}
	}
	lost := []string{}
	for _, note := range notes {
		if inBrain(note.Path) && !listed[note.Path] && len(lost) < 20 {
			lost = append(lost, note.Path)
		}
	}
	return lost
}

// createBrain makes the notes that a brain starts with, in the user's language,
// and serves the vault to the AI apps the user allows. What exists stays, such
// as the brain that came from another device.
func (a *App) createBrain(vaultID, guide, index string) error {
	v, err := a.active()
	if err != nil {
		return err
	}
	if v.id != vaultID {
		return cmdError("ai.vaultChanged")
	}
	for _, note := range []NoteDraft{{brainGuide, guide}, {brainIndex, index}} {
		if err := note.check(); err != nil {
			return err
		}
		err := v.do(func(f *files) error { return f.createItem(note.Path, &note.Content, v.device) })
		if err != nil && !errors.Is(err, cmdError("errors.noteExists")) {
			return err
		}
	}
	a.host.Emit("vault:changed", nil)
	a.syncNow(v.id)
	_, err = a.update(func(s *AppSettings) error {
		s.Mcp.Enabled = true
		if !slices.Contains(s.Mcp.VaultIDs, v.id) {
			s.Mcp.VaultIDs = append(slices.Clone(s.Mcp.VaultIDs), v.id)
		}
		return nil
	})
	if err == nil {
		a.applyMcp(false)
	}
	return err
}
