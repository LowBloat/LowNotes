package backend

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/image/bmp"
	"golang.org/x/image/webp"
)

func picture(width, height int) *image.NRGBA {
	p := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			p.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), 100, uint8(max(0, 255-3*max(0, 90-x)))})
		}
	}
	return p
}

func asPNG(t testing.TB, p image.Image) []byte {
	var out bytes.Buffer
	must0(t, (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&out, p))
	return out.Bytes()
}

// withChunk adds a chunk before the pixels.
func withChunk(data []byte, kind string, content []byte) []byte {
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(content)))
	chunk = append(append(chunk, kind...), content...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
	return bytes.Join([][]byte{data[:33], chunk, data[33:]}, nil)
}

func ask(a *App, method, address string, body []byte) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	a.Images().ServeHTTP(w, httptest.NewRequest(method, address, bytes.NewReader(body)))
	return w
}

func paste(a *App, data []byte) (link string, ok bool) {
	w := ask(a, "POST", ImagesPath+"?provider=local&vault="+*a.settings.ActiveVaultID, data)
	return w.Body.String(), w.Code == http.StatusOK
}

func show(a *App, link string) *httptest.ResponseRecorder {
	return ask(a, "GET", ImagesPath+"/"+*a.settings.ActiveVaultID+"/"+strings.TrimPrefix(link, imageLink)+"?revision=1", nil)
}

func TestPastedPicturesAreKeptWithTheSamePixels(t *testing.T) {
	a, _, _ := onlineApp(t)
	source := picture(300, 200)
	palette := image.NewPaletted(image.Rect(0, 0, 200, 100), color.Palette{color.NRGBA{}, color.NRGBA{200, 10, 10, 255}, color.NRGBA{0, 90, 0, 128}})
	for i := range palette.Pix {
		palette.Pix[i] = uint8(rand.IntN(3))
	}
	opaque := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for i := range opaque.Pix {
		opaque.Pix[i] = uint8(i/4) | uint8(i%4/3*255)
	}
	var asBMP bytes.Buffer
	must0(t, bmp.Encode(&asBMP, opaque))
	for name, test := range map[string]struct {
		data []byte
		want image.Image
	}{
		"transparent": {asPNG(t, source), source}, "palette": {asPNG(t, palette), palette},
		"bmp":              {asBMP.Bytes(), opaque},
		"standard colours": {withChunk(withChunk(asPNG(t, source), "gAMA", []byte{0, 0, 177, 143}), "sRGB", []byte{0}), source},
	} {
		link, ok := paste(a, test.data)
		if !ok || !strings.HasSuffix(link, ".webp") {
			t.Fatalf("%s: %s", name, link)
		}
		if again, _ := paste(a, test.data); again != link {
			t.Errorf("%s: another link for the same picture", name)
		}
		shown := show(a, link)
		if shown.Code != 200 || shown.Header().Get("Content-Type") != "image/webp" || shown.Body.Len() >= len(test.data) {
			t.Fatalf("%s: shown as %d %v, %d bytes", name, shown.Code, shown.Header(), shown.Body.Len())
		}
		back, err := webp.Decode(shown.Body)
		if err != nil || !samePixels(plainPixels(test.want), plainPixels(back)) {
			t.Errorf("%s: other pixels, %v", name, err)
		}
	}
	items, err := listVaultItems(vaultRoot(a))
	if err != nil || len(items) != 0 {
		t.Errorf("the pictures are among the notes: %v %v", items, err)
	}
}

