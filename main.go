// LowNotes: the window, the tray and the bridge between the Svelte interface and
// internal/backend.
package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"lownotes/internal/backend"
	"lownotes/internal/diagnostics"
	"lownotes/internal/local"
	"lownotes/internal/p2p"
	"lownotes/internal/updates"
)

//go:embed all:build
var assets embed.FS

//go:embed package.json
var packageJSON []byte

//go:embed packaging/tray.png
var trayIcon []byte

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

	tray                 *application.Menu
	openEntry, quitEntry *application.MenuItem
	quitting             atomic.Bool

	bar menuBar
}

func (h *host) Emit(name string, data any) { h.app.Event.Emit(name, data) }

// WindowPainted is called when the theme changes too, which must not bring back a
// window that was closed to the tray.
func (h *host) WindowPainted(background string) {
	if colour, ok := parseHex(background); ok {
		h.window.SetBackgroundColour(colour)
	}
	h.showOnce()
}

func (h *host) showOnce() { h.shown.Do(h.bringUp) }

// ShowWindow is called when an AI app needs an answer of the user.
func (h *host) ShowWindow() { h.show() }

// show brings the window back from the tray, the taskbar or behind others.
func (h *host) show() {
	h.showOnce()
	h.window.Show()
	h.window.UnMinimise()
	h.window.Focus()
}

func (h *host) bringUp() {
	h.window.Show()
	h.window.Maximise()
	h.window.Focus()
}

// addTray keeps LowNotes within reach when its window is closed.
func (h *host) addTray(open, quit string) {
	h.tray = application.NewMenu()
	h.openEntry = h.tray.Add(open).OnClick(func(*application.Context) { h.show() })
	h.quitEntry = h.tray.Add(quit).OnClick(func(*application.Context) { h.Quit() })
	tray := h.app.SystemTray.New()
	tray.SetIcon(trayIcon).SetMenu(h.tray).OnClick(h.show)
	tray.SetTooltip("LowNotes")
}

func (h *host) SetTrayLabels(open, quit string) {
	h.openEntry.SetLabel(open)
	h.quitEntry.SetLabel(quit)
	h.tray.Update()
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

func (h *host) OpenURL(url string) error {
	if os.Getenv("APPDIR") != "" { // an AppImage
		open := exec.Command("xdg-open", url)
		open.Env = local.SystemEnvironment()
		return open.Start()
	}
	return h.app.Browser.OpenURL(url)
}

func (h *host) Quit() { h.app.Quit() }

func (h *host) Relaunch() {
	if exe, err := backend.Launcher(); err == nil {
		next := exec.Command(exe, os.Args[1:]...)
		next.Env = append(local.SystemEnvironment(), afterVariable+"="+strconv.Itoa(os.Getpid()))
		_ = next.Start()
	}
	h.app.Quit()
}

// afterVariable has the process that a relaunched LowNotes replaces. While that
// one runs, the new one would take itself for a second launch and leave.
const afterVariable = "LOWNOTES_AFTER"

func waitForPrevious() {
	pid, err := strconv.Atoi(os.Getenv(afterVariable))
	_ = os.Unsetenv(afterVariable)
	if err != nil {
		return
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return // it is gone
	}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		if _, err := process.Wait(); err != nil { // no child of this one, except on Windows
			for process.Signal(syscall.Signal(0)) == nil {
				time.Sleep(50 * time.Millisecond)
			}
		}
	}()
	select {
	case <-gone:
	case <-time.After(15 * time.Second):
	}
}

const v05Identifier = "dev.lowbloat.lownotes"

// instanceID allows one LowNotes for each settings folder.
func instanceID() string {
	hash := sha256.Sum256([]byte(backend.ConfigDir()))
	return "dev.lowbloat.lownotes.v6-" + hex.EncodeToString(hash[:8])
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
func content(bridge *Bridge) http.Handler {
	pages, files := application.AssetFileServerFS(assets), sync.OnceValue(func() http.Handler { return bridge.app.Files() })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, backend.FilesPrefix) {
			files().ServeHTTP(w, r)
			return
		}
		pages.ServeHTTP(w, r)
	})
}

// windowOptions are of a window that is maximized, and hidden until the themed page
// asks to be shown. The page draws the whole frame, except on macOS, which keeps its
// buttons over the title bar of the page.
func windowOptions(system string) application.WebviewWindowOptions {
	return application.WebviewWindowOptions{
		Name:             "main",
		Title:            "LowNotes",
		Width:            1100,
		Height:           750,
		MinWidth:         640,
		MinHeight:        480,
		Frameless:        system != "darwin",
		Mac:              application.MacWindow{TitleBar: application.MacTitleBarHidden},
		Hidden:           true,
		StartState:       application.WindowStateMaximised,
		BackgroundColour: application.NewRGB(250, 250, 250),
		URL:              "/",
	}
}

func main() {
	waitForPrevious()
	allowForeground()
	if local.ReplacesV05() && openV05(v05Identifier) {
		return // both would write the same settings and use the same identities
	}
	h, bridge := &host{}, &Bridge{}
	wailsLog := diagnostics.Setup()
	ready := make(chan struct{})
	// This ends the process when LowNotes is already open, before it touches any
	// setting or note.
	app := application.New(application.Options{
		Name:        "LowNotes",
		Description: "Local-first Markdown notes",
		Services:    []application.Service{application.NewService(bridge)},
		Assets:      application.AssetOptions{Handler: content(bridge)},
		Logger:      wailsLog,
		Windows:     application.WindowsOptions{WebviewUserDataPath: filepath.Join(local.DataDir(), "webview")},
		Mac:         application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
		// GTK gives a second launch with the same ID to the first one, whatever settings
		// it has. The desktop finds the icon by the program name (LowNotes.desktop).
		Linux: application.LinuxOptions{ApplicationID: instanceID(), ProgramName: "lownotes"},
		OnShutdown: func() {
			h.quitting.Store(true)
			bridge.app.StopMcp()
			bridge.app.StopNetwork()
			slog.Info("LowNotes ended")
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:       instanceID(),
			AdditionalData: map[string]string{"folder": local.LaunchFolder()},
			OnSecondInstanceLaunch: func(launch application.SecondInstanceData) {
				<-ready
				bridge.app.Launched(launch.Args, launch.AdditionalData["folder"])
				h.show()
			},
		},
	})
	h.app = app
	var about struct{ Version string }
	if err := json.Unmarshal(packageJSON, &about); err == nil {
		backend.Version = about.Version
	}
	slog.Info("LowNotes started", "version", backend.Version, "system", runtime.GOOS+"/"+runtime.GOARCH)
	bridge.app = backend.New(h)

	h.window = app.Window.NewWithOptions(windowOptions(runtime.GOOS))

	h.window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		if !h.quitting.Load() && bridge.app.ClosesToTray() {
			event.Cancel()
			h.window.Hide()
		}
	})
	h.addTray(bridge.app.TrayLabels())
	// A page that fails to load must not leave an invisible app.
	time.AfterFunc(5*time.Second, h.showOnce)

	bridge.app.Launched(os.Args, local.LaunchFolder())
	close(ready)

	go bridge.app.StartNetwork(p2p.BindIroh)
	go bridge.app.KeepRetention()
	go bridge.app.WatchFiles(context.Background())
	go bridge.app.StartMcp()
	go updates.RemoveLeftovers()
	if err := app.Run(); err != nil {
		slog.Error("LowNotes cannot run", "error", err)
		os.Exit(1)
	}
}
