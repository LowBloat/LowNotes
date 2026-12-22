package backend

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"lownotes/internal/p2p"
)

// Pictures pasted into notes, one file each, named by the hash of what is in it.
// A note names one as lownotes-image:<name>. v0.5 kept them in a database, which
// is read and never changed; see oldimages.go.

const (
	imagesFolder  = ".lownotes/images"
	maxImageBytes = 16 << 20 // with base64 it still fits a sync packet
	imageLink     = "lownotes-image:"

	// ImagesPath is where the page finds what App.Images serves.
	ImagesPath = "/lownotes-image"
)

type imageFormat struct {
	name, mime string
	is         func(data []byte) bool
}

var imageFormats = []imageFormat{
	{"png", "image/png", startsWith("\x89PNG\r\n\x1a\n")},
	{"jpg", "image/jpeg", startsWith("\xff\xd8\xff")},
	{"gif", "image/gif", func(data []byte) bool { return startsWith("GIF87a")(data) || startsWith("GIF89a")(data) }},
	{"webp", "image/webp", func(data []byte) bool {
		return startsWith("RIFF")(data) && len(data) >= 12 && string(data[8:12]) == "WEBP"
	}},
	{"bmp", "image/bmp", startsWith("BM")},
}

func startsWith(magic string) func(data []byte) bool {
	return func(data []byte) bool { return bytes.HasPrefix(data, []byte(magic)) }
}

func formatOf(data []byte) *imageFormat {
	for i := range imageFormats {
		if imageFormats[i].is(data) {
			return &imageFormats[i]
		}
	}
	return nil
}

// validImageName accepts <blake3>.<format>.
func validImageName(name string) bool {
	id, format, _ := strings.Cut(name, ".")
	if !isHexID(id) || strings.ToLower(id) != id {
		return false
	}
	for _, known := range imageFormats {
		if known.name == format {
			return true
		}
	}
	return false
}

func nameImage(data []byte) string { return hashHex(data) + "." + formatOf(data).name }

// checkImage tells whether data is the picture with this name.
func checkImage(name string, data []byte) error {
	if !validImageName(name) || len(data) > maxImageBytes || formatOf(data) == nil || nameImage(data) != name {
		return cmdError("errors.localImageInvalid")
	}
	return nil
}

// imageStore has the pictures of a vault. They never change, so it needs no
// lock of the vault.
type imageStore struct {
	root     string
	mu       sync.Mutex
	imported [2][2]int64 // the database of v0.5 and its journal, as they were when read
}

func (s *imageStore) path(name string) string {
	return filepath.Join(s.root, filepath.FromSlash(imagesFolder), name)
}

func (s *imageStore) list() []p2p.FileMeta {
	s.importOld()
	entries, _ := os.ReadDir(s.path(""))
	var list []p2p.FileMeta
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || !validImageName(entry.Name()) || info.Size() > maxImageBytes {
			continue
		}
		id, _, _ := strings.Cut(entry.Name(), ".")
		list = append(list, p2p.FileMeta{Path: imagesFolder + "/" + entry.Name(), Size: uint64(info.Size()), Hash: id})
	}
	return list
}

func (s *imageStore) load(name string) ([]byte, error) {
	if !validImageName(name) {
		return nil, cmdError("errors.localImageInvalid")
	}
	data, err := readFile(s.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		s.importOld()
		data, err = readFile(s.path(name))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, cmdError("errors.localImageNotFound")
	}
	if err != nil {
		return nil, err
	}
	if err := checkImage(name, data); err != nil {
		// Out of the way, so that another device can send it again.
		slog.Warn("images: a picture is damaged and was set aside")
		_ = renamePath(s.path(name), s.path(name)+".damaged")
		return nil, err
	}
	return data, nil
}

// add keeps a picture and tells whether it was missing.
func (s *imageStore) add(name string, data []byte) (bool, error) {
	if err := checkImage(name, data); err != nil {
		return false, err
	}
	if exists(s.path(name)) {
		return false, nil
	}
	return true, writeAtomic(s.path(name), data)
}

// addPasted keeps a picture from the clipboard and returns the link to it.
func (s *imageStore) addPasted(data []byte) (string, error) {
	data, err := shrinkImage(data)
	if err != nil {
		return "", err
	}
	if len(data) > maxImageBytes {
		return "", cmdError("errors.localImageStoredTooLarge")
	}
	name := nameImage(data)
	if _, err := s.add(name, data); err != nil {
		slog.Error("images: a picture cannot be saved", "error", err)
		return "", cmdError("errors.localImageSave")
	}
	return imageLink + name, nil
}

// images finds the pictures of any vault in the settings, open or not.
func (a *App) images(vaultID string) *imageStore {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, v := range a.settings.Vaults {
		if v.ID == vaultID {
			return a.open(v.Path, v.ID).images
		}
	}
	return nil
}

// Images serves the pictures to the page and takes in the pasted ones. Their
// bytes do not go through Invoke, which would carry them as text.
func (a *App) Images() http.Handler {
	routes := http.NewServeMux()
	routes.HandleFunc("GET "+ImagesPath+"/{vault}/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		name := r.PathValue("name")
		store := a.images(r.PathValue("vault"))
		if store == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		data, err := store.load(name)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", formatOf(data).mime)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(data)
	})
	routes.HandleFunc("POST "+ImagesPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxUploadBytes+1))
		link := ""
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			err = cmdError("errors.imageTooLarge")
		case err != nil:
			err = cmdError("errors.imageInvalid")
		default:
			link, err = a.pasteImage(r.Context(), r.URL.Query().Get("provider"), r.URL.Query().Get("vault"), data)
		}
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			link = err.Error()
		}
		_, _ = io.WriteString(w, link)
	})
	return routes
}
