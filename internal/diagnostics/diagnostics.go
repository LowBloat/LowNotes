// Package diagnostics keeps the log that helps to find out why something failed.
// It has errors, file names and names of devices: never what is in a note, keys,
// pairing codes, or what the user asked the assistant or searched for. Port of
// logging.rs.
package diagnostics

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"

	"lownotes/internal/local"
)

const (
	maxBytes = 2 << 20
	kept     = 3 // older files, lownotes.log.1 being the newest
)

// Folder is where the log is.
func Folder() string { return filepath.Join(local.DataDir(), "logs") }

// Setup sends the log to the file, which is only opened when there is something to
// write, and to the terminal if there is one. LOWNOTES_LOG=debug tells more about
// LowNotes itself. The logger that it returns is for Wails.
func Setup() (wails *slog.Logger) {
	level := slog.LevelInfo
	if name := os.Getenv("LOWNOTES_LOG"); name != "" {
		_ = level.UnmarshalText([]byte(name))
	}
	out := &logFile{path: filepath.Join(Folder(), "lownotes.log")}
	slog.SetDefault(slog.New(newHandler(out, level)))
	return slog.New(wailsHandler{newHandler(out, slog.LevelWarn)})
}

// handler lets through what LowNotes says from a level on, and only warnings and
// errors of the libraries.
type handler struct {
	slog.Handler
}

func newHandler(out io.Writer, level slog.Level) handler {
	return handler{slog.NewTextHandler(out, &slog.HandlerOptions{Level: level, ReplaceAttr: clean})}
}

func (h handler) Handle(ctx context.Context, record slog.Record) error {
	// The "log" package of Go does not say where a message comes from.
	if record.Level < slog.LevelWarn && record.PC != 0 && !ours(functionOf(record)) {
		return nil
	}
	return h.Handler.Handle(ctx, record)
}

func (h handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return handler{h.Handler.WithAttrs(attrs)}
}

func (h handler) WithGroup(name string) slog.Handler { return handler{h.Handler.WithGroup(name)} }

func ours(function string) bool {
	return strings.HasPrefix(function, "lownotes/") || strings.HasPrefix(function, "main.")
}

func functionOf(record slog.Record) string {
	frame, _ := runtime.CallersFrames([]uintptr{record.PC}).Next()
	return frame.Function
}

// wailsHandler is never given a lower level: in its details, Wails has the
// arguments and results of the commands, with notes and keys in them. It leaves out
// the failed commands, which the backend writes with their names.
type wailsHandler struct{ handler }

func (h wailsHandler) Handle(ctx context.Context, record slog.Record) error {
	if strings.Contains(functionOf(record), "HTTPTransport") {
		return nil
	}
	return h.handler.Handle(ctx, record)
}

func (h wailsHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return wailsHandler{handler{h.Handler.WithAttrs(attrs)}}
}

func (h wailsHandler) WithGroup(name string) slog.Handler {
	return wailsHandler{handler{h.Handler.WithGroup(name)}}
}

// clean leaves only the host of the address that an error of the network has: the
// rest may be a search or a key.
func clean(_ []string, attr slog.Attr) slog.Attr {
	err, ok := attr.Value.Any().(error)
	if !ok {
		return attr
	}
	text := err.Error()
	if failed := (*url.Error)(nil); errors.As(err, &failed) {
		host := "an address"
		if address, err := url.Parse(failed.URL); err == nil && address.Host != "" {
			host = address.Host
		}
		text = strings.ReplaceAll(text, strconv.Quote(failed.URL), host)
		text = strings.ReplaceAll(text, failed.URL, host)
	}
	return slog.String(attr.Key, text)
}

// Cause describes what recover returned. Only the runtime is known to say nothing of
// the data; the stack tells where any other panic was.
func Cause(cause any) string {
	if err, ok := cause.(runtime.Error); ok {
		return err.Error()
	}
	return fmt.Sprintf("%T", cause)
}

// logFile grows up to maxBytes, and then becomes the newest of the older files.
type logFile struct {
	mu    sync.Mutex
	path  string
	file  *os.File
	size  int64
	limit int64
}

// Write never fails for its caller: nothing depends on the log.
func (l *logFile) Write(line []byte) (int, error) {
	_, _ = os.Stderr.Write(line)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil && !l.open() {
		return len(line), nil
	}
	if l.size > 0 && l.size+int64(len(line)) > l.limit {
		l.rotate()
		if l.file == nil {
			return len(line), nil
		}
	}
	n, _ := l.file.Write(line)
	l.size += int64(n)
	return len(line), nil
}

func (l *logFile) open() bool {
	if os.MkdirAll(filepath.Dir(l.path), 0o700) != nil {
		return false
	}
	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	l.file, l.size, l.limit = file, 0, maxBytes
	if info, err := file.Stat(); err == nil {
		l.size = info.Size()
	}
	// What Go prints when it ends the program, which has no terminal.
	_ = debug.SetCrashOutput(file, debug.CrashOptions{})
	return true
}

func (l *logFile) rotate() {
	_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
	_ = l.file.Close()
	l.file = nil
	numbered := func(n int) string { return l.path + "." + strconv.Itoa(n) }
	_ = os.Remove(numbered(kept))
	for n := kept - 1; n > 0; n-- {
		_ = os.Rename(numbered(n), numbered(n+1))
	}
	_ = os.Rename(l.path, numbered(1))
	if l.open() && l.size > 0 {
		l.limit = l.size + maxBytes // another program holds it: try again later
	}
}