func TestPicturesThatWouldLoseSomethingStayAsTheyCame(t *testing.T) {
	a, _, _ := onlineApp(t)
	var photo, animation bytes.Buffer
	must0(t, jpeg.Encode(&photo, picture(200, 100), nil))
	frame := image.NewPaletted(image.Rect(0, 0, 90, 90), color.Palette{color.Black, color.White})
	must0(t, gif.EncodeAll(&animation, &gif.GIF{Image: []*image.Paletted{frame, frame}, Delay: []int{7, 7}, LoopCount: 3}))
	deep := image.NewNRGBA64(image.Rect(0, 0, 100, 100))
	plain := asPNG(t, picture(200, 100))
	tests := map[string][]byte{"jpg": photo.Bytes(), "gif": animation.Bytes(), "deep.png": asPNG(t, deep)}
	for _, kind := range []string{"iCCP", "acTL", "cICP", "eXIf", "gAMA"} {
		tests[kind+".png"] = withChunk(plain, kind, []byte{1, 2, 3, 4})
	}
	for name, data := range tests {
		if strings.HasSuffix(name, ".png") && plainPNG(data) {
			t.Errorf("%s would be converted", name)
		}
		if shrunk, err := shrinkImage(data); err != nil || !bytes.Equal(shrunk, data) {
			t.Errorf("%s: changed, %v", name, err)
		}
	}
	for _, name := range []string{"jpg", "gif", "deep.png"} {
		link, ok := paste(a, tests[name])
		if !ok || !bytes.Equal(show(a, link).Body.Bytes(), tests[name]) {
			t.Errorf("%s: %s", name, link)
		}
	}

	// Too big for the slow encoder, and still smaller than it came.
	big := image.NewNRGBA(image.Rect(0, 0, 2000, 1300))
	for i := range big.Pix {
		big.Pix[i] = 255
	}
	var bitmap bytes.Buffer
	must0(t, bmp.Encode(&bitmap, big))
	if shrunk, err := shrinkImage(bitmap.Bytes()); err != nil || formatOf(shrunk).name != "png" {
		t.Errorf("a big bitmap: %v", err)
	}
}

