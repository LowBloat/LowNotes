package backend

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/reearth/ygo/crdt"
	"lukechampine.com/blake3"

	"lownotes/internal/local"
)

// cmdError is a plain error string the interface compares against
// (for example "errors.noteNotFound").
type cmdError string

func (e cmdError) Error() string { return string(e) }

// retry repeats an operation that Windows can fail transiently while an
// antivirus or indexer holds the file. A missing or existing file is an answer.
func retry(op func() error) error {
	var err error
	for attempt := range 8 {
		if err = op(); err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) {
			return err
		}
		time.Sleep(time.Duration(5*(attempt+1)) * time.Millisecond)
	}
	return err
}

func readFile(path string) (data []byte, err error) {
	err = retry(func() error { data, err = os.ReadFile(path); return err })
	return data, err
}

func renamePath(from, to string) error { return retry(func() error { return os.Rename(from, to) }) }

// removeFile succeeds when the file is already gone.
func removeFile(path string) error {
	err := retry(func() error { return os.Remove(path) })
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// removeJournal deletes the backup first: a leftover one would replay.
func removeJournal(file string) error {
	if err := removeFile(backupPath(file)); err != nil {
		return err
	}
	return removeFile(file)
}

func inOrder(steps ...func() error) error {
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

func removeAll(path string) error { return retry(func() error { return os.RemoveAll(path) }) }

// flush survives a power failure. Tests do without.
var flush = (*os.File).Sync

// writeAtomic writes through a temporary file in the same folder, flushes
// it, and renames it over the target.
func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".lownotes-write-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err = tmp.Write(data); err == nil {
		err = flush(tmp)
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

func backupPath(path string) string { return local.BackupPath(path) }

// writeValidated replaces a file that LowNotes owns, keeping the previous valid
// version beside it. Data that does not pass the check is never written.
func writeValidated(path string, data []byte, valid func([]byte) bool) error {
	if !valid(data) {
		return errors.New("refusing to persist invalid data")
	}
	previous, err := readFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case bytes.Equal(previous, data):
		return nil
	case valid(previous):
		if err := writeAtomic(backupPath(path), previous); err != nil {
			return err
		}
	default:
		if err := quarantine(path, previous); err != nil {
			return err
		}
		reportRecovery(path, false)
	}
	return writeAtomic(path, data)
}

// readValidated returns nil when neither the file nor its backup exists. A
// damaged file is kept aside and replaced by its backup; without a valid one
// it stays where it is, and the caller must not write defaults over it.
func readValidated(path string, valid func([]byte) bool) ([]byte, error) {
	data, err := readFile(path)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		return nil, err
	}
	if !missing && valid(data) {
		return data, nil
	}
	backup, backupErr := readFile(backupPath(path))
	if backupErr == nil && valid(backup) {
		if !missing {
			if err := quarantine(path, data); err != nil {
				return nil, err
			}
		}
		if err := writeAtomic(path, backup); err != nil {
			return nil, err
		}
		reportRecovery(path, true)
		return backup, nil
	}
	if missing && errors.Is(backupErr, fs.ErrNotExist) {
		return nil, nil
	}
	reportRecovery(path, false)
	return nil, cmdError("storage.corrupt")
}

func quarantine(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".corrupt-*")
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Sync(), file.Close())
}

// recoveryNotice tells the interface that a file was restored, or could not be.
type recoveryNotice struct {
	Path      string `json:"path"`
	Recovered bool   `json:"recovered"`
}

var notices struct {
	sync.Mutex
	list []recoveryNotice
}

func reportRecovery(path string, recovered bool) {
	notices.Lock()
	defer notices.Unlock()
	if notice := (recoveryNotice{path, recovered}); !slices.Contains(notices.list, notice) {
		notices.list = append(notices.list, notice)
		if recovered {
			slog.Warn("storage: recovered, or kept a copy", "path", path)
		} else {
			slog.Error("storage: could not recover", "path", path)
		}
	}
}

func takeNotices() []recoveryNotice {
	notices.Lock()
	defer notices.Unlock()
	list := notices.list
	notices.list = nil
	if list == nil {
		list = []recoveryNotice{}
	}
	return list
}

// toJSON writes the same bytes as serde_json, which devices compare and hash:
// Go would escape <, >, & and two line separators.
func toJSON(value any, pretty bool) ([]byte, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if pretty {
		encoder.SetIndent("", "  ")
	}
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	data := bytes.TrimSuffix(out.Bytes(), []byte("\n"))
	if !bytes.Contains(data, []byte(`\u202`)) {
		return data, nil
	}
	plain := make([]byte, 0, len(data))
	for i := 0; i < len(data); i++ {
		switch {
		case bytes.HasPrefix(data[i:], []byte(`\u2028`)), bytes.HasPrefix(data[i:], []byte(`\u2029`)):
			plain = utf8.AppendRune(plain, 0x2020+rune(data[i+5]-'0'))
			i += 5
		case data[i] == '\\':
			plain = append(plain, data[i], data[i+1])
			i++
		default:
			plain = append(plain, data[i])
		}
	}
	return plain, nil
}

func hashHex(data []byte) string {
	sum := blake3.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// deterministicClient is the document author id that every device derives from
// the same seed. Yjs ids have 53 bits.
func deterministicClient(seed []byte) crdt.ClientID {
	sum := blake3.Sum256(seed)
	return crdt.ClientID(binary.LittleEndian.Uint64(sum[:8]) & (1<<53 - 1))
}

func isHexID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, c := range []byte(id) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func randomID() string {
	var id [32]byte
	_, _ = rand.Read(id[:]) // never fails since Go 1.24
	return hex.EncodeToString(id[:])
}

// validVaultPath accepts the paths a catalog may hold: "/" separators, no
// hidden, empty or escaping segment.
func validVaultPath(path string) bool {
	if path == "" || len(path) > 4096 || strings.ContainsFunc(path, func(r rune) bool {
		return unicode.IsControl(r) || r == '\\' || r == ':'
	}) {
		return false
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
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
		if strings.ContainsAny(segment, ":*?\"<>|") || !namable(segment) {
			return "", cmdError("errors.invalidPathChars")
		}
		resolved = filepath.Join(resolved, segment)
	}
	return resolved, nil
}

// namable tells whether this system can have a file with this name and find it
// again by the same one.
func namable(name string) bool {
	if runtime.GOOS != "windows" {
		return len(name) <= 255
	}
	return utf16Len(name) <= 255 && filepath.IsLocal(name) && strings.TrimRight(name, ". ") == name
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
