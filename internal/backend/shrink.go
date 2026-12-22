package backend

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"

	"github.com/HugoSmits86/nativewebp"
	"golang.org/x/image/bmp"
	"golang.org/x/image/webp"
)

const (
	maxPastedBytes = 50 << 20
	maxPixels      = 32_000_000
	// The WebP encoder needs about half a second for a million pixels.
	maxWebPPixels = 2_500_000
)

var imageSizes = map[string]func(io.Reader) (image.Config, error){
	"png": png.DecodeConfig, "jpg": jpeg.DecodeConfig, "gif": gif.DecodeConfig, "webp": webp.DecodeConfig, "bmp": bmp.DecodeConfig,
}

// shrinkImage returns the picture in fewer bytes, or as it came. It never
// changes what one sees: JPEG, GIF and WebP are compressed already and stay
// untouched, and so does a PNG with more than eight bits a colour, a colour
// profile or animation, which the result could not keep.
func shrinkImage(data []byte) ([]byte, error) {
	if len(data) > maxPastedBytes {
		return nil, cmdError("errors.localImageTooLarge")
	}
	format := formatOf(data)
	if format == nil {
		return nil, cmdError("errors.imageUnsupported")
	}
	config, err := imageSizes[format.name](bytes.NewReader(data))
	if err != nil {
		return nil, cmdError("errors.localImageInvalid")
	}
	if config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > maxPixels {
		return nil, cmdError("errors.localImageDimensions")
	}
	var picture image.Image
	switch format.name {
	case "png":
		picture, err = png.Decode(bytes.NewReader(data))
		if err == nil && !plainPNG(data) {
			return data, nil
		}
	case "bmp":
		picture, err = bmp.Decode(bytes.NewReader(data))
	default:
		return data, nil
	}
	if err != nil {
		return nil, cmdError("errors.localImageInvalid")
	}
	var smaller []byte
	if config.Width*config.Height <= maxWebPPixels {
		smaller = encodeWebP(picture)
	}
	if smaller == nil {
		var out bytes.Buffer
		if png.Encode(&out, picture) != nil {
			return data, nil
		}
		smaller = out.Bytes()
	}
	if len(smaller) < len(data) {
		return smaller, nil
	}
	return data, nil
}

// plainPNG tells whether pixels of eight bits are all there is to a PNG.
func plainPNG(data []byte) bool {
	if len(data) < 25 || data[24] > 8 {
		return false
	}
	standard, gamma := false, false
	for at := 8; at+8 <= len(data); {
		switch string(data[at+4 : at+8]) {
		case "acTL", "iCCP", "cICP", "eXIf":
			return false
		case "sRGB":
			standard = true
		case "gAMA", "cHRM":
			gamma = true // of no effect beside sRGB
		case "IDAT":
			return standard || !gamma
		}
		next := int64(at) + 12 + int64(binary.BigEndian.Uint32(data[at:]))
		if next > int64(len(data)) {
			return false
		}
		at = int(next)
	}
	return false
}

// encodeWebP returns nil unless the result has the very same pixels.
func encodeWebP(picture image.Image) []byte {
	pixels := plainPixels(picture)
	var source image.Image = pixels
	if palette, ok := picture.(*image.Paletted); ok {
		source = palette // smaller with its colours in a table
	}
	var out bytes.Buffer
	if err := nativewebp.Encode(&out, source, &nativewebp.Options{CompressionLevel: nativewebp.BestSpeed}); err != nil {
		return nil
	}
	back, err := webp.Decode(bytes.NewReader(out.Bytes()))
	if err != nil || !samePixels(pixels, plainPixels(back)) {
		slog.Warn("images: a picture is not the same as WebP and stays as it was")
		return nil
	}
	return out.Bytes()
}

func plainPixels(picture image.Image) *image.NRGBA {
	if plain, ok := picture.(*image.NRGBA); ok && plain.Rect.Min == (image.Point{}) && plain.Stride == 4*plain.Rect.Dx() {
		return plain
	}
	bounds := picture.Bounds()
	plain := image.NewNRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	at := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := color.NRGBAModel.Convert(picture.At(x, y)).(color.NRGBA)
			plain.Pix[at], plain.Pix[at+1], plain.Pix[at+2], plain.Pix[at+3] = c.R, c.G, c.B, c.A
			at += 4
		}
	}
	return plain
}

// samePixels ignores the colour of what is fully transparent.
func samePixels(a, b *image.NRGBA) bool {
	if a.Rect != b.Rect {
		return false
	}
	for i := 0; i < len(a.Pix); i += 4 {
		if [4]byte(a.Pix[i:]) != [4]byte(b.Pix[i:]) && (a.Pix[i+3] != 0 || b.Pix[i+3] != 0) {
			return false
		}
	}
	return true
}
