package updates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/blake2b"
)

// signer signs as "tauri signer sign" does.
type signer struct {
	key ed25519.PrivateKey
	id  string
}

func newSigner(t *testing.T) signer {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := signer{private, "\x01\x02\x03\x04\x05\x06\x07\x08"}
	previous := Key
	t.Cleanup(func() { Key = previous })
	Key = encode("untrusted comment: minisign public key: 1\n" + encode("Ed"+s.id+string(public)) + "\n")
	return s
}

func encode(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }

func (s signer) sign(data []byte, comment string) string {
	hash := blake2b.Sum512(data)
	signature := string(ed25519.Sign(s.key, hash[:]))
	all := string(ed25519.Sign(s.key, []byte(signature+comment)))
	return encode("untrusted comment: signature from tauri secret key\n" + encode("ED"+s.id+signature) + "\ntrusted comment: " + comment + "\n" + encode(all) + "\n")
}

// serve publishes a latest.json and a package.
func serve(t *testing.T, latest map[string]any, data []byte) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			_ = json.NewEncoder(w).Encode(latest)
		case "/package":
			_, _ = w.Write(data)
		case "/short":
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write(data[:10])
		case "/slow":
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	previous := Feed
	t.Cleanup(func() { Feed = previous; server.CloseClientConnections(); server.Close() })
	Feed = server.URL + "/latest.json"
	return server.URL
}

func here() string { return runtime.GOOS + "-" + arch() }

