package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Pasted pictures go to the vault, or to a public host the user chose.

const (
	maxUploadBytes = 200 << 20
	maxGIFBytes    = 20 << 20
	maxImgurBytes  = 10 << 20
	maxHostReply   = 64 << 10
	// It identifies the application in public and is no secret.
	imgurClientID = "0f778c0aada9495"
)

type imageHost struct {
	name, address, links string // links is the host of what it returns
	file                 *regexp.Regexp
	fields               map[string]string
	part                 string
}

var (
	catbox = &imageHost{
		name: "catbox", address: "https://catbox.moe/user/api.php", links: "files.catbox.moe",
		file: regexp.MustCompile(`^/[a-zA-Z0-9]+\.(png|jpg|jpeg|gif|webp|bmp)$`),
		// Without a user hash the upload is anonymous.
		fields: map[string]string{"reqtype": "fileupload"}, part: "fileToUpload",
	}
	imgur = &imageHost{
		name: "imgur", address: "https://api.imgur.com/3/image", links: "i.imgur.com",
		file:   regexp.MustCompile(`^/[a-zA-Z0-9]+\.(png|jpg|jpeg|gif)$`),
		fields: map[string]string{"type": "file"}, part: "image",
	}
	imageHosts = map[string]*imageHost{"local": nil, "catbox": catbox, "imgur": imgur}
	plainWord  = regexp.MustCompile(`^[a-zA-Z0-9]{1,128}$`)
)

func (h *imageHost) isImgur() bool { return h.name == "imgur" }

func (h *imageHost) error(kind string) error { return cmdError("errors." + h.name + kind) }

// normalize chooses the vault when the settings name no known place.
func (s *ImageUploadSettings) normalize() {
	if _, known := imageHosts[s.Provider]; !known || !s.LocalDefaultApplied {
		s.Provider, s.LocalDefaultApplied = "local", true
	}
}

func (s *ImageUploadSettings) check() error {
	host, known := imageHosts[s.Provider]
	if !known {
		return cmdError("errors.imageProvider")
	}
	s.LocalDefaultApplied = true
	s.ImgurClientID = strings.TrimSpace(s.ImgurClientID)
	if host == imgur && s.ImgurClientID != "" && !plainWord.MatchString(s.ImgurClientID) {
		return cmdError("errors.imgurClientId")
	}
	return nil
}

// pasteImage returns the link a note has to the picture. provider was chosen
// when it was pasted, and the settings may have changed since.
func (a *App) pasteImage(ctx context.Context, provider, vaultID string, data []byte) (string, error) {
	a.mu.RLock()
	settings := a.settings.ImageUpload
	a.mu.RUnlock()
	if provider != "" {
		settings.Provider = provider
	}
	if err := settings.check(); err != nil {
		return "", err
	}
	host := imageHosts[settings.Provider]
	if host != nil {
		return host.upload(ctx, data, settings.ImgurClientID)
	}
	store := a.images(vaultID)
	if store == nil {
		return "", cmdError("errors.noVaultSelected")
	}
	link, err := store.addPasted(data)
	if err == nil {
		a.syncNow(vaultID)
	}
	return link, err
}

func (h *imageHost) check(data []byte) (*imageFormat, error) {
	format := formatOf(data)
	switch {
	case h.isImgur() && len(data) > maxImgurBytes:
		return nil, cmdError("errors.imgurTooLarge")
	case len(data) > maxUploadBytes:
		return nil, cmdError("errors.imageTooLarge")
	case format == nil:
		return nil, cmdError("errors.imageUnsupported")
	case format.name == "gif" && len(data) > maxGIFBytes:
		return nil, cmdError("errors.imageGifTooLarge")
	case h.isImgur() && (format.name == "webp" || format.name == "bmp"):
		return nil, cmdError("errors.imgurUnsupported")
	}
	return format, nil
}

func (h *imageHost) upload(ctx context.Context, data []byte, clientID string) (string, error) {
	format, err := h.check(data)
	if err != nil {
		return "", err
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range h.fields {
		_ = form.WriteField(name, value)
	}
	part, _ := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="` + h.part + `"; filename="image.` + format.name + `"`},
		"Content-Type":        {format.mime},
	})
	_, _ = part.Write(data)
	_ = form.Close()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, h.address, &body)
	if err != nil {
		return "", h.error("Upload")
	}
	request.Header.Set("Content-Type", form.FormDataContentType())
	request.Header.Set("User-Agent", "LowNotes/6") // Catbox refuses a request without one
	if h.isImgur() {
		if clientID == "" {
			clientID = imgurClientID
		}
		request.Header.Set("Authorization", "Client-ID "+clientID)
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if errors.Is(err, context.DeadlineExceeded) {
		return "", h.error("Timeout")
	}
	if err != nil {
		return "", h.error("Connection")
	}
	defer response.Body.Close()
	switch status := response.StatusCode; {
	case status == 401 || status == 403:
		return "", h.error("Rejected")
	case status == 413 && h.isImgur():
		return "", cmdError("errors.imgurTooLarge")
	case status == 413:
		return "", cmdError("errors.imageTooLarge")
	case status == 429:
		return "", h.error("RateLimit")
	case status < 200 || status > 299:
		return "", h.error("Upload")
	}
	reply, err := io.ReadAll(io.LimitReader(response.Body, maxHostReply+1))
	if err != nil || len(reply) > maxHostReply {
		return "", h.error("Response")
	}
	if !h.isImgur() {
		return h.checkLink(string(reply))
	}
	return h.imgurLink(reply)
}

func (h *imageHost) imgurLink(reply []byte) (string, error) {
	var answer struct {
		Success bool
		Data    struct{ Link, DeleteHash string }
	}
	var outer struct{ Success bool }
	if json.Unmarshal(reply, &outer) != nil {
		return "", h.error("Response")
	}
	if !outer.Success {
		return "", h.error("Upload")
	}
	if json.Unmarshal(reply, &answer) != nil || !plainWord.MatchString(answer.Data.DeleteHash) {
		return "", h.error("Response")
	}
	link, err := h.checkLink(answer.Data.Link)
	if err == nil {
		// Only this lets the user delete it. It stays out of notes and of sync.
		if err := rememberUpload(link, answer.Data.DeleteHash); err != nil {
			slog.Warn("images: the deletion key of an upload was not saved", "error", err)
		}
	}
	return link, err
}

// checkLink accepts only a picture on the host's own address: the link goes into
// a note.
func (h *imageHost) checkLink(reply string) (string, error) {
	link, err := url.Parse(strings.TrimSpace(reply))
	if err != nil || link.Scheme != "https" || link.Host != h.links || link.User != nil || !h.file.MatchString(link.Path) ||
		link.String() != "https://"+h.links+link.Path {
		return "", h.error("Response")
	}
	return link.String(), nil
}

func rememberUpload(link, deleteHash string) error {
	if err := os.MkdirAll(ConfigDir(), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(ConfigDir(), "imgur-uploads.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	line, _ := json.Marshal(map[string]string{"link": link, "deletehash": deleteHash})
	_, err = file.Write(append(line, '\n'))
	return errors.Join(err, file.Close())
}