func TestRefusedPictures(t *testing.T) {
	a, _, _ := onlineApp(t)
	good := asPNG(t, picture(50, 50))
	bomb := bytes.Clone(good)
	binary.BigEndian.PutUint32(bomb[16:], 60000)
	binary.BigEndian.PutUint32(bomb[20:], 60000)
	binary.BigEndian.PutUint32(bomb[29:], crc32.ChecksumIEEE(bomb[12:29]))
	noise := make([]byte, 17<<20)
	copy(noise, "GIF89a\x01\x00\x01\x00\x00\x00\x00")
	for want, data := range map[string][]byte{
		"errors.imageUnsupported": []byte("no picture"), "errors.localImageInvalid": good[:len(good)/2],
		"errors.localImageDimensions": bomb, "errors.localImageStoredTooLarge": noise,
		"errors.localImageTooLarge": append(bytes.Clone(good), make([]byte, maxPastedBytes)...),
	} {
		if got, ok := paste(a, data); ok || got != want {
			t.Errorf("%s instead of %s", got, want)
		}
	}
	if w := ask(a, "POST", ImagesPath+"?provider=local&vault=other", good); w.Body.String() != "errors.noVaultSelected" {
		t.Error("another vault:", w.Body)
	}
	if w := ask(a, "POST", ImagesPath+"?provider=drive", good); w.Body.String() != "errors.imageProvider" {
		t.Error("another place:", w.Body)
	}
	if exists(filepath.Join(vaultRoot(a), ".lownotes", "images")) {
		t.Error("something was written")
	}

	link, _ := paste(a, good)
	name, vault := strings.TrimPrefix(link, imageLink), *a.settings.ActiveVaultID
	must0(t, os.WriteFile(filepath.Join(vaultRoot(a), "note.md"), []byte("secret"), 0o644))
	for _, path := range []string{"/other/" + name, "/" + vault + "/..%2F..%2Fnote.md", "/" + vault + "/%2e%2e%5c%2e%2e%5cnote.md", "/" + vault + "/" + strings.Repeat("a", 64) + ".png", "/" + vault + "/" + strings.ToUpper(name)} {
		if w := ask(a, "GET", ImagesPath+path, nil); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestADamagedPictureComesBackFromAnotherDevice(t *testing.T) {
	a, b := pairedApps(t)
	link, _ := paste(a, asPNG(t, picture(80, 80)))
	want := show(a, link).Body.Bytes()
	arrived := func() bool { return bytes.Equal(show(b, link).Body.Bytes(), want) }
	eventually(t, "the picture on the other device", arrived)

	file := filepath.Join(vaultRoot(b), filepath.FromSlash(imagesFolder), strings.TrimPrefix(link, imageLink))
	must0(t, os.WriteFile(file, want[:len(want)-9], 0o644))
	if show(b, link).Code != http.StatusNotFound || !exists(file+".damaged") {
		t.Fatal("the damaged picture was not set aside")
	}
	b.syncNow(*b.settings.ActiveVaultID)
	eventually(t, "the picture again", arrived)
}

// oldPicture is one of those in testdata/images-v0.5.sqlite3: small ones for
// several pages, some at the size where a row leaves its page, and long ones.
func oldPicture(i int) []byte {
	size := 20 + 5*i
	if i >= 40 {
		size = 3940 + i
	}
	if i >= 60 {
		size = 5000 * (i - 59) * (i - 59)
	}
	data := []byte("\x89PNG\r\n\x1a\n")
	random := rand.New(rand.NewPCG(uint64(i), 5))
	for len(data) < size {
		data = append(data, byte(random.Uint32()))
	}
	return data
}

const oldPictures = 62

func TestPicturesOfV05AreImported(t *testing.T) {
	old := must(os.ReadFile("testdata/images-v0.5.sqlite3"))
	store := &imageStore{root: t.TempDir()}
	path := filepath.Join(store.root, filepath.FromSlash(oldImages))
	must0(t, writeAtomic(path, old))
	// Shown before the first synchronization, and only one that is really there.
	if _, err := store.load(strings.Repeat("a", 64) + ".png"); err == nil {
		t.Error("a picture that never was")
	}
	for i := range oldPictures {
		data, err := store.load(nameImage(oldPicture(i)))
		if err != nil || !bytes.Equal(data, oldPicture(i)) {
			t.Errorf("picture %d: %v", i, err)
		}
	}
	if len(store.list()) != oldPictures || !bytes.Equal(must(os.ReadFile(path)), old) {
		t.Error("another number of pictures, or a changed database")
	}

	// Anything damaged is left out, and the rest still comes.
	random := rand.New(rand.NewPCG(1, 2))
	most := 0
	for round := range 400 {
		data := bytes.Clone(old)
		for range 1 + random.IntN(6) {
			data[random.IntN(len(data))] = byte(random.Uint32())
		}
		if round%4 == 0 { // the parts that say where everything is
			data[random.IntN(200)] ^= byte(1 + random.IntN(255))
			data = data[:len(data)-random.IntN(len(data)/2)]
		}
		must0(t, os.WriteFile(path, data, 0o644))
		read := 0
		_ = oldImagesIn(path, func(name string, _ int64, load func() ([]byte, error)) {
			if data, err := load(); err == nil && checkImage(name, data) == nil {
				read++
			}
		})
		most = max(most, read)
	}
	if most < oldPictures-3 {
		t.Errorf("at most %d pictures of a damaged database", most)
	}
}

// hostStub answers as a picture host and keeps the request.
func hostStub(t *testing.T, host *imageHost, status int, reply string) (stub *imageHost, request *http.Request, body *string) {
	request, body = &http.Request{}, new(string)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		*request, *body = *r, string(data)
		if status/100 == 3 {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(server.Close)
	copied := *host
	copied.address = server.URL
	return &copied, request, body
}

func TestUploadsToAPictureHost(t *testing.T) {
	t.Setenv("LOWNOTES_CONFIG_DIR", t.TempDir())
	data := asPNG(t, picture(10, 10))
	host, request, body := hostStub(t, catbox, 200, " https://files.catbox.moe/abc123.png\n")
	link, err := host.upload(t.Context(), data, "")
	if err != nil || link != "https://files.catbox.moe/abc123.png" {
		t.Fatal(link, err)
	}
	for _, part := range []string{"name=\"reqtype\"\r\n\r\nfileupload", `name="fileToUpload"; filename="image.png"`, "Content-Type: image/png", string(data)} {
		if !strings.Contains(*body, part) {
			t.Errorf("the request has no %.60q", part)
		}
	}
	if strings.Contains(*body, "userhash") || request.Header.Get("Authorization") != "" || request.UserAgent() != "LowNotes/6" {
		t.Error("the upload is not anonymous:", request.Header)
	}

	good := `{"success":true,"data":{"link":"https://i.imgur.com/test.jpg","deletehash":"delete123"}}`
	host, request, body = hostStub(t, imgur, 200, good)
	link, err = host.upload(t.Context(), data, "mine")
	if err != nil || link != "https://i.imgur.com/test.jpg" || request.Header.Get("Authorization") != "Client-ID mine" || !strings.Contains(*body, `name="image"; filename="image.png"`) {
		t.Fatal(link, err, request.Header)
	}
	if kept := must(os.ReadFile(filepath.Join(ConfigDir(), "imgur-uploads.jsonl"))); !bytes.Contains(kept, []byte("delete123")) {
		t.Errorf("the key to delete the picture was lost: %s", kept)
	}

	imgurReply := func(link, hash string) string {
		return fmt.Sprintf(`{"success":true,"data":{"link":%q,"deletehash":%q}}`, link, hash)
	}
	for _, test := range []struct {
		host   *imageHost
		status int
		reply  string
		want   string
	}{
		{catbox, 403, "", "errors.catboxRejected"}, {catbox, 429, "", "errors.catboxRateLimit"},
		{catbox, 413, "", "errors.imageTooLarge"}, {catbox, 500, "", "errors.catboxUpload"},
		{catbox, 302, "", "errors.catboxUpload"}, {catbox, 200, "Upload rejected", "errors.catboxResponse"},
		{catbox, 200, strings.Repeat("x", maxHostReply+1), "errors.catboxResponse"},
		{imgur, 401, "", "errors.imgurRejected"}, {imgur, 413, "", "errors.imgurTooLarge"},
		{imgur, 200, `{"success":false,"data":[]}`, "errors.imgurUpload"}, {imgur, 200, "<html>", "errors.imgurResponse"},
		{imgur, 200, imgurReply("https://evil.com/a.png", "abc"), "errors.imgurResponse"},
		{imgur, 200, imgurReply("https://i.imgur.com/a.mp4", "abc"), "errors.imgurResponse"},
		{imgur, 200, imgurReply("https://i.imgur.com/a.png", ""), "errors.imgurResponse"},
	} {
		host, _, _ := hostStub(t, test.host, test.status, test.reply)
		if link, err := host.upload(t.Context(), data, ""); err == nil || err.Error() != test.want {
			t.Errorf("%s %d %.40s: %s %v", test.host.name, test.status, test.reply, link, err)
		}
	}
	for _, link := range []string{"http://files.catbox.moe/a.png", "https://files.catbox.moe.evil.com/a.png", "https://user@files.catbox.moe/a.png", "https://files.catbox.moe:1/a.png", "https://files.catbox.moe/a.png?x=1", "https://files.catbox.moe/a.png#x", "https://files.catbox.moe/a.exe", "https://files.catbox.moe/path/a.png", "https://files.catbox.moe/a).png", "https://files.catbox.moe/%61.png", ""} {
		if got, err := catbox.checkLink(link); err == nil {
			t.Errorf("%s was accepted as %s", link, got)
		}
	}
	if _, err := imgur.check([]byte("RIFF1234WEBP")); err != cmdError("errors.imgurUnsupported") {
		t.Error(err)
	}
	large := append(bytes.Clone(data), make([]byte, maxImgurBytes)...)
	if _, err := imgur.check(large); err != cmdError("errors.imgurTooLarge") {
		t.Error(err)
	}
	if _, err := catbox.check(large); err != nil {
		t.Error(err)
	}
	if _, err := catbox.check(append([]byte("GIF89a"), make([]byte, maxGIFBytes)...)); err != cmdError("errors.imageGifTooLarge") {
		t.Error(err)
	}
}

func TestWherePastedPicturesGo(t *testing.T) {
	a, _, reload := onlineApp(t)
	save := func(provider, id string) string {
		return callErr(a, "save_image_upload_settings", map[string]any{"settings": map[string]any{"provider": provider, "imgur_client_id": id}})
	}
	if got := save("drive", ""); got != "errors.imageProvider" {
		t.Error(got)
	}
	if got := save("imgur", "bad\r\nHeader: x"); got != "errors.imgurClientId" {
		t.Error(got)
	}
	if got := save("imgur", " custom123 "); got != "" {
		t.Error(got)
	}
	if got := reload().settings.ImageUpload; got != (ImageUploadSettings{"imgur", true, "custom123"}) {
		t.Error("after a restart:", got)
	}
	for _, saved := range []ImageUploadSettings{{"future-host", true, "x"}, {"catbox", false, "x"}} {
		if saved.normalize(); saved != (ImageUploadSettings{"local", true, "x"}) {
			t.Error(saved)
		}
	}
}
