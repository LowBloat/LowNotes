package diagnostics

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func TestTheLogStaysSmall(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "logs")
	log := &logFile{path: filepath.Join(folder, "lownotes.log")}
	t.Cleanup(func() { _ = debug.SetCrashOutput(nil, debug.CrashOptions{}) })
	line := bytes.Repeat([]byte("x"), maxBytes/4)
	line[len(line)-1] = '\n'
	stderr := os.Stderr
	os.Stderr, _ = os.Open(os.DevNull)
	defer func() { os.Stderr = stderr }()
	for range 41 {
		if n, err := log.Write(line); n != len(line) || err != nil {
			t.Fatal(n, err)
		}
	}
	entries, _ := os.ReadDir(folder)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
		if info, _ := os.Stat(filepath.Join(folder, entry.Name())); info.Size() > maxBytes || info.Size() == 0 {
			t.Errorf("%s has %d bytes", entry.Name(), info.Size())
		}
	}
	if got := strings.Join(names, " "); got != "lownotes.log lownotes.log.1 lownotes.log.2 lownotes.log.3" {
		t.Error(got)
	}
	// The next start goes on with the same file.
	_ = log.file.Close()
	before, _ := os.Stat(log.path)
	next := &logFile{path: log.path}
	_, _ = next.Write([]byte("next\n"))
	_ = next.file.Close()
	if after, _ := os.Stat(log.path); after.Size() != before.Size()+5 {
		t.Errorf("%d bytes after %d", after.Size(), before.Size())
	}
}

func TestOnlyWarningsOfTheLibraries(t *testing.T) {
	var out bytes.Buffer
	own, library := reflect.ValueOf(Folder).Pointer(), reflect.ValueOf(strings.ToUpper).Pointer()
	tell := func(h slog.Handler, level slog.Level, pc uintptr) bool {
		out.Reset()
		if h = h.WithAttrs(nil).WithGroup("g"); h.Enabled(context.Background(), level) {
			_ = h.Handle(context.Background(), slog.NewRecord(time.Now(), level, "message", pc+1))
		}
		return out.Len() > 0
	}
	normal, detailed := newHandler(&out, slog.LevelInfo), newHandler(&out, slog.LevelDebug)
	for _, test := range []struct {
		handler slog.Handler
		level   slog.Level
		pc      uintptr
		told    bool
	}{
		{normal, slog.LevelInfo, own, true}, {normal, slog.LevelDebug, own, false},
		{normal, slog.LevelInfo, library, false}, {normal, slog.LevelWarn, library, true},
		{detailed, slog.LevelDebug, own, true}, {detailed, slog.LevelInfo, library, false},
		{wailsHandler{newHandler(&out, slog.LevelWarn)}, slog.LevelInfo, own, false},
		{wailsHandler{newHandler(&out, slog.LevelWarn)}, slog.LevelError, library, true},
	} {
		if tell(test.handler, test.level, test.pc) != test.told {
			t.Errorf("%+v", test)
		}
	}
}

func TestAddressesAndPanicsStayOut(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(newHandler(&out, slog.LevelInfo))
	secret := "https://user:sk-key@example.org/search?q=my+secret"
	failed := &url.Error{Op: "Get", URL: secret, Err: errors.New("no route")}
	log.Warn("failed", "error", fmt.Errorf("asking: %w", failed))
	log.Warn("failed", "error", errors.Join(errors.New("first"), failed))
	log.Warn("failed", "panic", Cause("my secret"), "other", Cause(fmt.Errorf("my secret")))
	_, parse := url.Parse(secret + "%zz\x7f")
	log.Warn("failed", "error", parse)
	text := out.String()
	if strings.Contains(text, "secret") || strings.Contains(text, "sk-key") || strings.Count(text, "example.org") != 2 || strings.Count(text, "no route") != 2 {
		t.Error(text)
	}
	func() {
		defer func() { text = Cause(recover()) }()
		var none []int
		_ = none[len(text)]
	}()
	if !strings.Contains(text, "out of range") {
		t.Error(text)
	}
}

// The test starts itself again to crash.
func TestACrashIsInTheLog(t *testing.T) {
	if os.Getenv("LOWNOTES_CRASH") != "" {
		Setup()
		slog.Info("before")
		go func() { panic("the crash") }()
		time.Sleep(10 * time.Second)
		return
	}
	folder := t.TempDir()
	again := exec.Command(os.Args[0], "-test.run", "^TestACrashIsInTheLog$")
	again.Env = append(os.Environ(), "LOWNOTES_CRASH=1", "LOWNOTES_CONFIG_DIR="+folder)
	if err := again.Run(); err == nil {
		t.Fatal("it did not crash")
	}
	data, err := os.ReadFile(filepath.Join(folder, "logs", "lownotes.log"))
	if text := string(data); err != nil || !strings.Contains(text, "msg=before") || !strings.Contains(text, "panic: the crash") || !strings.Contains(text, "diagnostics_test.go") {
		t.Errorf("%v %s", err, text)
	}
}
