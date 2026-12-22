package backend

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// NoteChunk is a part of a note that answers a search. Port of rag.rs.
type NoteChunk struct {
	NotePath     string  `json:"note_path"`
	NoteTitle    string  `json:"note_title"`
	SectionTitle string  `json:"section_title"`
	LineNumber   int     `json:"line_number"`
	Content      string  `json:"content"`
	Score        float32 `json:"score"`
}

// searchNotes looks for words and phrases, best parts first.
func searchNotes(v activeVault, query string, limit int) ([]NoteChunk, error) {
	found := []NoteChunk{}
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return found, nil
	}
	terms := map[string]struct{}{}
	for _, term := range strings.FieldsFunc(query, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) }) {
		if len(term) >= 2 {
			terms[term] = struct{}{}
		}
	}
	items, err := listVaultItems(v.files.root)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if item.IsDir || !isMarkdown(item.Path) {
			continue
		}
		content, err := readNoteFile(v.files.root, item.Path)
		if err != nil {
			continue
		}
		for _, chunk := range splitNote(item.Path, item.Title, content) {
			if chunk.Score = chunk.score(query, terms); chunk.Score > 0 {
				found = append(found, chunk)
			}
		}
	}
	slices.SortStableFunc(found, func(a, b NoteChunk) int { return cmp.Compare(b.Score, a.Score) })
	return found[:min(limit, len(found))], nil
}

// splitNote cuts at headings, and at the first empty line after 12 lines.
func splitNote(path, title, content string) (chunks []NoteChunk) {
	section, start := "Introduction", 1
	var lines []string
	flush := func() {
		if len(lines) > 0 {
			chunks = append(chunks, NoteChunk{path, title, section, start, strings.Join(lines, "\n"), 0})
			lines = nil
		}
	}
	number := 0
	for line := range strings.Lines(content) {
		number++
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			flush()
			section = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
		} else if trimmed == "" && len(lines) >= 12 {
			flush()
			continue
		}
		if len(lines) == 0 {
			start = number
		}
		lines = append(lines, line)
	}
	flush()
	return chunks
}

func (c NoteChunk) score(query string, terms map[string]struct{}) (score float32) {
	content, title := strings.ToLower(c.Content), strings.ToLower(c.NoteTitle)
	section, path := strings.ToLower(c.SectionTitle), strings.ToLower(c.NotePath)
	add := func(yes bool, points float32) {
		if yes {
			score += points
		}
	}
	add(strings.Contains(content, query), 25)
	add(strings.Contains(title, query) || strings.Contains(path, query), 35)
	add(strings.Contains(section, query), 20)
	for term := range terms {
		add(strings.Contains(title, term), 10)
		add(strings.Contains(section, term), 6)
		add(strings.Contains(path, term), 8)
		score += float32(min(5, strings.Count(content, term))) * 2
	}
	return score
}

func quoteChunks(chunks []NoteChunk) string {
	var parts []string
	for _, c := range chunks {
		parts = append(parts, "---\n[Note: "+c.NoteTitle+" ("+c.NotePath+"), Section: "+c.SectionTitle+
			", Line: "+strconv.Itoa(c.LineNumber)+"]\n"+c.Content+"\n---")
	}
	return strings.Join(parts, "\n\n")
}
