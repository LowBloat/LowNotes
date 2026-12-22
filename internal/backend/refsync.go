package backend

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"
)

// The links in a text follow the notes they lead to. A note's history records
// which identity each link means, anchored to the characters around it; after a
// rename the destination is written again. Port of reference_sync.rs: devices
// that rewrite the same link must write the same operation, or it would appear
// twice, so what is recorded and how authors are derived must not change.

// anchor is a place beside a character, as yrs writes it in JSON.
type anchor struct {
	Item  *anchorItem `json:"item,omitempty"`
	Name  string      `json:"tname,omitempty"` // the end of the whole text
	Assoc int         `json:"assoc"`
}

type anchorItem struct {
	Client uint64 `json:"client"`
	Clock  uint64 `json:"clock"`
}

type binding struct {
	Version   int     `json:"version"`
	Source    string  `json:"source"`
	Target    string  `json:"target"`
	Asset     *string `json:"asset"` // a file that is no note, by its folder
	Start     anchor  `json:"start"`
	End       anchor  `json:"end"`
	Kind      string  `json:"kind"`
	Root      bool    `json:"root"`
	Extension bool    `json:"extension"`
	Suffix    string  `json:"suffix"`
	Original  string  `json:"original"`
}

type rewriteOperation struct {
	Binding     string `json:"binding"`
	Destination string `json:"destination"`
}

const maxDestination = 8192

var vaultRootID = hashHex([]byte("lownotes.reference.vault-root.v1"))

// bindingsOf skips what is not valid: another device wrote it.
func bindingsOf(doc *crdt.Doc) map[string]*binding {
	found := map[string]*binding{}
	entries := doc.GetMap(bindingsMap)
	for _, key := range entries.Keys() {
		value, _ := entries.Get(key)
		raw, ok := value.(string)
		b := &binding{}
		if !ok || len(raw) > 64<<10 || json.Unmarshal([]byte(raw), b) != nil ||
			!isHexID(key) || b.Version != 1 || !isHexID(b.Source) || !isHexID(b.Target) || len(b.Original) > maxDestination {
			continue
		}
		if b.Asset != nil {
			if path, ok := normalizedReference(*b.Asset); !ok || path != *b.Asset {
				continue
			}
		}
		found[key] = b
	}
	return found
}

// destinationsWritten lists, by link, what devices wrote for it.
func destinationsWritten(doc *crdt.Doc) map[string][]string {
	found := map[string][]string{}
	operations := doc.GetMap(operationsMap)
	for _, key := range operations.Keys() {
		value, _ := operations.Get(key)
		raw, ok := value.(string)
		var op rewriteOperation
		if ok && len(raw) <= 16<<10 && json.Unmarshal([]byte(raw), &op) == nil && op.Destination != "" && len(op.Destination) <= maxDestination {
			found[op.Binding] = append(found[op.Binding], op.Destination)
		}
	}
	return found
}

// cloneAs copies a document for the author of one maintenance change.
func cloneAs(doc *crdt.Doc, client crdt.ClientID) (*crdt.Doc, error) {
	copied := crdt.New(crdt.WithClientID(client))
	return copied, crdt.ApplyUpdateV1(copied, doc.EncodeStateAsUpdate(), nil)
}

func anchorAt(text *crdt.YText, index, assoc int) anchor {
	position := crdt.CreateRelativePositionFromIndex(text, index, assoc)
	if position.Item == nil {
		return anchor{Name: textName, Assoc: assoc}
	}
	return anchor{Item: &anchorItem{uint64(position.Item.Client), position.Item.Clock}, Assoc: assoc}
}

