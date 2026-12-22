// LowNotes v6 experiment: Go + Wails v3 backend for the Svelte interface.
package main

import (
	"embed"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"

	"lownotes/internal/backend"
	"lownotes/internal/p2p"
)

//go:embed all:build
var assets embed.FS

// Bridge is the single bound service: the interface calls
// main.Bridge.Invoke(command, args) for every command.
type Bridge struct{ app *backend.App }

func (b *Bridge) Invoke(command string, args json.RawMessage) (any, error) {
	result, err := b.app.Invoke(command, args)
	if result == nil {
		// Wails sends a bare nil as {}, which the interface takes for a value.
		result = json.RawMessage("null")
	}
	return result, err
}

type host struct {
	app    *application.App
	window *application.WebviewWindow
	shown  sync.Once
}

func (h *host) Emit(name string, data any) { h.app.Event.Emit(name, data) }

func (h *host) WindowPainted(background string) {
	if colour, ok := parseHex(background); ok {
		h.window.SetBackgroundColour(colour)
	}
	h.shown.Do(func() {
		h.window.Show()
		h.window.Maximise()
		h.window.Focus()
	})
}

// picked is what a file dialog answered. On Windows, Wails reports a cancelled one
// as an error of an internal package.
func picked(path string, err error) (string, error) {
	if err != nil && err.Error() == "cancelled by user" {
		return "", nil
	}
	return path, err
}

func (h *host) PickFolder(title string) (string, error) {
	return picked(h.app.Dialog.OpenFile().
		CanChooseDirectories(true).
		CanChooseFiles(false).
		CanCreateDirectories(true).
		SetTitle(title).
		AttachToWindow(h.window).
		PromptForSingleSelection())
}

func (h *host) PickSave(name, label, extension string) (string, error) {
	return picked(h.app.Dialog.SaveFile().
		CanCreateDirectories(true).
		SetFilename(name).
		AddFilter(label, "*."+extension).
		AttachToWindow(h.window).
		PromptForSingleSelection())
}

func (h *host) OpenURL(url string) error { return h.app.Browser.OpenURL(url) }

func (h *host) Quit() { h.app.Quit() }

func (h *host) Relaunch() {
	if exe, err := os.Executable(); err == nil {
		_ = exec.Command(exe, os.Args[1:]...).Start()
	}
	h.app.Quit()
}

func parseHex(value string) (application.RGBA, bool) {
	value = strings.TrimPrefix(strings.TrimSpace(value), "#")
	if len(value) != 6 {
		return application.RGBA{}, false
	}
	n, err := strconv.ParseUint(value, 16, 32)
	if err != nil {
		return application.RGBA{}, false
	}
	return application.NewRGB(uint8(n>>16), uint8(n>>8), uint8(n)), true
}

// content is what the window loads: the interface, and what the backend serves.
func content(app *backend.App) http.Handler {
	pages, files := application.AssetFileServerFS(assets), app.Files()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, backend.FilesPrefix) {
			files.ServeHTTP(w, r)
			return
		}
		pages.ServeHTTP(w, r)
	})
}

func main() {
	h := &host{}
	bridge := &Bridge{app: backend.New(h)}
	app := application.New(application.Options{
		Name:        "LowNotes",
		Description: "Local-first Markdown notes",
		Services:    []application.Service{application.NewService(bridge)},
		Assets:      application.AssetOptions{Handler: content(bridge.app)},
		Windows:     application.WindowsOptions{},
		OnShutdown:  func() { bridge.app.StopNetwork() },
	})
	h.app = app

	// Frameless, maximized and hidden until the themed page asks to be shown.
	h.window = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:             "main",
		Title:            "LowNotes",
		Width:            1100,
		Height:           750,
		MinWidth:         640,
		MinHeight:        480,
		Frameless:        true,
		Hidden:           true,
		StartState:       application.WindowStateMaximised,
		BackgroundColour: application.NewRGB(250, 250, 250),
		URL:              "/",
	})

	go bridge.app.StartNetwork(p2p.BindIroh)
	go bridge.app.KeepRetention()
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
