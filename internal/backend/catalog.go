package backend

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The catalog gives notes and folders identities that survive renames, and
// keeps the history of structural changes that devices exchange. Port of
// catalog.rs; the file and the results must be the same on every device.
//
// The parents of an operation are what its device had seen: an unrelated rename
// cannot undo a deletion, and a restore must have observed that deletion.

const (
	catalogFile     = ".lownotes/catalog.json"
	maxCatalogBytes = 16 << 20
)

// optional is a string that JSON has as null when absent.
type optional string

func (o optional) MarshalJSON() ([]byte, error) {
	if o == "" {
		return []byte("null"), nil
	}
	return toJSON(string(o), false)
}

func (o *optional) UnmarshalJSON(data []byte) error {
	var value *string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*o = ""
	if value != nil {
		if *value == "" {
			return errors.New("empty identity")
		}
		*o = optional(*value)
	}
	return nil
}

// idSet is a sorted list without repetitions in JSON.
type idSet map[string]struct{}

func setOf(ids ...string) idSet {
	set := idSet{}
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func (s idSet) has(id string) bool { _, ok := s[id]; return ok }

func (s idSet) MarshalJSON() ([]byte, error) {
	ids := slices.Sorted(maps.Keys(s))
	if ids == nil {
		ids = []string{}
	}
	return toJSON(ids, false)
}

func (s *idSet) UnmarshalJSON(data []byte) error {
	var ids []string
	if err := json.Unmarshal(data, &ids); err != nil {
		return err
	}
	*s = setOf(ids...)
	return nil
}

type location struct {
	Parent optional `json:"parent"`
	Name   string   `json:"name"`
}

type entry struct {
	IsDir    bool     `json:"is_dir"`
	Location location `json:"location"`
}

const (
	changeCreate  = "create"
	changeMove    = "move"
	changeDelete  = "delete"
	changeRestore = "restore"
)

// change has the fields of its kind only.
type change struct {
	Kind     string    `json:"kind"`
	ID       string    `json:"id,omitempty"`       // create, move, delete
	Entry    *entry    `json:"entry,omitempty"`    // create
	Location *location `json:"location,omitempty"` // move
	// Observed has everything seen inside a deleted item, with the hash of
	// each note. Without one it is a folder, or a note nobody read.
	Observed  map[string]optional `json:"observed,omitempty"`
	Locations map[string]location `json:"locations,omitempty"` // restore
}

// operation is immutable once it is in a catalog.
type operation struct {
	Clock   uint64 `json:"clock"`
	Author  string `json:"author"`
	Parents idSet  `json:"parents"`
	Change  change `json:"change"`
}

type catalog struct {
	Version          uint8                `json:"version"`
	Seeds            map[string]entry     `json:"seeds"`
	Operations       map[string]operation `json:"operations"`
	Acknowledgements map[string]idSet     `json:"acknowledgements"`
}

// resolvedEntry is where an identity is now.
type resolvedEntry struct {
	id       string
	isDir    bool
	path     string
	location location
	// parent is the folder it is in, which differs from the one of its location
	// for folders moved into each other.
	parent optional
	// aliases are all the paths it had, so older messages still find it.
	aliases idSet
	// deletions not undone, with the content hash each one saw.
	deletions    map[string]optional
	pathConflict bool
}

func (e *resolvedEntry) deleted() bool { return len(e.deletions) > 0 }

func newCatalog() *catalog {
	return &catalog{
		Version: 1, Seeds: map[string]entry{},
		Operations: map[string]operation{}, Acknowledgements: map[string]idSet{},
	}
}

// clone is deep enough for every method below: operations never change.
func (c *catalog) clone() *catalog {
	acks := make(map[string]idSet, len(c.Acknowledgements))
	for device, ids := range c.Acknowledgements {
		acks[device] = maps.Clone(ids)
	}
	return &catalog{c.Version, maps.Clone(c.Seeds), maps.Clone(c.Operations), acks}
}

func decodeCatalog(data []byte) (*catalog, error) {
	if len(data) > maxCatalogBytes {
		return nil, errors.New("catalog exceeds transfer limit")
	}
	c := newCatalog()
	if err := json.Unmarshal(data, c); err != nil {
		return nil, err
	}
	return c, c.validate()
}

func (c *catalog) UnmarshalJSON(data []byte) error {
	type plain catalog
	var parsed plain
	if err := json.Unmarshal(data, &parsed); err != nil {
		return err
	}
	if parsed.Seeds == nil || parsed.Operations == nil || parsed.Acknowledgements == nil {
		return errors.New("incomplete catalog")
	}
	*c = catalog(parsed)
	return nil
}

func (c *catalog) encode() ([]byte, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	data, err := toJSON(c, true)
	if err == nil && len(data) > maxCatalogBytes {
		err = errors.New("catalog exceeds transfer limit")
	}
	return data, err
}

func validDevice(name string) bool {
	return name != "" && len(name) <= 256 && !strings.ContainsFunc(name, unicode.IsControl)
}

func validLocation(l location, isDir bool) bool {
	return l.Name != "" && utf8.RuneCountInString(l.Name) <= 255 && !strings.HasPrefix(l.Name, ".") &&
		!strings.ContainsFunc(l.Name, func(r rune) bool {
			return unicode.IsControl(r) || r == '/' || r == '\\' || r == ':'
		}) &&
		(l.Parent == "" || isHexID(string(l.Parent))) && (isDir || isMarkdown(l.Name))
}

// entries has every identity ever created, at its first location.
func (c *catalog) entries() (map[string]entry, error) {
	all := maps.Clone(c.Seeds)
	for _, op := range c.Operations {
		if op.Change.Kind != changeCreate {
			continue
		}
		if op.Change.Entry == nil {
			return nil, errors.New("creation without an entry")
		}
		if _, reused := all[op.Change.ID]; reused {
			return nil, errors.New("entry identity was reused")
		}
		all[op.Change.ID] = *op.Change.Entry
	}
	return all, nil
}

// causality answers which operations each one had seen, itself included.
type causality struct {
	index map[string]int
	seen  [][]uint64
}

func (c *catalog) causality() *causality {
	k := &causality{index: make(map[string]int, len(c.Operations)), seen: make([][]uint64, len(c.Operations))}
	for i, id := range c.sortedOperations() { // parents have a lower clock
		bits := make([]uint64, len(c.Operations)/64+1)
		for parent := range c.Operations[id].Parents {
			for word, value := range k.seen[k.index[parent]] {
				bits[word] |= value
			}
		}
		bits[i/64] |= 1 << (i % 64)
		k.index[id], k.seen[i] = i, bits
	}
	return k
}

func (k *causality) observes(observer, event string) bool {
	at := k.index[event]
	return k.seen[k.index[observer]][at/64]&(1<<(at%64)) != 0
}

// sortedOperations is the order in which every device replays them.
func (c *catalog) sortedOperations() []string {
	return slices.SortedFunc(maps.Keys(c.Operations), func(a, b string) int {
		return cmp.Or(cmp.Compare(c.Operations[a].Clock, c.Operations[b].Clock), strings.Compare(a, b))
	})
}

// births maps an identity to the operation that created it; seeds have none.
func (c *catalog) births() map[string]string {
	births := map[string]string{}
	for id, op := range c.Operations {
		if op.Change.Kind == changeCreate {
			births[op.Change.ID] = id
		}
	}
	return births
}

func validParent(entries map[string]entry, l location) bool {
	return l.Parent == "" || entries[string(l.Parent)].IsDir
}

func (c *catalog) validate() error {
	if c.Version != 1 {
		return errors.New("unsupported catalog version")
	}
	entries, err := c.entries()
	if err != nil {
		return err
	}
	for id, e := range entries {
		if !isHexID(id) || !validLocation(e.Location, e.IsDir) || !validParent(entries, e.Location) {
			return errors.New("invalid catalog entry")
		}
	}
	for id, op := range c.Operations {
		if !isHexID(id) || op.Clock == 0 || !validDevice(op.Author) {
			return errors.New("invalid catalog operation")
		}
		for parent := range op.Parents {
			previous, ok := c.Operations[parent]
			if !ok || previous.Clock >= op.Clock {
				return errors.New("invalid catalog causality")
			}
		}
	}
	births, known := c.births(), c.causality()
	for id, op := range c.Operations {
		references, err := op.Change.references(entries)
		if err != nil {
			return err
		}
		for _, reference := range references {
			if birth, created := births[reference]; created && !known.observes(id, birth) {
				return errors.New("operation references an unobserved entry creation")
			}
		}
	}
	for device, ids := range c.Acknowledgements {
		if !validDevice(device) || !c.hasOperations(ids) {
			return errors.New("invalid catalog acknowledgement")
		}
	}
	return nil
}

func (c *catalog) hasOperations(ids idSet) bool {
	for id := range ids {
		if _, ok := c.Operations[id]; !ok {
			return false
		}
	}
	return true
}

// references checks a change and lists the identities it needs to exist.
func (ch change) references(entries map[string]entry) ([]string, error) {
	var ids []string
	at := func(id string, l location) error {
		e, ok := entries[id]
		if !ok || !validLocation(l, e.IsDir) || !validParent(entries, l) {
			return errors.New("invalid entry destination")
		}
		if ids = append(ids, id); l.Parent != "" {
			ids = append(ids, string(l.Parent))
		}
		return nil
	}
	switch ch.Kind {
	case changeCreate: // the entry was already checked
		if ch.Entry.Location.Parent != "" {
			ids = append(ids, string(ch.Entry.Location.Parent))
		}
		return ids, nil
	case changeMove:
		if ch.Location == nil {
			return nil, errors.New("move without a location")
		}
		return ids, at(ch.ID, *ch.Location)
	case changeDelete:
		if _, ok := ch.Observed[ch.ID]; !ok {
			return nil, errors.New("deleted entry is not observed")
		}
		for id, hash := range ch.Observed {
			if _, ok := entries[id]; !ok || hash != "" && !isHexID(string(hash)) {
				return nil, errors.New("invalid deletion member")
			}
			ids = append(ids, id)
		}
		return ids, nil
	case changeRestore:
		if len(ch.Locations) == 0 {
			return nil, errors.New("empty entry restoration")
		}
		for id, l := range ch.Locations {
			if err := at(id, l); err != nil {
				return nil, err
			}
		}
		return ids, nil
	}
	return nil, errors.New("unknown catalog change")
}

// heads are the operations nobody has built on yet.
func (c *catalog) heads() idSet {
	heads := idSet{}
	for id := range c.Operations {
		heads[id] = struct{}{}
	}
	for _, op := range c.Operations {
		for parent := range op.Parents {
			delete(heads, parent)
		}
	}
	return heads
}

func (c *catalog) lastClock() uint64 {
	var last uint64
	for _, op := range c.Operations {
		last = max(last, op.Clock)
	}
	return last
}

// push records a change made here, after everything known here.
func (c *catalog) push(author string, ch change) (string, error) {
	id := c.add(author, ch)
	if err := c.validate(); err != nil {
		delete(c.Operations, id)
		return "", err
	}
	return id, nil
}

// add is push for many changes in a row; the caller validates them at the end.
func (c *catalog) add(author string, ch change) string {
	id := randomID()
	c.Operations[id] = operation{Clock: c.lastClock() + 1, Author: author, Parents: c.heads(), Change: ch}
	return id
}

// merged is the union of both histories, in any order the same.
func (c *catalog) merged(remote *catalog) (*catalog, error) {
	if err := remote.validate(); err != nil {
		return nil, err
	}
	m := c.clone()
	for id, e := range remote.Seeds {
		if local, ok := m.Seeds[id]; ok && local != e {
			return nil, errors.New("seed identity was reused")
		}
		m.Seeds[id] = e
	}
	for id, op := range remote.Operations {
		if local, ok := m.Operations[id]; ok {
			if !reflect.DeepEqual(local, op) {
				return nil, errors.New("operation identity was reused")
			}
			continue
		}
		m.Operations[id] = op
	}
	for device, ids := range remote.Acknowledgements {
		if m.Acknowledgements[device] == nil {
			m.Acknowledgements[device] = idSet{}
		}
		maps.Copy(m.Acknowledgements[device], ids)
	}
	return m, m.validate()
}

// acknowledge records that a device applied these operations to its files.
func (c *catalog) acknowledge(device string, applied idSet) error {
	if !validDevice(device) || !c.hasOperations(applied) {
		return errors.New("invalid catalog acknowledgement")
	}
	if c.Acknowledgements[device] == nil {
		c.Acknowledgements[device] = idSet{}
	}
	maps.Copy(c.Acknowledgements[device], applied)
	return nil
}

// reopenFolders brings back the deleted folders of what is not deleted. One
// device deletes a folder while another moves a subfolder out of it and makes a
// note there: the subfolder was seen by the deletion, the note was not and is no
// longer inside. v0.5 resolves it the same way, so an operation it knows settles
// it for everyone. Two devices that do this at once add the same locations.
func (c *catalog) reopenFolders(author string) error {
	resolved, err := c.resolve()
	if err != nil {
		return err
	}
	folders := map[string]location{}
	for _, e := range resolved {
		if e.deleted() {
			continue
		}
		for id := string(e.parent); id != ""; id = string(resolved[id].parent) {
			if resolved[id].deleted() {
				folders[id] = resolved[id].location
			}
		}
	}
	if len(folders) == 0 {
		return nil
	}
	_, err = c.push(author, change{Kind: changeRestore, Locations: folders})
	return err
}

func (c *catalog) operationIDs() idSet { return setOf(slices.Collect(maps.Keys(c.Operations))...) }

func kindName(isDir bool) string {
	if isDir {
		return "directory"
	}
	return "note"
}

// eachPrefix walks "a/b/c.md" as "a", "a/b" and "a/b/c.md".
func eachPrefix(path string, isDir bool, visit func(prefix, name string, isDir bool) error) error {
	parts := strings.Split(path, "/")
	for i, name := range parts {
		if err := visit(strings.Join(parts[:i+1], "/"), name, isDir || i+1 < len(parts)); err != nil {
			return err
		}
	}
	return nil
}

// seedPath registers a file that existed before the catalog. Its identity comes
// from the path, so that equal vaults agree. A note created again after a
// deletion needs a create operation instead.
func (c *catalog) seedPath(path string, isDir bool) (string, error) {
	var parent optional
	err := eachPrefix(path, isDir, func(prefix, name string, dir bool) error {
		id := hashHex([]byte(kindName(dir) + ":" + prefix))
		e := entry{dir, location{parent, name}}
		if !validLocation(e.Location, dir) {
			return errors.New("invalid initial entry path")
		}
		if old, ok := c.Seeds[id]; ok && old != e {
			return errors.New("initial entry identity was reused")
		}
		c.Seeds[id], parent = e, optional(id)
		return nil
	})
	return string(parent), err
}

// ensurePath returns the identity at a path, creating what is missing.
func (c *catalog) ensurePath(path string, isDir bool, author string) (string, error) {
	resolved, err := c.resolve()
	if err != nil {
		return "", err
	}
	known := map[string]*resolvedEntry{}
	for _, e := range resolved {
		if !e.deleted() {
			known[e.path] = e
		}
	}
	id, err := c.ensureIn(known, path, isDir, author)
	if err == nil {
		err = c.validate()
	}
	return id, err
}

func (c *catalog) ensureIn(known map[string]*resolvedEntry, path string, isDir bool, author string) (string, error) {
	var parent optional
	err := eachPrefix(path, isDir, func(prefix, name string, dir bool) error {
		if e := known[prefix]; e != nil {
			if e.isDir != dir {
				return errors.New("catalog path has a different entry type")
			}
			parent = optional(e.id)
			return nil
		}
		var id string
		var err error
		if len(c.Operations) == 0 {
			id, err = c.seedPath(prefix, dir)
		} else {
			id = randomID()
			c.add(author, change{Kind: changeCreate, ID: id, Entry: &entry{dir, location{parent, name}}})
		}
		known[prefix], parent = &resolvedEntry{id: id, isDir: dir, path: prefix}, optional(id)
		return err
	})
	return string(parent), err
}

// seedGenerated registers a copy that every device derives with the same name,
// such as a conflict copy, so that they agree on its identity too.
func (c *catalog) seedGenerated(path string) error {
	resolved, err := c.resolve()
	if err != nil {
		return err
	}
	if findPath(resolved, path) != nil {
		return nil
	}
	folder, name := splitPath(path)
	var parent optional
	if folder != "" {
		e := findPath(resolved, folder)
		if e == nil || !e.isDir {
			return errors.New("generated note parent is unavailable")
		}
		parent = optional(e.id)
	}
	id, generated := hashHex([]byte("generated:"+string(parent)+":"+name)), entry{Location: location{parent, name}}
	entries, err := c.entries()
	if err != nil {
		return err
	}
	if previous, ok := entries[id]; ok {
		if previous != generated {
			return errors.New("generated identity was reused")
		}
		return nil // an earlier copy, renamed or deleted since
	}
	c.Seeds[id] = generated
	if resolved, err = c.resolve(); err != nil {
		return err
	}
	if resolved[id].deleted() {
		// In a folder that was deleted once and restored, which did not name this
		// copy. It would come to life without a file when the folder moves.
		delete(c.Seeds, id)
	}
	return nil
}

func splitPath(path string) (folder, name string) {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[:i], path[i+1:]
	}
	return "", path
}

