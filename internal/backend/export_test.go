package backend

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func choose(t *testing.T, a *App, name, format string) string {
	t.Helper()
	token, err := a.chooseExport(name, format)
	must0(t, err)
	return token.(string)
}

func TestExportsGoOnlyWhereTheUserChose(t *testing.T) {
	a, host, _ := onlineApp(t)
	if token, err := a.chooseExport("n.md", "pdf"); token != nil || err != nil {
		t.Fatalf("a cancelled dialog gave %v, %v", token, err)
	}
	host.saveIn = t.TempDir()
	if _, err := a.chooseExport("n.md", "exe"); err == nil {
		t.Fatal("another format was accepted")
	}
	send := func(token, body string) *httptest.ResponseRecorder {
		return ask(a, "POST", ExportPath+"?token="+url.QueryEscape(token), []byte(body))
	}
	refused := func(what, token, body string) {
		t.Helper()
		if w := send(token, body); w.Code != http.StatusBadRequest || w.Body.String() != "export.invalidFile" {
			t.Errorf("%s: %d %s", what, w.Code, w.Body)
		}
	}
	saved := filepath.Join(host.saveIn, "Olá.pdf")
	token := choose(t, a, "folder/Olá.md", "pdf")
	refused("an unknown token", "nothing", "%PDF-1.7")
	if w := send(token, "%PDF-1.7 body"); w.Code != http.StatusOK {
		t.Fatalf("saving: %d %s", w.Code, w.Body)
	}
	if data, _ := os.ReadFile(saved); string(data) != "%PDF-1.7 body" {
		t.Fatalf("saved %q", data)
	}
	refused("the same token again", token, "%PDF-1.7 again")
	refused("another type of file", choose(t, a, "w.md", "docx"), "%PDF-1.7")
	refused("a document too large", choose(t, a, "w.md", "pdf"), "%PDF-"+strings.Repeat("x", maxExportBytes))
	now := time.Now()
	old := a.exports.add(filepath.Join(host.saveIn, "old.pdf"), exportFormats["pdf"], now.Add(-exportTokenLife))
	refused("an old token", old, "%PDF-1.7")
	if files, _ := os.ReadDir(host.saveIn); len(files) != 1 {
		t.Fatalf("refused documents were saved: %v", files)
	}
}

func TestANameWithoutExtensionReplacesNothing(t *testing.T) {
	folder := t.TempDir()
	at := func(name string) string { return filepath.Join(folder, name) }
	must0(t, os.WriteFile(at("a.pdf"), []byte("mine"), 0o644))
	for typed, want := range map[string]string{
		at("a"): at("a (2).pdf"), at("b"): at("b.pdf"), at("a.pdf"): at("a.pdf"), at("a.PDF"): at("a.PDF"), at("v1.2"): at("v1.2.pdf"),
	} {
		if got := withExtension(typed, "pdf"); got != want {
			t.Errorf("%s became %s, want %s", typed, got, want)
		}
	}
	for name, want := range map[string]string{
		"../../etc/passwd.md": "passwd.pdf", `..\..\win\notes.md`: "notes.pdf", "a*b?c.md": "a-b-c.pdf", "": "document.pdf", "v1.2.md": "v1.2.pdf",
	} {
		if got := exportName(name, "pdf"); got != want {
			t.Errorf("%q suggests %q, want %q", name, got, want)
		}
	}
}

func TestExportsFindThePicturesOfANote(t *testing.T) {
	a, _, _ := onlineApp(t)
	root := must(a.activeRoot())
	data := asPNG(t, picture(20, 10))
	must0(t, os.MkdirAll(filepath.Join(root, "assets"), 0o755))
	must0(t, os.MkdirAll(filepath.Join(root, "notes"), 0o755))
	must0(t, os.WriteFile(filepath.Join(root, "assets", "my picture.png"), data, 0o644))
	must0(t, os.WriteFile(filepath.Join(root, "assets", "d.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644))
	must0(t, os.WriteFile(filepath.Join(root, "notes", "n.md"), []byte("secret text"), 0o644))
	outside := filepath.Join(filepath.Dir(root), "outside.png")
	must0(t, os.WriteFile(outside, data, 0o644))
	load := func(source string) *httptest.ResponseRecorder {
		return ask(a, "POST", ExportPath+"/image?"+url.Values{"notePath": {"notes/n.md"}, "src": {source}}.Encode(), nil)
	}
	for _, source := range []string{"../assets/my%20picture.png", "/assets/my picture.png", `..\assets\my%20picture.png?x#y`} {
		if w := load(source); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), data) || w.Header().Get("X-Image-Type") != "image/png" {
			t.Errorf("%s: %d %.60s", source, w.Code, w.Body)
		}
	}
	if w := load("../assets/d.svg"); w.Header().Get("X-Image-Type") != "image/svg+xml" {
		t.Errorf("svg: %d %.60s", w.Code, w.Body)
	}
	link, ok := paste(a, data)
	if !ok {
		t.Fatal(link)
	}
	if w := load(link); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), show(a, link).Body.Bytes()) {
		t.Errorf("a pasted picture: %d %.60s", w.Code, w.Body)
	}
	sources := []string{
		"n.md", "missing.png", "../../outside.png", "%2e%2e/%2e%2e/outside.png", outside, "file:///" + filepath.ToSlash(outside),
		"../assets", "%zz", "", "http://example.org/a.png", "https://127.0.0.1:1/a.png", "https://[::1]:1/a.png", "https://localhost:1/a.png",
		"lownotes-image:../../settings.json",
	}
	if os.Symlink(outside, filepath.Join(root, "notes", "link.png")) == nil {
		sources = append(sources, "link.png")
	}
	for _, source := range sources {
		if w := load(source); w.Code != http.StatusBadRequest || w.Body.String() != "export.imageFailed" {
			t.Errorf("%s: %d %.60s", source, w.Code, w.Body)
		}
	}
	if w := ask(a, "GET", ExportPath+"/image?src=n.md", nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("a GET: %d", w.Code)
	}
}

func TestOnlyPublicAddressesAreAsked(t *testing.T) {
	for address, public := range map[string]bool{
		"93.184.216.34": true, "2606:4700::1111": true, "::ffff:93.184.216.34": true,
		"127.0.0.1": false, "10.0.0.5": false, "172.20.0.1": false, "192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false,
		"0.0.0.0": false, "224.0.0.1": false, "255.255.255.255": false, "::": false, "::1": false, "fd00::1": false, "fe80::1%eth0": false,
		"::ffff:127.0.0.1": false, "64:ff9b::7f00:1": false, "2002:7f00:1::": false,
	} {
		if isPublic(netip.MustParseAddr(address)) != public {
			t.Errorf("%s: want public = %v", address, public)
		}
	}
	asked := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked++ }))
	defer server.Close()
	if _, err := downloadImage(context.Background(), server.URL, publicOnly); err == nil || !strings.Contains(err.Error(), "not a public address") || asked != 0 {
		t.Errorf("a local server: %v, asked %d times", err, asked)
	}
	for _, refused := range []string{"http://example.org/a", "https://user:pass@example.org/a", "https:///a"} {
		if address, err := url.Parse(refused); err == nil && allowedImageURL(address) {
			t.Errorf("%s is allowed", refused)
		}
	}
}