// locate finds where an anchor is now, in UTF-16 units.
func (a anchor) locate(doc *crdt.Doc) (int, bool) {
	if a.Item == nil {
		if a.Name != textName {
			return 0, false
		}
		if a.Assoc < 0 {
			return 0, true
		}
		return doc.GetText(textName).Len(), true
	}
	id := crdt.ID{Client: crdt.ClientID(a.Item.Client), Clock: a.Item.Clock}
	at, ok := crdt.ToAbsolutePosition(doc, crdt.RelativePosition{Item: &id, Assoc: 0})
	if !ok || at.Name != textName {
		return 0, false
	}
	visible := crdt.CreateRelativePositionFromIndex(doc.GetText(textName), at.Index, 0)
	if visible.Item != nil && *visible.Item == id {
		if a.Assoc < 0 {
			return at.Index + 1, true
		}
		return at.Index, true
	}
	// The character was deleted, and the library counts from the start of the
	// deleted run. A character put right after it, in a copy, is in its place.
	copied, err := cloneAs(doc, 1)
	if err != nil {
		return 0, false
	}
	probe := binary.AppendUvarint([]byte{1, 1, 0, 0, 0x84}, a.Item.Client) // client 0, a text with a left neighbor
	probe = append(binary.AppendUvarint(probe, a.Item.Clock), 1, 'x', 0)
	if crdt.ApplyUpdateV1(copied, probe, nil) != nil {
		return 0, false
	}
	at, ok = crdt.ToAbsolutePosition(copied, crdt.RelativePosition{Item: &crdt.ID{}, Assoc: 0})
	return at.Index, ok && at.Name == textName
}

// span is the part of the text between the anchors of a link, in bytes.
func (b *binding) span(doc *crdt.Doc, content string) (start, end int, ok bool) {
	from, known := b.Start.locate(doc)
	to, found := b.End.locate(doc)
	if !known || !found {
		return 0, 0, false
	}
	start, ok = byteIndex(content, from)
	if ok {
		end, ok = byteIndex(content, to)
	}
	return start, end, ok && start < end
}

func byteIndex(content string, units int) (int, bool) {
	offset := 0
	for i, r := range content {
		if offset >= units {
			return i, offset == units
		}
		offset++
		if r > 0xffff {
			offset++
		}
	}
	return len(content), offset == units
}

// normalizedReference is the path without "." and "..", if it stays inside.
func normalizedReference(path string) (string, bool) {
	normal, ok := normalizedPath(path)
	return normal, ok && !strings.ContainsFunc(normal, func(r rune) bool { return r == ':' || r == '\\' || unicode.IsControl(r) })
}

// splitDestination separates the path from "#section" or "?query".
func splitDestination(destination string) (path, suffix string, ok bool) {
	destination = strings.TrimSpace(destination)
	at := strings.IndexAny(destination, "#?")
	if at < 0 {
		at = len(destination)
	}
	path, ok = percentDecode(destination[:at])
	return path, destination[at:], ok && path != "" && !strings.Contains(path, ":") && !strings.HasPrefix(path, "//")
}

// percentDecode leaves an incomplete escape as it is.
func percentDecode(text string) (string, bool) {
	if !strings.Contains(text, "%") {
		return text, true
	}
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		if text[i] == '%' && i+2 < len(text) {
			if value, err := strconv.ParseUint(text[i+1:i+3], 16, 8); err == nil {
				out = append(out, byte(value))
				i += 2
				continue
			}
		}
		out = append(out, text[i])
	}
	return string(out), utf8.Valid(out)
}

// percentEncode leaves letters of other alphabets as they are when plain.
func percentEncode(text, reserved string, plain bool) string {
	var out strings.Builder
	for i := range len(text) {
		if c := text[i]; c < 0x20 || c == 0x7f || c > 0x7f && !plain || strings.IndexByte(reserved, c) >= 0 {
			fmt.Fprintf(&out, "%%%02X", c)
		} else {
			out.WriteByte(c)
		}
	}
	return out.String()
}

func relativeTo(source, target string) string {
	folder, _ := splitPath(source)
	from := strings.FieldsFunc(folder, func(r rune) bool { return r == '/' })
	to := strings.Split(target, "/")
	shared := 0
	for shared < len(from) && shared < len(to) && from[shared] == to[shared] {
		shared++
	}
	return strings.Join(append(slices.Repeat([]string{".."}, len(from)-shared), to[shared:]...), "/")
}

func withoutExtension(name string) string {
	if stem, ok := strings.CutSuffix(name, ".markdown"); ok {
		return stem
	}
	return strings.TrimSuffix(name, ".md")
}

// render writes the destination for these places of the two notes.
func (b *binding) render(source, target string) string { return b.renderAs(source, target, true) }

// renderV05 is how v0.5 writes it: "[[Prefer%C3%AAncias/x]]".
func (b *binding) renderV05(source, target string) string { return b.renderAs(source, target, false) }

