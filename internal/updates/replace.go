package updates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// replaceFile puts a new AppImage in the place of the one that is running. There
// is always a whole one at its path.
func replaceFile(target string, data []byte) error {
	if !bytes.HasPrefix(data, []byte("\x7fELF")) {
		return errors.New("the update is not an AppImage")
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	next, err := os.CreateTemp(filepath.Dir(target), ".lownotes-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(next.Name())
	_, err = next.Write(data)
	if err = errors.Join(err, next.Sync(), next.Close()); err != nil {
		return err
	}
	if err := os.Chmod(next.Name(), info.Mode().Perm()|0o100); err != nil {
		return err
	}
	return os.Rename(next.Name(), target)
}

// replaceBundle puts the application of a .app.tar.gz in the place of another. The
// previous one comes back if the new one cannot take its place.
func replaceBundle(target string, data []byte) error {
	work, err := os.MkdirTemp(filepath.Dir(target), ".lownotes-update-*") // on the same volume
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(work)
		}
	}()
	staged, previous := filepath.Join(work, "new"), filepath.Join(work, "previous")
	if err := os.Mkdir(staged, 0o755); err != nil {
		return err
	}
	if err := unpack(staged, data); err != nil {
		return err
	}
	if info, err := os.Stat(filepath.Join(staged, "Contents", "MacOS")); err != nil || !info.IsDir() {
		return errors.New("the update is not an application")
	}
	if err := os.Rename(target, previous); err != nil {
		return err
	}
	if err := os.Rename(staged, target); err != nil {
		if back := os.Rename(previous, target); back != nil {
			keep = true
			return errors.Join(err, fmt.Errorf("the previous LowNotes is in %s: %w", previous, back))
		}
		return err
	}
	return nil
}

// unpack leaves out the first folder, which is the application itself. Nothing is
// written outside the folder, not even through a link in the archive.
func unpack(folder string, data []byte) error {
	compressed, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer root.Close()
	for archive := tar.NewReader(compressed); ; {
		entry, err := archive.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		_, name, _ := strings.Cut(strings.TrimPrefix(path.Clean(entry.Name), "./"), "/")
		if name == "" {
			continue
		}
		name = filepath.FromSlash(name)
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		switch entry.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeSymlink:
			err = root.Symlink(entry.Linkname, name)
		case tar.TypeReg:
			var file *os.File
			if file, err = root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, entry.FileInfo().Mode().Perm()|0o600); err == nil {
				_, err = io.Copy(file, archive)
				err = errors.Join(err, file.Close())
			}
		}
		if err != nil {
			return err
		}
	}
}

// bundleOf returns the .app folder that a program is in.
func bundleOf(program string) (string, error) {
	bundle := filepath.Dir(filepath.Dir(filepath.Dir(program)))
	if filepath.Ext(bundle) != ".app" {
		return "", errors.New("LowNotes is not running from an application folder")
	}
	return bundle, nil
}

const workFolder = "lownotes-update-"

// savePackage writes a package to a folder that only this user can enter.
func savePackage(name string, data []byte) (file string, err error) {
	folder, err := os.MkdirTemp("", workFolder+"*")
	if err != nil {
		return "", err
	}
	file = filepath.Join(folder, name)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		_ = os.RemoveAll(folder)
		return "", err
	}
	return file, nil
}

// RemoveLeftovers deletes the installers of earlier updates. The one that has just
// opened LowNotes may still be running, and goes the next time.
func RemoveLeftovers() {
	folders, _ := filepath.Glob(filepath.Join(os.TempDir(), workFolder+"*"))
	for _, folder := range folders {
		_ = os.RemoveAll(folder)
	}
}
