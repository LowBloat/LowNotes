package backend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"lownotes/internal/updates"
)

func TestClosingAnUpdateEndsItsDownload(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("a program that no package owns does not update itself")
	}
	started, ended := make(chan struct{}, 1), make(chan struct{}, 1)
	var address string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest.json" {
			platform := map[string]any{"url": address + "/package", "signature": ""}
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "9.9.9", "platforms": map[string]any{
				"windows-x86_64": platform, "windows-aarch64": platform, "darwin-x86_64": platform, "darwin-aarch64": platform,
			}})
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		started <- struct{}{}
		<-r.Context().Done()
		ended <- struct{}{}
	}))
	defer server.Close()
	address = server.URL
	feed, version := updates.Feed, Version
	defer func() { updates.Feed, Version = feed, version }()
	updates.Feed, Version = address+"/latest.json", "0.5.4"

	app := &App{host: &fakeHost{}}
	run := func(command, args string) (any, error) { return updateCommands[command](app, json.RawMessage(args)) }
	if _, err := run("update_check", `{"timeout":5000}`); err != nil {
		t.Fatal(err)
	}
	if len(app.updates.open) != 1 {
		t.Fatalf("%d updates are open", len(app.updates.open))
	}
	if _, err := run("update_install", `{"id":1}`); err == nil {
		t.Error("installs what was not downloaded")
	}
	result := make(chan error, 1)
	go func() { _, err := run("update_download", `{"id":1}`); result <- err }()
	<-started
	if _, err := run("update_close", `{"id":1}`); err != nil {
		t.Fatal(err)
	}
	for _, done := range []func() bool{
		func() bool {
			select {
			case err := <-result:
				return err != nil
			case <-time.After(5 * time.Second):
				return false
			}
		},
		func() bool {
			select {
			case <-ended:
				return true
			case <-time.After(5 * time.Second):
				return false
			}
		},
	} {
		if !done() {
			t.Fatal("the download goes on")
		}
	}
	if _, err := run("update_download", `{"id":1}`); err == nil || len(app.updates.open) != 0 {
		t.Error("the update is still open")
	}
}
