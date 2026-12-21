package backend

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// cmdError is a plain error string the interface compares against
// (for example "errors.noteNotFound").
type cmdError string

func (e cmdError) Error() string { return string(e) }

// retry repeats an operation that Windows can fail transiently while an
// antivirus or indexer holds the file.
func retry(op func() error) error {
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		if err = op(); err == nil || errors.Is(err, os.ErrNotExist) {
			return err
		}
		time.Sleep(time.Duration(10*(attempt+1)) * time.Millisecond)
	}
	return err
}

func renamePath(from, to string) error { return retry(func() error { return os.Rename(from, to) }) }

// writeAtomic writes through a temporary file in the same folder, flushes
// it, and renames it over the target.
func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = renamePath(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}

// safeJoin mirrors vault::safe_join: no escapes, no hidden segments except
// .lownotes.
func safeJoin(root, relative string) (string, error) {
	clean := strings.ReplaceAll(relative, "\\", "/")
	if strings.HasPrefix(clean, "/") || filepath.VolumeName(clean) != "" {
		return "", cmdError("errors.pathEscape")
	}
	resolved := root
	for _, segment := range strings.Split(clean, "/") {
		switch segment {
		case "", ".":
			continue
		case "..":
			return "", cmdError("errors.pathEscape")
		}
		if strings.HasPrefix(segment, ".") && segment != ".lownotes" {
			return "", cmdError("errors.hiddenPath")
		}
		if strings.ContainsAny(segment, ":*?\"<>|") {
			return "", cmdError("errors.invalidPathChars")
		}
		resolved = filepath.Join(resolved, segment)
	}
	return resolved, nil
}

func isMarkdown(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".md" || ext == ".markdown"
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func wrap(err error) error {
	if err == nil {
		return nil
	}
	var c cmdError
	if errors.As(err, &c) {
		return c
	}
	return fmt.Errorf("%v", err)
}
