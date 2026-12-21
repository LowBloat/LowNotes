package backend

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type LinkEdge struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Origin string `json:"origin"`
}

type LinkOperation struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Action string `json:"action"`
}

type linkStore struct {
	Version int        `json:"version"`
	Links   []LinkEdge `json:"links"`
}

func linksFile(root string) string { return filepath.Join(root, ".lownotes", "links.json") }

func loadLinks(root string) linkStore {
	store := linkStore{Version: 1, Links: []LinkEdge{}}
	if data, err := os.ReadFile(linksFile(root)); err == nil {
		_ = json.Unmarshal(data, &store)
	}
	return store
}

// wikilinkTokens returns the targets of [[...]] outside code, skipping ![[...]] embeds.
func wikilinkTokens(content string) []string {
	var tokens []string
	fence := ""
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		for i := 0; i < len(line); i++ {
			switch {
			case line[i] == '`':
				run := 1
				for i+run < len(line) && line[i+run] == '`' {
					run++
				}
				closing := strings.Index(line[i+run:], strings.Repeat("`", run))
				if closing < 0 {
					i += run - 1
					continue
				}
				i += run + closing + run - 1
			case strings.HasPrefix(line[i:], "[["):
				end := strings.Index(line[i+2:], "]]")
				if end < 0 {
					i = len(line)
					continue
				}
				if i == 0 || line[i-1] != '!' {
					if token := strings.TrimSpace(line[i+2 : i+2+end]); token != "" {
						tokens = append(tokens, token)
					}
				}
				i += 2 + end + 1
			}
		}
	}
	return tokens
}

func normalizedPath(path string) (string, bool) {
	var parts []string
	for _, part := range strings.Split(path, "/") {
		switch part {
		case "", ".":
		case "..":
			if len(parts) == 0 {
				return "", false
			}
			parts = parts[:len(parts)-1]
		default:
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, "/"), true
}

// resolveTarget ports resolve_from_items from links.rs.
func resolveTarget(items []VaultItem, source, token string) (string, bool) {
	clean := strings.SplitN(token, "|", 2)[0]
	if i := strings.IndexAny(clean, "#?"); i >= 0 {
		clean = clean[:i]
	}
	clean = strings.ReplaceAll(strings.Trim(strings.TrimSpace(clean), "<>"), "\\", "/")
	if decoded, err := url.PathUnescape(clean); err == nil {
		clean = decoded
	}
	clean = strings.TrimSpace(clean)
	if clean == "" || strings.Contains(clean, "://") {
		return "", false
	}
	parent := ""
	if i := strings.LastIndex(source, "/"); i >= 0 {
		parent = source[:i]
	}
	var candidates []string
	switch {
	case strings.HasPrefix(clean, "/"):
		candidates = []string{strings.TrimLeft(clean, "/")}
	case strings.HasPrefix(clean, "./") || strings.HasPrefix(clean, "../"):
		candidates = []string{parent + "/" + clean}
	case strings.Contains(clean, "/"):
		candidates = []string{clean, parent + "/" + clean}
	default:
		candidates = []string{parent + "/" + clean, clean}
	}
	for _, candidate := range candidates {
		path, ok := normalizedPath(candidate)
		if !ok {
			continue
		}
		lower := strings.ToLower(path)
		withExt := lower
		if !strings.HasSuffix(lower, ".md") && !strings.HasSuffix(lower, ".markdown") {
			withExt = lower + ".md"
		}
		for _, item := range items {
			itemLower := strings.ToLower(item.Path)
			if !item.IsDir && (itemLower == lower || itemLower == withExt) {
				return item.Path, true
			}
		}
	}
	if strings.Contains(clean, "/") {
		return "", false
	}
	title := strings.ToLower(clean)
	title = strings.TrimSuffix(strings.TrimSuffix(title, ".markdown"), ".md")
	found := ""
	for _, item := range items {
		if !item.IsDir && strings.ToLower(item.Title) == title {
			if found != "" {
				return "", false
			}
			found = item.Path
		}
	}
	return found, found != ""
}

func graphLinks(root string) ([]LinkEdge, error) {
	items, err := listVaultItems(root)
	if err != nil {
		return nil, err
	}
	notes := map[string]bool{}
	for _, item := range items {
		if !item.IsDir {
			notes[item.Path] = true
		}
	}
	edges := []LinkEdge{}
	seen := map[[2]string]bool{}
	manual := loadLinks(root).Links
	sort.SliceStable(manual, func(i, j int) bool { return manual[i].Origin == "manual" && manual[j].Origin != "manual" })
	for _, edge := range manual {
		key := [2]string{edge.Source, edge.Target}
		if edge.Origin != "wikilink" && notes[edge.Source] && notes[edge.Target] && edge.Source != edge.Target && !seen[key] {
			seen[key] = true
			edges = append(edges, edge)
		}
	}
	for _, item := range items {
		if item.IsDir {
			continue
		}
		content, err := readNoteFile(root, item.Path)
		if err != nil {
			continue
		}
		for _, token := range wikilinkTokens(content) {
			target, ok := resolveTarget(items, item.Path, token)
			key := [2]string{item.Path, target}
			if ok && target != item.Path && !seen[key] {
				seen[key] = true
				edges = append(edges, LinkEdge{Source: item.Path, Target: target, Origin: "wikilink"})
			}
		}
	}
	return edges, nil
}

func applyLinkOperations(root string, operations []LinkOperation, origin string) error {
	if origin == "" {
		origin = "manual"
	}
	store := loadLinks(root)
	for _, op := range operations {
		kept := store.Links[:0]
		for _, edge := range store.Links {
			if !(edge.Source == op.Source && edge.Target == op.Target && edge.Origin == origin) {
				kept = append(kept, edge)
			}
		}
		store.Links = kept
		if op.Action == "add" {
			store.Links = append(store.Links, LinkEdge{Source: op.Source, Target: op.Target, Origin: origin})
		}
	}
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(linksFile(root), data)
}