func (b *binding) renderAs(source, target string, plain bool) string {
	if b.Asset != nil {
		target = strings.TrimPrefix(target+"/"+*b.Asset, "/")
	}
	if b.Kind == kindWiki {
		if !b.Extension {
			target = withoutExtension(target)
		}
		return percentEncode(target, "%#?[]|", plain) + b.Suffix
	}
	if b.Root {
		target = "/" + target
	} else {
		target = relativeTo(source, target)
	}
	return percentEncode(target, ` %#?\"'()<>[]|`, false) + b.Suffix
}

// sameDestination tells whether two spellings are the same path and section. A
// link that already leads there keeps the text that the user or v0.5 gave it:
// writing it again would make devices of both versions correct each other.
func sameDestination(a, b string) bool {
	path, suffix, ok := splitDestination(a)
	other, end, valid := splitDestination(b)
	return a == b || ok && valid && path == other && suffix == end
}

// spellings has every destination that is still the same link.
func (b *binding) spellings(key string, entries map[string]*resolvedEntry, written map[string][]string) []string {
	allowed := append([]string{b.Original}, written[key]...)
	source := entries[b.Source]
	if source == nil {
		return allowed
	}
	targets := []string{""}
	if target := entries[b.Target]; target != nil {
		targets = append(sortedKeys(target.aliases), target.path)
	}
	for _, from := range append(sortedKeys(source.aliases), source.path) {
		for _, to := range targets {
			allowed = append(allowed, b.render(from, to), b.renderV05(from, to))
		}
	}
	return allowed
}

// recognized tells whether the text is made only of these spellings: devices
// that rewrote a link at the same time leave one after the other.
func recognized(raw string, allowed []string) bool {
	if len(raw) > maxDestination {
		return false
	}
	reachable := make([]bool, len(raw)+1)
	reachable[0] = true
	for i := range len(raw) {
		if !reachable[i] {
			continue
		}
		for _, spelling := range allowed {
			if spelling != "" && strings.HasPrefix(raw[i:], spelling) {
				reachable[i+len(spelling)] = true
			}
		}
	}
	return reachable[len(raw)]
}

// destinations finds what the links of one vault lead to.
type destinations struct {
	f       *files
	entries map[string]*resolvedEntry
	byPath  map[string][]string // identities, by path without case
	folders map[string]string   // identities, by path
	titles  map[string][]string // identities, by title without case
}

func asciiLower(text string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}, text)
}

func (f *files) destinations(entries map[string]*resolvedEntry, paths map[string]string) *destinations {
	d := &destinations{f: f, entries: entries, byPath: map[string][]string{}, folders: map[string]string{}}
	for id, e := range entries {
		path := currentPath(e, paths)
		if e.deleted() {
			continue
		}
		if e.isDir {
			d.folders[path] = id
		} else {
			d.byPath[asciiLower(path)] = append(d.byPath[asciiLower(path)], id)
		}
	}
	return d
}

func currentPath(e *resolvedEntry, paths map[string]string) string {
	if path, ok := paths[e.id]; ok {
		return path
	}
	return e.path
}

// find returns the identity a destination means in the note at source, and for
// a file that is no note its path in the folder with that identity.
func (d *destinations) find(source string, r reference) (id string, asset *string, ok bool) {
	clean, _, ok := splitDestination(r.destination)
	if !ok {
		return "", nil, false
	}
	parent, _ := splitPath(source)
	relative := parent + "/" + clean
	candidates := []string{relative, clean}
	if strings.HasPrefix(clean, "/") {
		candidates = []string{strings.TrimLeft(clean, "/")}
	} else if r.kind == kindWiki && strings.Contains(clean, "/") && !strings.HasPrefix(clean, "./") && !strings.HasPrefix(clean, "../") {
		candidates = []string{clean, relative}
	}
	for _, candidate := range candidates {
		candidate, ok := normalizedReference(candidate)
		if !ok {
			continue
		}
		names := []string{candidate}
		if r.kind == kindWiki && !isMarkdown(candidate) {
			names = append(names, candidate+".md")
		}
		for _, name := range names {
			if ids := d.byPath[asciiLower(name)]; len(ids) == 1 {
				return ids[0], nil, true
			}
		}
		// Only a file that exists: any other destination is not ours to change.
		if r.kind != kindMarkdown || candidate == "" {
			continue
		}
		if info, err := os.Stat(d.f.path(candidate)); err != nil || !info.Mode().IsRegular() {
			continue
		}
		for folder, name := splitPath(candidate); folder != ""; {
			if id, ok := d.folders[folder]; ok {
				return id, &name, true
			}
			var last string
			folder, last = splitPath(folder)
			name = last + "/" + name
		}
		return vaultRootID, &candidate, true
	}
	if r.kind == kindWiki && !strings.Contains(clean, "/") {
		if ids := d.withTitle(withoutExtension(clean)); len(ids) == 1 {
			return ids[0], nil, true
		}
	}
	return "", nil, false
}