// findPath returns what is at a path now.
func findPath(resolved map[string]*resolvedEntry, path string) *resolvedEntry {
	for _, e := range resolved {
		if !e.deleted() && e.path == path {
			return e
		}
	}
	return nil
}

// discoverExisting registers files made outside LowNotes. A file that is where an
// identity was last placed is not new: treating it so would undo a rename that
// was not applied here yet.
func (c *catalog) discoverExisting(root, author string, placed idSet) error {
	resolved, err := c.resolve()
	if err != nil {
		return err
	}
	known, anyCase := map[string]*resolvedEntry{}, map[string]*resolvedEntry{}
	for _, e := range resolved {
		if !e.deleted() {
			known[e.path] = e
			anyCase[strings.ToLower(e.path)] = e
		}
	}
	type found struct {
		path  string
		isDir bool
	}
	var files []found
	var recased *resolvedEntry // a note another program renamed to "Note.md"
	var recasedTo string
	err = walkVault(root, func(path string, entry fs.DirEntry) error {
		if known[path] != nil || placed.has(path) {
			return nil
		}
		if e := anyCase[strings.ToLower(path)]; recased == nil && e != nil && e.isDir == entry.IsDir() &&
			sameFile(filepath.Join(root, path), filepath.Join(root, e.path)) {
			recased, recasedTo = e, entry.Name()
		}
		files = append(files, found{path, entry.IsDir()})
		return nil
	})
	if err != nil {
		return err
	}
	if recased != nil {
		at := location{recased.location.Parent, recasedTo}
		c.add(author, change{Kind: changeMove, ID: recased.id, Location: &at})
		return c.discoverExisting(root, author, placed) // now with its new paths
	}
	slices.SortFunc(files, func(a, b found) int {
		return cmp.Or(cmp.Compare(strings.Count(a.path, "/"), strings.Count(b.path, "/")), strings.Compare(a.path, b.path))
	})
	seeding := len(c.Operations) == 0
	for _, file := range files {
		if seeding {
			_, err = c.seedPath(file.path, file.isDir)
		} else {
			_, err = c.ensureIn(known, file.path, file.isDir, author)
		}
		if err != nil {
			return err
		}
	}
	if len(files) == 0 {
		return nil
	}
	return c.validate()
}

