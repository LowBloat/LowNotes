package backend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// The page makes the document and this saves it where the user chose. The page
// gets a token that works once instead of the path, so it cannot write anywhere
// else.

const (
	maxExportBytes      = 32 << 20
	maxExportImageBytes = 20 << 20
	exportTokenLife     = 15 * time.Minute

	// ExportPath is where the page sends documents and asks for their pictures.
	ExportPath = "/lownotes-export"
)

var (
	errExportFile  = cmdError("export.invalidFile")
	errExportImage = cmdError("export.imageFailed")
)

type exportFormat struct{ extension, label, magic string }

var exportFormats = map[string]exportFormat{
	"pdf":  {"pdf", "PDF", "%PDF-"},
	"docx": {"docx", "Word", "PK\x03\x04"},
}

type exportTarget struct {
	path    string
	format  exportFormat
	created time.Time
}

// exportTargets are the places chosen and not written to yet, by token.
type exportTargets struct {
	mu   sync.Mutex
	list map[string]exportTarget
}

func (t *exportTargets) add(path string, format exportFormat, now time.Time) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.list == nil {
		t.list = map[string]exportTarget{}
	}
	for token, target := range t.list {
		if now.Sub(target.created) >= exportTokenLife {
			delete(t.list, token)
		}
	}
	token := randomID()
	t.list[token] = exportTarget{withExtension(path, format.extension), format, now}
	return token
}

// write uses up the token, even when the document cannot be written.
func (t *exportTargets) write(token string, data []byte, now time.Time) error {
	t.mu.Lock()
	target, ok := t.list[token]
	delete(t.list, token)
	t.mu.Unlock()
	if !ok || now.Sub(target.created) >= exportTokenLife || len(data) > maxExportBytes || !startsWith(target.format.magic)(data) {
		return errExportFile
	}
	err := os.WriteFile(target.path, data, 0o644)
	var at *fs.PathError
	if errors.As(err, &at) {
		return at.Err // the user knows the path
	}
	return err
}

// withExtension completes a name typed without one. The dialog asked nothing
// about that file, so it must not replace one that exists.
func withExtension(path, extension string) string {
	if strings.EqualFold(filepath.Ext(path), "."+extension) {
		return path
	}
	complete := path + "." + extension
	for number := 2; exists(complete); number++ {
		complete = fmt.Sprintf("%s (%d).%s", path, number, extension)
	}
	return complete
}

// exportName suggests a file name for a note. The user can change it.
func exportName(name, extension string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	if stem := strings.TrimSuffix(name, filepath.Ext(name)); stem != "" {
		name = stem
	}
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`<>:"|?*`, r) {
			return '-'
		}
		return r
	}, name))
	if name == "" {
		name = "document"
	}
	return name + "." + extension
}

func (a *App) chooseExport(name, format string) (any, error) {
	f, ok := exportFormats[format]
	if !ok {
		return nil, errExportFile
	}
	path, err := a.host.PickSave(exportName(name, f.extension), f.label, f.extension)
	if err != nil || path == "" {
		return nil, err
	}
	return a.exports.add(path, f, time.Now()), nil
}

func (a *App) serveExports(routes *http.ServeMux) {
	routes.HandleFunc("POST "+ExportPath, func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxExportBytes))
		if err != nil {
			data = nil // refused below, and the token is used up
		}
		reply(w, "", a.exports.write(r.URL.Query().Get("token"), data, time.Now()))
	})
	// Not a GET: nothing in a note may open one of these as a page.
	routes.HandleFunc("POST "+ExportPath+"/image", func(w http.ResponseWriter, r *http.Request) {
		vault, err := a.active()
		if err != nil {
			reply(w, "", err)
			return
		}
		data, err := vault.exportImage(r.Context(), r.URL.Query().Get("notePath"), r.URL.Query().Get("src"))
		mime := imageType(data)
		if err != nil || mime == "" || len(data) > maxExportImageBytes {
			reply(w, "", errExportImage)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Image-Type", mime)
		_, _ = w.Write(data)
	})
}

