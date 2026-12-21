package backend

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// The links drawn by hand or by the assistant are a set that devices merge: each
// addition has an id, and a removal names the additions it saw. Port of
// link_operations.rs. links.json is only a view of it, kept for v0.5.

const (
	linksFile          = ".lownotes/links.json"
	linkOperationsFile = ".lownotes/link-operations.json"
	maxLinkBytes       = 16 << 20

	originWikilink = "wikilink" // found in a text, never part of the set
	originManual   = "manual"
	originAgent    = "agent"
)

type linkIdentity struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type linkChanges struct {
	Version   uint8               `json:"version"`
	Additions map[string]LinkEdge `json:"additions"`
	Removals  map[string]idSet    `json:"removals"`
	// Identities keep a link on its notes when they are renamed.
	Identities map[string]linkIdentity `json:"identities,omitempty"`
}

func newLinkChanges() *linkChanges {
	return &linkChanges{1, map[string]LinkEdge{}, map[string]idSet{}, map[string]linkIdentity{}}
}

func (l *linkChanges) clone() *linkChanges {
	return &linkChanges{l.Version, maps.Clone(l.Additions), maps.Clone(l.Removals), maps.Clone(l.Identities)}
}

func newLinkID(kind string) string { return kind + "-" + randomID()[:32] }

// legacyLinkID is the same on every device for a link without history.
func legacyLinkID(edge LinkEdge) string {
	data, _ := toJSON(edge, false)
	return "legacy-" + hashHex(data)
}

func validLinkID(id string, kinds ...string) bool {
	kind, value, _ := strings.Cut(id, "-")
	length := 32
	if kind == "legacy" {
		length = 64
	}
	_, err := hex.DecodeString(value)
	return slices.Contains(kinds, kind) && len(value) == length && err == nil
}

func (l *linkChanges) validate() error {
	invalid := errors.New("invalid link operation history")
	if l.Version != 1 {
		return invalid
	}
	for id, edge := range l.Additions {
		if !validLinkID(id, "add", "legacy") || !validVaultPath(edge.Source) || !isMarkdown(edge.Source) ||
			!validVaultPath(edge.Target) || !isMarkdown(edge.Target) || edge.Origin != originManual && edge.Origin != originAgent ||
			strings.HasPrefix(id, "legacy-") && id != legacyLinkID(edge) {
			return invalid
		}
	}
	for id, tags := range l.Removals {
		if !validLinkID(id, "remove") || len(tags) == 0 {
			return invalid
		}
		for tag := range tags {
			if !validLinkID(tag, "add", "legacy") {
				return invalid
			}
		}
	}
	for id, identity := range l.Identities {
		if _, ok := l.Additions[id]; !ok || !isHexID(identity.Source) || !isHexID(identity.Target) {
			return invalid
		}
	}
	return nil
}

func decodeLinkChanges(data []byte) (*linkChanges, error) {
	if len(data) > maxLinkBytes {
		return nil, errors.New("link operation history exceeds transfer limit")
	}
	l := &linkChanges{Identities: map[string]linkIdentity{}}
	if err := json.Unmarshal(data, l); err != nil {
		return nil, err
	}
	if l.Additions == nil || l.Removals == nil || l.Identities == nil {
		return nil, errors.New("invalid link operation history")
	}
	return l, l.validate()
}

func validLinkChanges(data []byte) bool { _, err := decodeLinkChanges(data); return err == nil }

func union[V any](into, from map[string]V, equal func(a, b V) bool) error {
	for id, value := range from {
		if local, ok := into[id]; ok && !equal(local, value) {
			return errors.New("a link operation identity was reused")
		}
		into[id] = value
	}
	return nil
}

func same[V comparable](a, b V) bool { return a == b }

func (l *linkChanges) merged(remote *linkChanges) (*linkChanges, error) {
	m := l.clone()
	err := errors.Join(
		union(m.Additions, remote.Additions, same),
		union(m.Removals, remote.Removals, func(a, b idSet) bool { return maps.Equal(a, b) }),
		union(m.Identities, remote.Identities, same),
	)
	if err != nil {
		return nil, err
	}
	return m, m.validate()
}