// walkVault visits the notes and folders of a vault, parents first. Unlike a
// listing for the interface, it fails when something cannot be read.
func walkVault(root string, visit func(path string, entry fs.DirEntry) error) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		if hiddenName(entry.Name()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 || !entry.IsDir() && !isMarkdown(entry.Name()) {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		return visit(filepath.ToSlash(relative), entry)
	})
}

func hiddenName(name string) bool {
	return strings.HasPrefix(name, ".") || name == "node_modules" || name == "target"
}

// resolve replays the history. Every device gets the same result.
func (c *catalog) resolve() (map[string]*resolvedEntry, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	entries, err := c.entries()
	if err != nil {
		return nil, err
	}
	resolved, locations := make(map[string]*resolvedEntry, len(entries)), make(map[string]location, len(entries))
	for id, e := range entries {
		resolved[id] = &resolvedEntry{id: id, isDir: e.IsDir, aliases: idSet{}, deletions: map[string]optional{}}
		locations[id] = e.Location
	}
	addAliases := func() error {
		paths, _, _, err := resolvePaths(entries, locations, nil)
		for id, path := range paths {
			resolved[id].aliases[path] = struct{}{}
		}
		return err
	}
	if err := addAliases(); err != nil {
		return nil, err
	}
	order := c.sortedOperations()
	var deletes, restores []string
	for _, id := range order {
		switch ch := c.Operations[id].Change; ch.Kind {
		case changeMove:
			locations[ch.ID] = *ch.Location
		case changeRestore:
			restores = append(restores, id)
			maps.Copy(locations, ch.Locations)
		case changeDelete:
			deletes = append(deletes, id)
			continue
		default:
			continue
		}
		if err := addAliases(); err != nil {
			return nil, err
		}
	}
	_, _, effective, err := resolvePaths(entries, locations, nil)
	if err != nil {
		return nil, err
	}
	births, known := c.births(), c.causality()
	for id, e := range resolved {
		e.location = locations[id]
		for _, deleteID := range deletes {
			ch := c.Operations[deleteID].Change
			hash, observed := ch.Observed[id]
			if !observed {
				if !entries[ch.ID].IsDir || !isDescendant(id, ch.ID, effective) {
					continue
				}
				if birth, created := births[id]; created && known.observes(birth, deleteID) {
					continue // made later, inside a folder that came back
				}
			}
			if !slices.ContainsFunc(restores, func(restoreID string) bool {
				_, listed := c.Operations[restoreID].Change.Locations[id]
				return listed && known.observes(restoreID, deleteID)
			}) {
				e.deletions[deleteID] = hash
			}
		}
	}
	// A deleted identity does not reserve its name: a new note at the old path
	// gets that path and its own identity.
	paths, conflicts, effective, err := resolvePaths(entries, locations, resolved)
	if err != nil {
		return nil, err
	}
	for id, e := range resolved {
		e.path, e.parent = paths[id], effective[id].Parent
		e.aliases[e.path] = struct{}{}
		e.pathConflict = !e.deleted() && conflicts.has(id)
	}
	return resolved, nil
}