func TestAnUpdateIsVerifiedBeforeItIsKept(t *testing.T) {
	s, data := newSigner(t), bytes.Repeat([]byte("package"), 200_000)
	latest := map[string]any{"version": "0.6.0", "notes": "Notes"}
	server := serve(t, latest, data)
	offer := func(path, signature string) {
		latest["platforms"] = map[string]any{here(): map[string]any{"signature": signature, "url": server + path}}
	}
	download := func() ([]byte, error) {
		t.Helper()
		release, err := Check(t.Context(), "0.5.4", newPolicy(Internal, false))
		if err != nil || release == nil || release.Version != "0.6.0" || release.Notes != "Notes" {
			t.Fatalf("%+v %v", release, err)
		}
		var last, size int64
		got, err := release.Download(t.Context(), func(received, total int64) {
			if received < last {
				t.Error("the progress goes back")
			}
			last, size = received, total
		})
		if err == nil && (last != int64(len(data)) || size != last && size != 0) {
			t.Errorf("%d of %d", last, size)
		}
		if err == nil {
			if _, err := release.Install(append([]byte("x"), got...)); err == nil {
				t.Error("installs something else")
			}
		}
		return got, err
	}
	good := s.sign(data, "timestamp:1\tfile:LowNotes-setup.exe\tversion:0.6.0")
	offer("/package", good)
	if got, err := download(); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
	other := signer{ed25519.NewKeyFromSeed(make([]byte, 32)), s.id}
	for name, wrong := range map[string][2]string{
		"another package":            {"/package", s.sign([]byte("old"), "timestamp:1\tversion:0.6.0")},
		"another key":                {"/package", other.sign(data, "timestamp:1\tversion:0.6.0")},
		"an old release":             {"/package", s.sign(data, "timestamp:1\tversion:0.5.0")},
		"no version":                 {"/package", s.sign(data, "timestamp:1\tfile:x")},
		"no signature":               {"/package", ""},
		"a signature that is no one": {"/package", encode("a\nb\nc\nd")},
		"not base64":                 {"/package", "%"},
		"a download cut short":       {"/short", good},
		"a missing package":          {"/none", good},
	} {
		offer(wrong[0], wrong[1])
		if _, err := download(); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	// The comment is signed too: an old release cannot be given another version.
	raw, _ := base64.StdEncoding.DecodeString(s.sign(data, "timestamp:1\tversion:0.5.0"))
	offer("/package", encode(strings.Replace(string(raw), "0.5.0", "0.6.0", 1)))
	if _, err := download(); err == nil {
		t.Error("a changed comment is accepted")
	}

	offer("/slow", good)
	release, err := Check(t.Context(), "0.5.4", newPolicy(Internal, false))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := release.Download(ctx, func(int64, int64) {}); err == nil {
		t.Error("it waits forever")
	}
}

func TestOnlyNewerVersionsForThisSystemAreOffered(t *testing.T) {
	latest := map[string]any{"platforms": map[string]any{}}
	server := serve(t, latest, nil)
	policy := newPolicy(Internal, false)
	for _, version := range []string{"0.5.3", "0.5.4", "v0.5.4", "0.5.4-beta.1", "0.5.4+2"} {
		latest["version"] = version
		if release, err := Check(t.Context(), "0.5.4", policy); release != nil || err != nil { // not even an error for the missing package
			t.Errorf("%s: %+v %v", version, release, err)
		}
	}
	for _, version := range []string{"", "1", "0.6", "new", "0.6.0.1"} {
		latest["version"] = version
		if release, err := Check(t.Context(), "0.5.4", policy); release != nil || err == nil {
			t.Errorf("%q: %+v", version, release)
		}
	}
	latest["version"] = "0.10.0"
	if release, err := Check(t.Context(), "0.9.1", policy); release != nil || err == nil {
		t.Errorf("%+v without a package", release)
	}
	latest["platforms"] = map[string]any{
		here():                          map[string]any{"url": server + "/package"},
		"linux-" + arch() + "-deb":      map[string]any{"url": "https://example.org/deb"},
		"linux-" + arch() + "-appimage": map[string]any{"url": "ftp://example.org/appimage"},
	}
	if release, err := Check(t.Context(), "0.9.1", newPolicy(Deb, true)); err != nil || release.url != "https://example.org/deb" {
		t.Errorf("%+v %v", release, err)
	}
	if release, err := Check(t.Context(), "0.9.1", newPolicy(AppImage, true)); err == nil {
		t.Errorf("%+v", release)
	}

	Feed = server + "/none"
	if _, err := Check(t.Context(), "0.9.1", policy); err == nil {
		t.Error("no error without latest.json")
	}
	Feed = "" // a build that is not published
	if release, err := Check(t.Context(), "0.9.1", policy); release != nil || err != nil {
		t.Errorf("%+v %v", release, err)
	}
}

func TestDownloadLinksAreOfTheSameFormat(t *testing.T) {
	downloads := map[string]any{}
	latest := map[string]any{"version": "0.6.0", "notes": "Notes", "downloads": downloads}
	serve(t, latest, nil)
	for _, channel := range []Channel{Arch, Deb, Rpm, Portable, AppImage, Flatpak, Snap, LinuxPackage} {
		for _, address := range []string{releases + "v0.6.0/" + string(channel), "https://example.org/x", releases + "v0.5.0/x", ""} {
			downloads["linux-"+arch()+"-"+string(channel)] = address
			notice, err := Look(t.Context(), "0.5.4", newPolicy(channel, false))
			if err != nil || notice.Version != "0.6.0" || notice.Body != "Notes" {
				t.Fatalf("%+v %v", notice, err)
			}
			valid := strings.HasPrefix(address, releases+"v0.6.0/") && channel.format() != ""
			if (notice.DownloadURL != nil) != valid || valid && *notice.DownloadURL != address {
				t.Errorf("%s: %q gives %v", channel, address, notice.DownloadURL)
			}
		}
	}
}

func TestWhoInstallsUpdates(t *testing.T) {
	for _, test := range []struct {
		found       linuxInstallation
		channel     Channel
		installable bool
	}{
		{linuxInstallation{}, Portable, false},
		{linuxInstallation{systemPath: true}, LinuxPackage, false},
		{linuxInstallation{appImage: true}, AppImage, false},
		{linuxInstallation{built: "deb"}, Deb, false}, // copied out of the package
		{linuxInstallation{built: "deb", owner: Deb}, Deb, true},
		{linuxInstallation{built: "rpm", owner: Rpm, systemPath: true}, Rpm, true},
		{linuxInstallation{built: "rpm", owner: Deb}, Deb, false},
		{linuxInstallation{owner: Rpm}, Rpm, false},
		{linuxInstallation{built: "appimage", appImage: true, owner: Arch}, Arch, false},
		{linuxInstallation{flatpak: true, owner: Deb, built: "deb"}, Flatpak, false},
		{linuxInstallation{snap: true, built: "deb"}, Snap, false},
	} {
		if channel := test.found.channel(); channel != test.channel {
			t.Errorf("%+v is %s", test.found, channel)
		}
		if test.channel != Flatpak && test.found.ownPackage() != test.installable {
			t.Errorf("%+v: %v", test.found, !test.installable)
		}
	}
	for _, channel := range []Channel{Deb, Rpm, AppImage} {
		if policy := newPolicy(channel, true); !policy.CanInstall || *policy.Target != "linux-"+arch()+"-"+string(channel) {
			t.Errorf("%+v", policy)
		}
		if policy := newPolicy(channel, false); policy.CanInstall || policy.Target != nil {
			t.Errorf("%+v", policy)
		}
	}
	for _, channel := range []Channel{Arch, Flatpak, Snap, Portable, LinuxPackage} {
		if policy := newPolicy(channel, true); policy.CanInstall || policy.Target != nil {
			t.Errorf("%+v", policy)
		}
	}
	if policy := newPolicy(Internal, false); !policy.CanInstall || policy.Target != nil {
		t.Errorf("%+v", policy)
	}
}

func files(t *testing.T, folder string) string {
	t.Helper()
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return strings.Join(names, " ")
}

func TestAnAppImageIsReplacedWhole(t *testing.T) {
	folder := t.TempDir()
	image := filepath.Join(folder, "LowNotes.AppImage")
	if err := os.WriteFile(image, []byte("\x7fELF old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if replaceFile(image, []byte("<html>")) == nil {
		t.Error("anything is an AppImage")
	}
	if err := replaceFile(image, []byte("\x7fELF new")); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(image)
	if data, _ := os.ReadFile(image); string(data) != "\x7fELF new" || files(t, folder) != "LowNotes.AppImage" || runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
		t.Errorf("%q, %v in %s", data, info.Mode(), files(t, folder))
	}
}

func bundle(t *testing.T, entries ...string) []byte {
	t.Helper()
	var out bytes.Buffer
	compressed := gzip.NewWriter(&out)
	archive := tar.NewWriter(compressed)
	for _, name := range entries {
		header := &tar.Header{Name: name, Mode: 0o755, Typeflag: tar.TypeReg, Size: 3}
		if strings.HasSuffix(name, "/") {
			header.Typeflag, header.Size = tar.TypeDir, 0
		}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Size > 0 {
			_, _ = archive.Write([]byte("new"))
		}
	}
	_ = archive.Close()
	_ = compressed.Close()
	return out.Bytes()
}

func TestAnApplicationIsReplacedOrStays(t *testing.T) {
	folder := t.TempDir()
	app := filepath.Join(folder, "LowNotes.app")
	program := filepath.Join(app, "Contents", "MacOS", "lownotes")
	if err := os.MkdirAll(filepath.Dir(program), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if found, err := bundleOf(program); err != nil || found != app {
		t.Fatalf("%s %v", found, err)
	}
	if _, err := bundleOf(filepath.Join(folder, "bin", "lownotes")); err == nil {
		t.Error("anything is an application folder")
	}
	for name, data := range map[string][]byte{
		"not an archive":     []byte("x"),
		"another thing":      bundle(t, "LowNotes.app/readme"),
		"a file outside":     bundle(t, "LowNotes.app/Contents/MacOS/lownotes", "LowNotes.app/../../escaped"),
		"an archive cut off": bundle(t, "LowNotes.app/Contents/MacOS/lownotes")[:60],
	} {
		if err := replaceBundle(app, data); err == nil && name != "a file outside" {
			t.Errorf("%s is installed", name)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(folder), "escaped")); err == nil {
			t.Errorf("%s was written", name)
		}
		if got := files(t, folder); got != "LowNotes.app" {
			t.Errorf("%s leaves %s", name, got)
		}
	}
	if err := os.WriteFile(filepath.Join(app, "Contents", "gone"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := replaceBundle(app, bundle(t, "LowNotes.app/", "LowNotes.app/Contents/", "LowNotes.app/Contents/MacOS/lownotes", "LowNotes.app/Contents/Info.plist")); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(program); string(data) != "new" || files(t, filepath.Join(app, "Contents")) != "Info.plist MacOS" || files(t, folder) != "LowNotes.app" {
		t.Errorf("%q in %s", data, files(t, folder))
	}
}