func (l *linkChanges) equal(o *linkChanges) bool {
	return maps.Equal(l.Additions, o.Additions) && maps.Equal(l.Identities, o.Identities) &&
		maps.EqualFunc(l.Removals, o.Removals, func(a, b idSet) bool { return maps.Equal(a, b) })
}

func (l *linkChanges) removed() idSet {
	all := idSet{}
	for _, tags := range l.Removals {
		maps.Copy(all, tags)
	}
	return all
}

// current has the links in force, at the paths their notes have now. The link
// of a deleted note stays in the history and returns with the note.
func (l *linkChanges) current(entries map[string]*resolvedEntry) map[string]LinkEdge {
	removed, edges := l.removed(), map[string]LinkEdge{}
	owners := map[string]int{}
	for _, e := range entries {
		if !e.isDir {
			for alias := range e.aliases {
				owners[alias]++
			}
		}
	}
	for id, edge := range l.Additions {
		if removed.has(id) {
			continue
		}
		if identity, bound := l.Identities[id]; bound {
			source, target := entries[identity.Source], entries[identity.Target]
			if source == nil || target == nil || source.deleted() || target.deleted() || source.isDir || target.isDir {
				continue
			}
			edge.Source, edge.Target = source.path, target.path
		} else if owners[edge.Source] > 1 || owners[edge.Target] > 1 {
			continue // the path had two notes; linking either would be a guess
		}
		edges[id] = edge
	}
	return edges
}

// bind ties links to identities while the paths still tell which notes they
// are. A tie never changes.
func (l *linkChanges) bind(entries map[string]*resolvedEntry) {
	owner := map[string]string{} // "" for more than one
	for id, e := range entries {
		if e.isDir {
			continue
		}
		for alias := range e.aliases {
			if _, taken := owner[alias]; taken {
				id = ""
			}
			owner[alias] = id
			id = e.id
		}
	}
	for id, edge := range l.Additions {
		if _, bound := l.Identities[id]; bound {
			continue
		}
		if source, target := owner[edge.Source], owner[edge.Target]; source != "" && target != "" {
			l.Identities[id] = linkIdentity{source, target}
		}
	}
}

func (l *linkChanges) add(edge LinkEdge, entries map[string]*resolvedEntry) {
	for _, known := range l.current(entries) {
		if known == edge {
			return
		}
	}
	id := newLinkID("add")
	l.Additions[id] = edge
	if source, target := findPath(entries, edge.Source), findPath(entries, edge.Target); source != nil && target != nil {
		l.Identities[id] = linkIdentity{source.id, target.id}
	}
}

func (l *linkChanges) remove(source, target string, entries map[string]*resolvedEntry) {
	tags := idSet{}
	pairs := map[linkIdentity]bool{{source, target}: true}
	for id, edge := range l.current(entries) {
		if edge.Source == source && edge.Target == target {
			tags[id] = struct{}{}
			pairs[linkIdentity{l.Additions[id].Source, l.Additions[id].Target}] = true
		}
	}
	// An older list still has the link. Its import must not bring it back.
	for pair := range pairs {
		for id, edge := range l.Additions {
			if edge.Source == pair.Source && edge.Target == pair.Target {
				tags[id] = struct{}{}
			}
		}
		for _, origin := range []string{originManual, originAgent} {
			tags[legacyLinkID(LinkEdge{pair.Source, pair.Target, origin})] = struct{}{}
		}
	}
	for tag := range l.removed() {
		delete(tags, tag)
	}
	if len(tags) > 0 {
		l.Removals[newLinkID("remove")] = tags
	}
}

// importList takes in links that have no history.
func (l *linkChanges) importList(edges []LinkEdge) {
	removed, active := l.removed(), map[LinkEdge]bool{}
	for id, edge := range l.Additions {
		if !removed.has(id) {
			active[edge] = true
		}
	}
	for _, edge := range edges {
		if edge.Origin != originWikilink && !active[edge] {
			l.Additions[legacyLinkID(edge)] = edge
		}
	}
}

func decodeLinkStore(data []byte) (linkStore, error) {
	store := linkStore{Links: []LinkEdge{}}
	if len(data) > maxLinkBytes {
		return store, errors.New("invalid link list")
	}
	err := json.Unmarshal(data, &store)
	if err == nil && store.Version != 1 {
		err = errors.New("invalid link list")
	}
	return store, err
}