func (d *destinations) withTitle(title string) []string {
	if d.titles == nil {
		d.titles = map[string][]string{}
		for path, ids := range d.byPath {
			for _, id := range ids {
				if len(ids) > 1 {
					path = d.entries[id].path
				}
				if known := d.f.linksOf(path); known != nil && known.heading != "" {
					title := asciiLower(known.heading)
					d.titles[title] = append(d.titles[title], id)
				}
			}
		}
	}
	return d.titles[asciiLower(title)]
}

// bind records what the links of a note mean, those that nothing records yet.
func (d *destinations) bind(doc *crdt.Doc, source, path string, found []reference) (*crdt.Doc, error) {
	content := textOf(doc)
	existing, written := bindingsOf(doc), destinationsWritten(doc)
	occupied := map[[2]int]bool{}
	for key, b := range existing {
		if b.Source != source {
			continue
		}
		if start, end, ok := b.span(doc, content); ok && recognized(content[start:end], b.spellings(key, d.entries, written)) {
			occupied[[2]int{start, end}] = true
		}
	}
	for _, r := range found {
		if r.end-r.start > maxDestination || occupied[[2]int{r.start, r.end}] {
			continue
		}
		target, asset, ok := d.find(path, r)
		if !ok {
			continue
		}
		clean, suffix, _ := splitDestination(r.destination)
		text := doc.GetText(textName)
		raw, err := toJSON(&binding{
			Version: 1, Source: source, Target: target, Asset: asset,
			Start: anchorAt(text, utf16Len(content[:r.start]), -1),
			End:   anchorAt(text, utf16Len(content[:r.end]), 0),
			Kind:  r.kind, Root: strings.HasPrefix(clean, "/"), Extension: isMarkdown(clean),
			Suffix: suffix, Original: content[r.start:r.end],
		}, false)
		if err != nil {
			return nil, err
		}
		key := hashHex(raw)
		if doc, err = cloneAs(doc, deterministicClient([]byte("bind:"+key))); err != nil {
			return nil, err
		}
		entries := doc.GetMap(bindingsMap)
		doc.Transact(func(txn *crdt.Transaction) { entries.Set(txn, key, string(raw)) })
	}
	return doc, nil
}

