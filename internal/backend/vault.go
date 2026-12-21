package backend

import (
	"bufio"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxNoteBytes = 10 * 1024 * 1024

type VaultItem struct {
	Path       string `json:"path"`
	Name       string `json:"name"`
	Title      string `json:"title"`
	ModifiedMs int64  `json:"modified_ms"`
	Size       int64  `json:"size"`
	IsDir      bool   `json:"is_dir"`
}

// listVaultItems mirrors vault::list_vault_items.
func listVaultItems(root string) ([]VaultItem, error) {
	items := []VaultItem{}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return items, nil
	}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || name == "node_modules" || name == "target" {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		isDir := entry.IsDir()
		if !isDir && !isMarkdown(name) {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return nil
		}
		info, infoErr := entry.Info()
		var size, modified int64
		if infoErr == nil {
			size = info.Size()
			modified = info.ModTime().UnixMilli()
		}
		title := name
		if !isDir {
			title = readTitle(path, name)
		}
		items = append(items, VaultItem{
			Path: filepath.ToSlash(rel), Name: name, Title: title,
			ModifiedMs: modified, Size: size, IsDir: isDir,
		})
		return nil
	})
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].IsDir != items[j].IsDir {
			return items[i].IsDir
		}
		return strings.ToLower(items[i].Path) < strings.ToLower(items[j].Path)
	})
	return items, err
}

// readTitle: the first "# " heading in the first 10 lines of the first 4 KiB.
func readTitle(path, fileName string) string {
	if file, err := os.Open(path); err == nil {
		head, _ := io.ReadAll(io.LimitReader(file, 4096))
		file.Close()
		scanner := bufio.NewScanner(strings.NewReader(string(head)))
		for line := 0; line < 10 && scanner.Scan(); line++ {
			trimmed := strings.TrimSpace(scanner.Text())
			if title, ok := strings.CutPrefix(trimmed, "# "); ok {
				if clean := strings.TrimSpace(title); clean != "" {
					return clean
				}
			}
		}
	}
	if base, ok := strings.CutSuffix(fileName, ".md"); ok {
		return base
	}
	if base, ok := strings.CutSuffix(fileName, ".markdown"); ok {
		return base
	}
	return fileName
}

func readNoteFile(root, relative string) (string, error) {
	target, err := safeJoin(root, relative)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", cmdError("errors.noteNotFound")
	}
	if info.Size() > maxNoteBytes {
		return "", cmdError("errors.noteTooLarge")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return "", cmdError("errors.noteReadFail")
	}
	return string(data), nil
}

func defaultNoteContent(lang string) string {
	switch lang {
	case "pt-BR":
		return "# Nova Nota\n\nComece a escrever aqui...\n"
	case "es-ES":
		return "# Nueva Nota\n\nComienza a escribir aquí...\n"
	}
	return "# New Note\n\nStart writing here...\n"
}

func notePath(relative string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(relative), "\\", "/")
	if !strings.HasSuffix(clean, ".md") && !strings.HasSuffix(clean, ".markdown") {
		clean += ".md"
	}
	return clean
}

// createNoteFile writes a new note; it fails when anything is at the path.
func createNoteFile(root, relative, content string) (string, error) {
	clean := notePath(relative)
	target, err := safeJoin(root, clean)
	if err != nil {
		return "", err
	}
	if _, statErr := os.Lstat(target); statErr == nil {
		return "", cmdError("errors.noteExists")
	}
	if err := writeAtomic(target, []byte(content)); err != nil {
		return "", err
	}
	return clean, nil
}

func createFolder(root, relative string) error {
	clean := strings.ReplaceAll(strings.TrimSpace(relative), "\\", "/")
	target, err := safeJoin(root, clean)
	if err != nil {
		return err
	}
	if _, statErr := os.Lstat(target); statErr == nil {
		return cmdError("errors.noteExists")
	}
	return os.MkdirAll(target, 0o755)
}

// markdownUnder lists the notes at or under a vault path ("/" separators).
func markdownUnder(root, relative string) []string {
	target, err := safeJoin(root, relative)
	if err != nil {
		return nil
	}
	var notes []string
	_ = filepath.WalkDir(target, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && isMarkdown(path) {
			if rel, relErr := filepath.Rel(root, path); relErr == nil {
				notes = append(notes, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	return notes
}

type trashEntry struct {
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
}

const entryFile = ".entry.json"

func trashDir(root string) string { return filepath.Join(root, ".lownotes", "trash") }

// trashItem moves an item into .lownotes/trash/<unix-ms>/<path>.
func trashItem(root, relative string) error {
	clean := strings.Trim(strings.ReplaceAll(relative, "\\", "/"), "/")
	source, err := safeJoin(root, clean)
	if err != nil {
		return err
	}
	info, err := os.Lstat(source)
	if err != nil {
		return cmdError("errors.sourceNotFound")
	}
	stamp := time.Now().UnixMilli()
	var slot string
	for {
		slot = filepath.Join(trashDir(root), strconv.FormatInt(stamp, 10))
		if !exists(slot) {
			break
		}
		stamp++
	}
	destination := filepath.Join(slot, filepath.FromSlash(clean))
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	meta, _ := json.Marshal(trashEntry{Path: clean, IsDir: info.IsDir()})
	if err := writeAtomic(filepath.Join(slot, entryFile), meta); err != nil {
		return err
	}
	if err := renamePath(source, destination); err != nil {
		_ = os.RemoveAll(slot)
		return err
	}
	return nil
}

func trashSlots(root string) []string {
	entries, err := os.ReadDir(trashDir(root))
	if err != nil {
		return nil
	}
	var slots []string
	for _, entry := range entries {
		if _, err := strconv.ParseInt(entry.Name(), 10, 64); err == nil && entry.IsDir() &&
			exists(filepath.Join(trashDir(root), entry.Name(), entryFile)) {
			slots = append(slots, entry.Name())
		}
	}
	sort.Slice(slots, func(i, j int) bool {
		a, _ := strconv.ParseInt(slots[i], 10, 64)
		b, _ := strconv.ParseInt(slots[j], 10, 64)
		return a > b
	})
	return slots
}

// restoreLatest moves the most recent trash entry back to its path.
func restoreLatest(root string) (*trashEntry, bool, error) {
	slots := trashSlots(root)
	if len(slots) == 0 {
		return nil, false, nil
	}
	slot := filepath.Join(trashDir(root), slots[0])
	data, err := os.ReadFile(filepath.Join(slot, entryFile))
	if err != nil {
		return nil, false, err
	}
	var entry trashEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, false, err
	}
	target, err := safeJoin(root, entry.Path)
	if err != nil {
		return nil, false, err
	}
	if exists(target) {
		return nil, false, cmdError("errors.targetExists")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, false, err
	}
	if err := renamePath(filepath.Join(slot, filepath.FromSlash(entry.Path)), target); err != nil {
		return nil, false, err
	}
	_ = retry(func() error { return os.RemoveAll(slot) })
	return &entry, len(slots) > 1, nil
}
