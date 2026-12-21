package backend

import (
	"bufio"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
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
		if hiddenName(name) {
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
	if err != nil || !utf8.Valid(data) { // saving would damage another encoding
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
