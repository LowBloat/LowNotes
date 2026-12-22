package updates

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

var (
	releaseTargets = []string{"windows-x86_64", "linux-x86_64-appimage", "linux-x86_64-deb", "linux-x86_64-rpm"}
	macosTargets   = []string{"darwin-aarch64", "darwin-x86_64"}
)

// checkRelease reads the files of a release as an installed LowNotes will: every
// package of latest.json must be there and be signed as that version.
func checkRelease(folder string, targets []string) error {
	data, err := os.ReadFile(filepath.Join(folder, "latest.json"))
	if err != nil {
		return err
	}
	var latest manifest
	if err := json.Unmarshal(data, &latest); err != nil {
		return err
	}
	if !validVersion(latest.Version) {
		return fmt.Errorf("version %q", latest.Version)
	}
	for _, target := range targets {
		platform, ok := latest.Platforms[target]
		if !ok {
			err = errors.Join(err, fmt.Errorf("%s: missing", target))
			continue
		}
		if !strings.HasPrefix(platform.URL, releases+"v"+latest.Version+"/") {
			err = errors.Join(err, fmt.Errorf("%s: address %s", target, platform.URL))
		}
		file, problem := os.ReadFile(filepath.Join(folder, path.Base(platform.URL)))
		if problem == nil {
			release := Release{Version: latest.Version, signature: platform.Signature}
			problem = release.verify(file)
		}
		if problem != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", target, problem))
		}
	}
	return err
}

// TestFilesOfARelease is for the release workflow, before it publishes. The files
// of macOS come later than the others.
func TestFilesOfARelease(t *testing.T) {
	folder := os.Getenv("LOWNOTES_RELEASE_FOLDER")
	if folder == "" {
		t.Skip("set LOWNOTES_RELEASE_FOLDER")
	}
	targets := releaseTargets
	if os.Getenv("LOWNOTES_RELEASE_WITHOUT_MACOS") == "" {
		targets = append(macosTargets, targets...)
	}
	if err := checkRelease(folder, targets); err != nil {
		t.Fatal(err)
	}
}

func TestAReleaseThatNobodyCouldInstallIsNotPublished(t *testing.T) {
	s, folder := newSigner(t), t.TempDir()
	platforms := map[string]any{}
	for target, name := range map[string]string{
		"windows-x86_64": "setup.exe", "darwin-aarch64": "app.tar.gz", "darwin-x86_64": "app.tar.gz",
		"linux-x86_64-appimage": "AppImage", "linux-x86_64-deb": "deb", "linux-x86_64-rpm": "rpm",
	} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		platforms[target] = map[string]any{"url": releases + "v6.0.0/" + name, "signature": s.sign([]byte(name), "timestamp:1\tfile:"+name+"\tversion:6.0.0")}
	}
	check := func() error {
		data, _ := json.Marshal(map[string]any{"version": "6.0.0", "platforms": platforms})
		if err := os.WriteFile(filepath.Join(folder, "latest.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		return checkRelease(folder, append(macosTargets, releaseTargets...))
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	good := platforms["linux-x86_64-deb"]
	for name, bad := range map[string]any{
		"no version in the signature": map[string]any{"url": releases + "v6.0.0/deb", "signature": s.sign([]byte("deb"), "timestamp:1\tfile:deb")},
		"signature of another file":   map[string]any{"url": releases + "v6.0.0/deb", "signature": s.sign([]byte("rpm"), "timestamp:1\tversion:6.0.0")},
		"another release":             map[string]any{"url": releases + "v5.0.0/deb", "signature": s.sign([]byte("deb"), "timestamp:1\tversion:6.0.0")},
	} {
		platforms["linux-x86_64-deb"] = bad
		if err := check(); err == nil || !strings.Contains(err.Error(), "linux-x86_64-deb") {
			t.Errorf("%s: %v", name, err)
		}
	}
	delete(platforms, "linux-x86_64-deb")
	if check() == nil {
		t.Error("a missing package passed")
	}
	platforms["linux-x86_64-deb"] = good
	if err := os.Remove(filepath.Join(folder, "rpm")); err != nil {
		t.Fatal(err)
	}
	if check() == nil {
		t.Error("a missing file passed")
	}
}