// followRenames writes again the destinations that lead to an old name. A link
// that the user removed or pointed elsewhere stays as it is.
func followRenames(doc *crdt.Doc, source string, entries map[string]*resolvedEntry) (*crdt.Doc, error) {
	from := entries[source]
	if from == nil || from.deleted() {
		return doc, nil
	}
	bindings := bindingsOf(doc)
	var content string
	var found map[reference]bool
	for _, key := range sortedKeys(bindings) {
		b := bindings[key]
		if b.Source != source {
			continue
		}
		path := ""
		if target := entries[b.Target]; target != nil && !target.deleted() && target.isDir == (b.Asset != nil) {
			path = target.path
		} else if b.Target != vaultRootID || b.Asset == nil {
			continue
		}
		if found == nil {
			content, found = textOf(doc), map[reference]bool{}
			for _, r := range scanReferences(content) {
				r.destination = ""
				found[r] = true
			}
		}
		start, end, ok := b.span(doc, content)
		if !ok || !found[reference{"", start, end, b.Kind}] {
			continue
		}
		raw, replacement := content[start:end], b.render(from.path, path)
		if sameDestination(raw, replacement) {
			continue
		}
		spellings := b.spellings(key, entries, destinationsWritten(doc))
		if !recognized(raw, spellings) {
			continue
		}
		if !slices.Contains(spellings, raw) {
			// Devices wrote it at the same time. They have to agree on the result,
			// also with v0.5, or they would do it again and again.
			replacement = b.renderV05(from.path, path)
		}
		// The author comes from the characters replaced, not from the whole text:
		// an edit elsewhere does not make it another change.
		text, at := doc.GetText(textName), utf16Len(content[:start])
		anchors := []anchor{}
		for i := range raw {
			anchors = append(anchors, anchorAt(text, at+utf16Len(raw[:i]), 0))
		}
		seed, err := toJSON([]any{"reference-rewrite-v1", key, anchors, replacement}, false)
		if err != nil {
			return nil, err
		}
		author := deterministicClient(seed)
		operation, err := toJSON(rewriteOperation{key, replacement}, false)
		if err != nil {
			return nil, err
		}
		if doc, err = cloneAs(doc, author); err != nil {
			return nil, err
		}
		text = doc.GetText(textName)
		operations := doc.GetMap(operationsMap)
		doc.Transact(func(txn *crdt.Transaction) {
			text.Delete(txn, at, utf16Len(raw))
			text.Insert(txn, at, replacement, nil)
		})
		doc.Transact(func(txn *crdt.Transaction) {
			operations.Set(txn, strconv.FormatUint(uint64(author), 10), string(operation))
		})
		found = nil
	}
	return doc, nil
}

// noteLinks is what is known of the links of a note whose files have this
// stamp. A vault has thousands of notes and each change concerns a few.
type noteLinks struct {
	stamp   [4]int64
	history string // the name of that file
	found   []reference
	heading string

	bound   bool              // each one is recorded, except
	lost    []reference       // those that lead nowhere
	follows map[string]string // the paths, by identity, that the text was written for
}

// settle notes the places the text was written for, when each link is as it
// would be written now.
func (k *noteLinks) settle(doc *crdt.Doc, id string, place func(id string) string) {
	follows := map[string]string{id: place(id)}
	content := textOf(doc)
	for _, b := range bindingsOf(doc) {
		start, end, ok := b.span(doc, content)
		if follows[b.Target] = place(b.Target); ok && !sameDestination(content[start:end], b.render(place(id), follows[b.Target])) {
			return
		}
	}
	k.follows = follows
}

// linksOf returns nil for a note that is missing or cannot be read. It looks at
// the files once in each change.
func (f *files) linksOf(path string) *noteLinks {
	known, looked := f.scanned[path]
	if looked && f.looked[path] {
		return known
	}
	f.looked[path] = true
	stamp, _ := stampOf(f.path(path), stateFile(f.root, path))
	if stamp[1] == 0 {
		delete(f.scanned, path)
		return nil
	}
	if known != nil && known.stamp == stamp {
		return known
	}
	content, err := readNoteFile(f.root, path)
	if err != nil {
		slog.Warn("links: a note cannot be read", "note", path, "error", err)
		f.scanned[path] = nil
		return nil
	}
	known = &noteLinks{stamp: stamp, history: filepath.Base(stateFile(f.root, path)), found: scanReferences(content)}
	for i, line := range strings.SplitN(content, "\n", 11) {
		if title, ok := strings.CutPrefix(strings.TrimSpace(line), "# "); ok && i < 10 && known.heading == "" {
			known.heading = strings.TrimSpace(title)
		}
	}
	f.scanned[path] = known
	return known
}

// lookAtAll compares the notes with what is known from the listings of their
// folders, which on Windows is much faster than one file at a time.
func (f *files) lookAtAll() {
	clear(f.looked)
	histories := map[string]fs.DirEntry{}
	entries, _ := os.ReadDir(filepath.Dir(stateFile(f.root, "")))
	for _, entry := range entries {
		histories[entry.Name()] = entry
	}
	_ = walkVault(f.root, func(path string, entry fs.DirEntry) error {
		known := f.scanned[path]
		if known == nil {
			return nil
		}
		var stamp [4]int64
		for i, listed := range []fs.DirEntry{entry, histories[known.history]} {
			if listed != nil {
				if info, err := listed.Info(); err == nil {
					stamp[i*2], stamp[i*2+1] = info.Size(), info.ModTime().UnixNano()
				}
			}
		}
		f.looked[path] = stamp == known.stamp
		return nil
	})
}