func validLinkStore(data []byte) bool { _, err := decodeLinkStore(data); return err == nil }

func (f *files) path(relative string) string {
	return filepath.Join(f.root, filepath.FromSlash(relative))
}

func (f *files) hasLinks() bool {
	return exists(f.path(linksFile)) || exists(f.path(linkOperationsFile))
}

// links reads the set, starting it from the list that older versions kept.
func (f *files) links() (*linkChanges, linkStore, error) {
	empty := linkStore{Version: 1, Links: []LinkEdge{}}
	operations, err := readValidated(f.path(linkOperationsFile), validLinkChanges)
	if err != nil {
		return nil, empty, err
	}
	store := empty
	if list, err := readValidated(f.path(linksFile), validLinkStore); err != nil {
		if operations == nil {
			return nil, empty, err
		}
	} else if list != nil {
		if store, err = decodeLinkStore(list); err != nil {
			return nil, empty, err
		}
	}
	if operations != nil {
		history, err := decodeLinkChanges(operations)
		return history, store, err
	}
	history := newLinkChanges()
	history.importList(store.Links)
	return history, store, history.validate()
}

func (f *files) saveLinks(history *linkChanges, store linkStore) error {
	data, err := toJSON(history, true)
	if err != nil {
		return err
	}
	// First the set: the list can be made from it again.
	if err := writeValidated(f.path(linkOperationsFile), data, validLinkChanges); err != nil {
		return err
	}
	entries, err := f.entries()
	if err != nil {
		return err
	}
	list, pairs := []LinkEdge{}, map[linkIdentity]bool{}
	for _, edge := range history.current(entries) {
		list, pairs[linkIdentity{edge.Source, edge.Target}] = append(list, edge), true
	}
	for _, edge := range store.Links {
		if edge.Origin == originWikilink && !pairs[linkIdentity{edge.Source, edge.Target}] {
			list = append(list, edge)
		}
	}
	order := func(origin string) int {
		return slices.Index([]string{originWikilink, originManual, originAgent}, origin)
	}
	slices.SortFunc(list, func(a, b LinkEdge) int {
		return cmp.Or(strings.Compare(a.Source, b.Source), strings.Compare(a.Target, b.Target), cmp.Compare(order(a.Origin), order(b.Origin)))
	})
	if data, err = toJSON(linkStore{1, slices.Compact(list)}, true); err != nil {
		return err
	}
	return writeValidated(f.path(linksFile), data, validLinkStore)
}

func (f *files) bindLinks() error {
	if !f.hasLinks() {
		return nil
	}
	history, store, err := f.links()
	if err != nil {
		return err
	}
	entries, err := f.entries()
	if err != nil {
		return err
	}
	history.bind(entries)
	return f.saveLinks(history, store)
}

func (f *files) applyLinks(operations []LinkOperation, origin string) error {
	history, store, err := f.links()
	if err != nil {
		return err
	}
	entries, err := f.entries()
	if err != nil {
		return err
	}
	for _, op := range operations {
		if op.Action == "add" {
			if !f.exists(op.Source) || !f.exists(op.Target) {
				return cmdError("errors.noteNotFound")
			}
			history.add(LinkEdge{op.Source, op.Target, origin}, entries)
		} else {
			history.remove(op.Source, op.Target, entries)
		}
	}
	if err := history.validate(); err != nil {
		return err
	}
	return f.saveLinks(history, store)
}

// receiveLinks merges the links of another device.
func (f *files) receiveLinks(path string, data []byte) (bool, error) {
	history, store, err := f.links()
	if err != nil {
		return false, err
	}
	merged := history.clone()
	if path == linkOperationsFile {
		remote, err := decodeLinkChanges(data)
		if err != nil {
			return false, err
		}
		if merged, err = history.merged(remote); err != nil {
			return false, err
		}
	} else {
		list, err := decodeLinkStore(bytes.TrimSpace(data))
		if err != nil {
			return false, err
		}
		merged.importList(list.Links)
		if err := merged.validate(); err != nil {
			return false, err
		}
	}
	if merged.equal(history) && f.hasLinks() {
		return false, nil
	}
	return true, f.saveLinks(merged, store)
}
