package backend

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"lownotes/internal/p2p"
)

// Pictures pasted into notes, named by their hash. v0.5 keeps them in a
// database and exchanges them one by one; here each is a file. They are stored
// and passed on to other devices, and not shown yet.

const (
	imagesFolder  = ".lownotes/images"
	maxImageBytes = 16 << 20
)

// validImageName accepts <blake3>.<format>.
func validImageName(name string) bool {
	id, format, ok := strings.Cut(name, ".")
	return ok && isHexID(id) && strings.ToLower(id) == id && imageFormats[format] != nil
}

var imageFormats = map[string]func(data []byte) bool{
	"png": startsWith("\x89PNG\r\n\x1a\n"),
	"jpg": startsWith("\xff\xd8\xff"),
	"gif": func(data []byte) bool { return startsWith("GIF87a")(data) || startsWith("GIF89a")(data) },
	"webp": func(data []byte) bool {
		return startsWith("RIFF")(data) && len(data) >= 12 && string(data[8:12]) == "WEBP"
	},
	"bmp": startsWith("BM"),
}

func startsWith(magic string) func(data []byte) bool {
	return func(data []byte) bool { return bytes.HasPrefix(data, []byte(magic)) }
}

func (f *files) images() []p2p.FileMeta {
	entries, _ := os.ReadDir(f.path(imagesFolder))
	var list []p2p.FileMeta
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || !validImageName(entry.Name()) || info.Size() > maxImageBytes {
			continue
		}
		list = append(list, p2p.FileMeta{
			Path: imagesFolder + "/" + entry.Name(), Size: uint64(info.Size()), Hash: strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())),
		})
	}
	return list
}

func (f *files) receiveImage(path string, data []byte) (bool, error) {
	name, _ := strings.CutPrefix(path, imagesFolder+"/")
	if !validImageName(name) || len(data) > maxImageBytes {
		return false, errors.New("invalid image")
	}
	id, format, _ := strings.Cut(name, ".")
	if hashHex(data) != id || !imageFormats[format](data) {
		return false, errors.New("the image does not match its name")
	}
	target := f.path(path)
	if exists(target) {
		return false, nil
	}
	return true, writeAtomic(target, data)
}
