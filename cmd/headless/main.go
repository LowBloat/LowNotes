// Headless backend for P2P tests against another LowNotes: the same commands,
// credential store and network as the app, without a window.
//
// Reads one command per line ("name {json args}") and prints one JSON object
// per line for each result and event. LOWNOTES_CONFIG_DIR is required, so a
// test never opens the settings in daily use.
package main

import (
	"bufio"
	"encoding/json"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"

	"lownotes/internal/backend"
	"lownotes/internal/p2p"
)

type host struct{ mu sync.Mutex }

func (h *host) print(v any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	_ = json.NewEncoder(os.Stdout).Encode(v)
}
func (h *host) Emit(name string, data any)                      { h.print(map[string]any{"event": name, "data": data}) }
func (h *host) WindowPainted(string)                            {}
func (h *host) PickFolder(string) (string, error)               { return "", nil }
func (h *host) PickSave(string, string, string) (string, error) { return "", nil }
func (h *host) OpenURL(string) error                            { return nil }
func (h *host) SetTrayLabels(_, _ string)                       {}
func (h *host) SetMenuBar([]backend.MenuEntry)                  {}
func (h *host) ShowWindow()                                     { h.print(map[string]any{"event": "window:show"}) }
func (h *host) Quit()                                           {}
func (h *host) Relaunch()                                       {}

func main() {
	if os.Getenv("LOWNOTES_CONFIG_DIR") == "" {
		log.Fatal("set LOWNOTES_CONFIG_DIR to a test folder")
	}
	if os.Getenv("LOWNOTES_DEBUG") != "" {
		slog.SetLogLoggerLevel(slog.LevelDebug)
	}
	h := &host{}
	app := backend.New(h)
	app.StartNetwork(p2p.BindIroh)
	defer app.StopNetwork()
	go app.KeepRetention()
	app.StartMcp()
	defer app.StopMcp()
	if listener, err := net.Listen("tcp", "127.0.0.1:0"); err == nil { // the window serves these itself
		h.Emit("images", "http://"+listener.Addr().String()+backend.ImagesPath)
		go func() { _ = http.Serve(listener, app.Files()) }()
	}
	lines := bufio.NewScanner(os.Stdin)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		name, args, _ := strings.Cut(strings.TrimSpace(lines.Text()), " ")
		if name == "" {
			continue
		}
		result, err := app.Invoke(name, json.RawMessage(args))
		line := map[string]any{"command": name, "result": result}
		if err != nil {
			line["error"] = err.Error()
		}
		h.print(line)
	}
}