// exportImage finds a picture of a note: a pasted one, a file of the vault or
// one on the web.
func (v *openVault) exportImage(ctx context.Context, note, source string) ([]byte, error) {
	if name, ok := strings.CutPrefix(source, imageLink); ok {
		return v.images.load(name)
	}
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		return downloadImage(ctx, source, publicOnly)
	}
	path, err := noteImagePath(v.files.root, note, source)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, maxExportImageBytes+1))
}

// noteImagePath follows a relative address in a note to a file that is really
// inside the vault.
func noteImagePath(root, note, source string) (string, error) {
	if i := strings.IndexAny(source, "?#"); i >= 0 {
		source = source[:i]
	}
	source, err := url.PathUnescape(source)
	if err != nil || !utf8.ValidString(source) || strings.ContainsAny(source+note, ":\x00") {
		return "", errExportImage
	}
	source, note = strings.ReplaceAll(source, `\`, "/"), strings.ReplaceAll(note, `\`, "/")
	folder, _ := splitPath(note)
	if strings.HasPrefix(source, "/") {
		folder = ""
	}
	var parts []string
	for part := range strings.SplitSeq(folder+"/"+source, "/") {
		switch part {
		case "", ".":
		case "..":
			if len(parts) == 0 {
				return "", errExportImage
			}
			parts = parts[:len(parts)-1]
		default:
			parts = append(parts, part)
		}
	}
	relative, err := filepath.Localize(strings.Join(parts, "/"))
	if err != nil {
		return "", errExportImage
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		return "", err
	}
	path, err := filepath.EvalSymlinks(filepath.Join(root, relative))
	if err != nil {
		return "", err
	}
	if inside, err := filepath.Rel(root, path); err != nil || !filepath.IsLocal(inside) {
		return "", errExportImage
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return "", errExportImage
	}
	return path, nil
}

// imageType is the type of a picture that a page can show, or empty.
func imageType(data []byte) string {
	if format := formatOf(data); format != nil {
		return format.mime
	}
	if !utf8.Valid(data) {
		return ""
	}
	text := strings.TrimSpace(strings.TrimPrefix(string(data), "\ufeff"))
	if strings.HasPrefix(text, "<svg") || strings.HasPrefix(text, "<?xml") && strings.Contains(text, "<svg") {
		return "image/svg+xml"
	}
	return ""
}

// notPublic are the addresses a note must not make this computer ask for: notes
// come from other devices too.
var notPublic = func() (list []netip.Prefix) {
	for _, prefix := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24",
		"192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
		"::/127", "64:ff9b::/32", "2001:db8::/32", "2002::/16", "fc00::/7", "fe80::/10", "ff00::/8",
	} {
		list = append(list, netip.MustParsePrefix(prefix))
	}
	return list
}()

func isPublic(address netip.Addr) bool {
	address = address.Unmap().WithZone("")
	for _, prefix := range notPublic {
		if prefix.Contains(address) {
			return false
		}
	}
	return address.IsValid()
}

// publicOnly looks at the address of each connection, after names and redirects
// were followed.
func publicOnly(_, address string, _ syscall.RawConn) error {
	if at, err := netip.ParseAddrPort(address); err != nil || !isPublic(at.Addr()) {
		return errors.New("not a public address")
	}
	return nil
}

func allowedImageURL(address *url.URL) bool {
	return address.Scheme == "https" && address.User == nil && address.Hostname() != ""
}

func downloadImage(ctx context.Context, source string, control func(network, address string, c syscall.RawConn) error) ([]byte, error) {
	address, err := url.Parse(source)
	if err != nil || !allowedImageURL(address) {
		return nil, errExportImage
	}
	transport := &http.Transport{ // no proxy, which would connect in our place
		DialContext:         (&net.Dialer{Timeout: 15 * time.Second, Control: control}).DialContext,
		TLSHandshakeTimeout: 15 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(next *http.Request, before []*http.Request) error {
		if len(before) > 3 || !allowedImageURL(next.URL) {
			return errExportImage
		}
		return nil
	}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "LowNotes/6")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errExportImage
	}
	return io.ReadAll(io.LimitReader(response.Body, maxExportImageBytes+1))
}
