// Package updates finds new versions of LowNotes, and downloads and installs
// them. Port of updates.rs and of the parts of tauri-plugin-updater that v0.5
// uses: the same latest.json, the same signatures, the same key.
package updates

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"

	"github.com/jedisct1/go-minisign"
	"golang.org/x/mod/semver"

	"lownotes/internal/local"
)

// Set by the linker (-X lownotes/internal/updates.Feed=...).
var (
	// Feed is another address of latest.json, for tests.
	Feed string
	// Key is the minisign public key of the project, as in tauri.conf.json.
	Key = "dW50cnVzdGVkIGNvbW1lbnQ6IG1pbmlzaWduIHB1YmxpYyBrZXk6IDMyNzNGMzkzRTk3M0JEMgpSV1RTTzVjK09UOG5BeThpcHZvZmF3UVltRDJmR0t2WjNrazdsUEt1blJrNWJPY2FwNUNUMmJYcgo="
	// Package is the format this program was built for: deb, rpm or appimage.
	Package string
)

const (
	releases    = "https://github.com/LowBloat/LowNotes/releases/download/"
	maxManifest = 4 << 20
	maxPackage  = 1 << 30
)

// feed is empty in a build that is not to be published: it looks for nothing, or
// it would replace itself by a published one.
func feed() string {
	if Feed == "" && local.Published != "" {
		return "https://github.com/LowBloat/LowNotes/releases/latest/download/latest.json"
	}
	return Feed
}

type manifest struct {
	Version   string `json:"version"`
	Notes     string `json:"notes"`
	Platforms map[string]struct {
		Signature string `json:"signature"`
		URL       string `json:"url"`
	} `json:"platforms"`
	Downloads map[string]string `json:"downloads"`
}

// Release is a newer version that this installation can install.
type Release struct {
	Version, Notes, url, signature string
}

// Notice is a newer version that the user has to install.
type Notice struct {
	Version     string  `json:"version"`
	Body        string  `json:"body"`
	DownloadURL *string `json:"download_url"`
}

// arch is the name that Rust gives it, which latest.json uses.
func arch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	}
	return runtime.GOARCH
}

func get(ctx context.Context, address, accept string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", accept)
	request.Header.Set("User-Agent", "LowNotes")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("%s answered %s", request.URL.Host, response.Status)
	}
	return response, nil
}

// newer reads latest.json, and returns nil when it has no newer version.
func newer(ctx context.Context, current string) (*manifest, error) {
	address := feed()
	if address == "" {
		return nil, nil
	}
	response, err := get(ctx, address, "application/json")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	var found manifest
	if err := json.NewDecoder(io.LimitReader(response.Body, maxManifest)).Decode(&found); err != nil {
		return nil, fmt.Errorf("latest.json: %w", err)
	}
	found.Version = strings.TrimPrefix(found.Version, "v")
	if !validVersion(found.Version) || !validVersion(current) {
		return nil, fmt.Errorf("latest.json: %q is not newer nor older than %q", found.Version, current)
	}
	if semver.Compare("v"+found.Version, "v"+current) <= 0 {
		return nil, nil
	}
	return &found, nil
}

// validVersion wants all three numbers; semver takes v1 for v1.0.0.
func validVersion(version string) bool {
	core, _, _ := strings.Cut(version, "-")
	core, _, _ = strings.Cut(core, "+")
	return semver.IsValid("v"+version) && strings.Count(core, ".") == 2
}

// Check looks for a version that this installation can install by itself.
func Check(ctx context.Context, current string, policy Policy) (*Release, error) {
	found, err := newer(ctx, current)
	if found == nil || err != nil {
		return nil, err
	}
	target := runtime.GOOS + "-" + arch()
	if policy.Target != nil {
		target = *policy.Target
	}
	platform, ok := found.Platforms[target]
	if !ok {
		return nil, fmt.Errorf("version %s has nothing for %s", found.Version, target)
	}
	// The signature protects the package; this keeps the download private too.
	from, feedErr := url.Parse(feed())
	address, err := url.Parse(platform.URL)
	if err := errors.Join(feedErr, err); err != nil {
		return nil, err
	}
	if address.Scheme != "https" && address.Scheme != from.Scheme {
		return nil, fmt.Errorf("version %s is not at a secure address", found.Version)
	}
	return &Release{Version: found.Version, Notes: found.Notes, url: platform.URL, signature: platform.Signature}, nil
}

// Look looks for a version for the user to install.
func Look(ctx context.Context, current string, policy Policy) (*Notice, error) {
	found, err := newer(ctx, current)
	if found == nil || err != nil {
		return nil, err
	}
	notice := &Notice{Version: found.Version, Body: found.Notes}
	if format := policy.Channel.format(); format != "" {
		address := found.Downloads["linux-"+arch()+"-"+format]
		if strings.HasPrefix(address, releases+"v"+found.Version+"/") {
			notice.DownloadURL = &address
		}
	}
	return notice, nil
}

// Download returns the package once its signature is verified. progress is told
// what arrived; the total is 0 when it is not known.
func (r *Release) Download(ctx context.Context, progress func(received, total int64)) ([]byte, error) {
	response, err := get(ctx, r.url, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	total := max(0, response.ContentLength)
	if total > maxPackage {
		return nil, errors.New("the update is too large")
	}
	var data bytes.Buffer
	data.Grow(int(total))
	progress(0, total)
	for {
		n, err := io.CopyN(&data, response.Body, 256<<10)
		if n > 0 {
			progress(int64(data.Len()), total)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if data.Len() > maxPackage {
			return nil, errors.New("the update is too large")
		}
	}
	return data.Bytes(), r.verify(data.Bytes())
}

// verify checks that the project signed this package as this version. Without the
// version, a changed latest.json could offer an old release as a new one.
func (r *Release) verify(data []byte) error {
	encodedKey, keyErr := base64.StdEncoding.DecodeString(Key)
	encoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(r.signature))
	if err := errors.Join(keyErr, err); err != nil {
		return fmt.Errorf("the signature cannot be read: %w", err)
	}
	key, err := minisign.DecodePublicKey(string(encodedKey))
	if err != nil {
		return err
	}
	signature, err := minisign.DecodeSignature(string(encoded))
	if err != nil {
		return err
	}
	if ok, err := key.Verify(data, signature); !ok || err != nil {
		return errors.Join(errors.New("the update is not signed by LowNotes"), err)
	}
	for field := range strings.SplitSeq(strings.TrimPrefix(signature.TrustedComment, "trusted comment: "), "\t") {
		if version, ok := strings.CutPrefix(field, "version:"); ok {
			if strings.TrimPrefix(version, "v") == r.Version {
				return nil
			}
			return fmt.Errorf("the update is signed as version %s, not %s", version, r.Version)
		}
	}
	return errors.New("the signature of the update names no version")
}

// Install replaces LowNotes with a package that Download returned. On Windows the
// installer goes on when LowNotes has ended, and opens the new version: the caller
// has to quit when leave is true. Elsewhere it has to start the new one.
func (r *Release) Install(data []byte) (leave bool, err error) {
	if err := r.verify(data); err != nil {
		return false, err
	}
	return install(r.Version, data)
}