// maintain runs a change of the links in a note and keeps its result. It
// returns nil when the note cannot be read.
func (f *files) maintain(path string, change func(doc *crdt.Doc) (*crdt.Doc, error)) (*crdt.Doc, error) {
	if f.docs[path] == nil {
		defer delete(f.docs, path) // also a history that is not on disk
	}
	doc, _, err := f.loadDoc(path)
	if err != nil {
		slog.Warn("links: a note cannot be read", "note", path, "error", err)
		return nil, nil
	}
	next, err := change(doc)
	if err != nil {
		return nil, err
	}
	if next != doc {
		state := next.EncodeStateAsUpdate()
		if content := textOf(next); content == textOf(doc) {
			if err := writeState(f.root, path, state); err != nil {
				return nil, err
			}
			if known := f.scanned[path]; known != nil {
				known.stamp, _ = stampOf(f.path(path), stateFile(f.root, path))
			}
			f.docs[path] = next
		} else if len(content) > maxNoteBytes {
			slog.Warn("links: a note is too large to follow a rename", "note", path)
			return nil, nil
		} else if err := f.commitAs(path, next, state); err != nil {
			return nil, err
		} else if f.rewrote != nil {
			f.rewrote(path, state)
		}
	}
	return next, nil
}

// bindReferences runs before names change, while every link still leads to
// where its note is.
func (f *files) bindReferences(entries map[string]*resolvedEntry, paths map[string]string) error {
	d := f.destinations(entries, paths)
	for _, id := range sortedKeys(entries) {
		e := entries[id]
		if e.deleted() || e.isDir {
			continue
		}
		path := currentPath(e, paths)
		known := f.linksOf(path)
		leads := func(r reference) bool { _, _, ok := d.find(path, r); return ok }
		if known == nil || len(known.found) == 0 || known.bound && !slices.ContainsFunc(known.lost, leads) {
			continue
		}
		doc, err := f.maintain(path, func(doc *crdt.Doc) (*crdt.Doc, error) { return d.bind(doc, id, path, scanReferences(textOf(doc))) })
		if err != nil {
			return err
		}
		if known = f.linksOf(path); known != nil && doc != nil {
			known.bound, known.lost = true, slices.DeleteFunc(slices.Clone(known.found), leads)
			known.settle(doc, id, func(id string) string {
				if e := entries[id]; e != nil && !e.deleted() {
					return currentPath(e, paths)
				}
				return ""
			})
		}
	}
	return nil
}

// followAll runs once every file is where the catalog says.
func (f *files) followAll(entries map[string]*resolvedEntry) error {
	place := func(id string) string {
		if e := entries[id]; e != nil && !e.deleted() {
			return e.path
		}
		return ""
	}
	for _, id := range sortedKeys(entries) {
		e := entries[id]
		if e.deleted() || e.isDir {
			continue
		}
		known := f.linksOf(e.path)
		if known == nil || len(known.found) == 0 {
			continue
		}
		stays := known.follows != nil
		for target, path := range known.follows {
			stays = stays && place(target) == path
		}
		if stays {
			continue
		}
		doc, err := f.maintain(e.path, func(doc *crdt.Doc) (*crdt.Doc, error) { return followRenames(doc, id, entries) })
		if err != nil {
			return err
		}
		if known = f.linksOf(e.path); known != nil && doc != nil {
			known.follows = map[string]string{id: e.path}
			for _, b := range bindingsOf(doc) {
				known.follows[b.Target] = place(b.Target)
			}
		}
	}
	return nil
}

// followIn is followAll for a history that is about to be used for a note.
func (f *files) followIn(path string, doc *crdt.Doc) (*crdt.Doc, error) {
	if !f.hasCatalog() || len(doc.GetMap(bindingsMap).Keys()) == 0 {
		return doc, nil
	}
	entries, err := f.entries()
	if err != nil {
		return nil, err
	}
	if e := findPath(entries, path); e != nil && !e.deleted() && !e.isDir {
		return followRenames(doc, e.id, entries)
	}
	return doc, nil
}