func isDescendant(id, ancestor string, locations map[string]location) bool {
	for range len(locations) + 1 {
		if id == ancestor {
			return true
		}
		if id = string(locations[id].Parent); id == "" {
			return false
		}
	}
	return false
}

func conflictName(name, id string, isDir bool, counter int) string {
	stem, extension := name, ""
	if !isDir {
		extension = filepath.Ext(name)
		stem = strings.TrimSuffix(name, extension)
	}
	suffix := fmt.Sprintf(" (path conflict %s-%d)", id[:16], counter)
	return truncateBytes(stem, 255-len(suffix)-len(extension)) + suffix + extension
}

// truncateBytes cuts whole characters.
func truncateBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit = max(limit, 0); limit > 0 && !utf8.RuneStart(text[limit]); limit-- {
	}
	return text[:limit]
}

// resolvePaths gives every identity a path of its own. Concurrent moves can
// form a cycle or meet at one name: the same entry yields on every device, and
// none disappears.
func resolvePaths(entries map[string]entry, locations map[string]location, resolved map[string]*resolvedEntry) (map[string]string, idSet, map[string]location, error) {
	effective, conflicts := maps.Clone(locations), idSet{}
	ids := slices.Sorted(maps.Keys(entries))
	done := make(map[string]bool, len(ids)) // known to reach the vault root
	for _, id := range ids {
		var chain []string
		for current := id; current != "" && !done[current]; current = string(effective[current].Parent) {
			if start := slices.Index(chain, current); start >= 0 {
				smallest := slices.Min(chain[start:])
				effective[smallest] = location{Name: conflictName(effective[smallest].Name, smallest, entries[smallest].IsDir, 0)}
				conflicts[smallest] = struct{}{}
				break
			}
			chain = append(chain, current)
		}
		for _, current := range chain {
			done[current] = true
		}
	}
	type slot struct {
		parent optional
		name   string
	}
	groups := map[slot][]string{}
	for _, id := range ids {
		if resolved != nil && resolved[id].deleted() {
			continue
		}
		at := slot{effective[id].Parent, lowercase(effective[id].Name)}
		groups[at] = append(groups[at], id)
	}
	reserved := make(map[slot]bool, len(groups))
	var crowded []slot
	for at, members := range groups {
		if reserved[at] = true; len(members) > 1 {
			crowded = append(crowded, at)
		}
	}
	slices.SortFunc(crowded, func(a, b slot) int {
		return cmp.Or(strings.Compare(string(a.parent), string(b.parent)), strings.Compare(a.name, b.name))
	})
	for _, at := range crowded {
		for _, id := range groups[at][1:] {
			for counter := 0; ; counter++ {
				name := conflictName(effective[id].Name, id, entries[id].IsDir, counter)
				if free := (slot{at.parent, lowercase(name)}); !reserved[free] {
					reserved[free] = true
					effective[id] = location{at.parent, name}
					break
				}
			}
			conflicts[id] = struct{}{}
		}
	}
	paths := make(map[string]string, len(ids))
	var pathOf func(id string) string
	pathOf = func(id string) string {
		if path, ok := paths[id]; ok {
			return path
		}
		path := effective[id].Name
		if parent := effective[id].Parent; parent != "" {
			path = pathOf(string(parent)) + "/" + path
		}
		paths[id] = path
		return path
	}
	for _, id := range ids {
		if len(pathOf(id)) > 4096 {
			return nil, nil, nil, errors.New("resolved catalog path is too long")
		}
	}
	return paths, conflicts, effective, nil
}

// lowercase follows Rust's str::to_lowercase, which decides on every device
// which names are the same. Go differs in two letters.
func lowercase(text string) string {
	if !strings.ContainsAny(text, "Σİ") {
		return strings.ToLower(text)
	}
	ignorable := func(r rune) bool {
		return strings.ContainsRune("'.:^`¨­·’", r) || unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk)
	}
	cased := func(r rune) bool { return unicode.IsUpper(r) || unicode.IsLower(r) || unicode.IsTitle(r) }
	near := func(runes []rune, from, step int) bool {
		for i := from; i >= 0 && i < len(runes); i += step {
			if !ignorable(runes[i]) {
				return cased(runes[i])
			}
		}
		return false
	}
	var out strings.Builder
	runes := []rune(text)
	for i, r := range runes {
		switch {
		case r == 'İ':
			out.WriteString("i̇")
		case r == 'Σ' && near(runes, i-1, -1) && !near(runes, i+1, 1):
			out.WriteRune('ς')
		default:
			out.WriteRune(unicode.ToLower(r))
		}
	}
	return out.String()
}
