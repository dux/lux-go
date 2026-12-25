// Package img recognizes uploaded raster images, decodes and scales them and converts them to
// WebP, in pure Go.
package img

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"math"
	"net/http"

	"github.com/gen2brain/webp"
	"golang.org/x/image/bmp"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/tiff"
)

const (
	maxPixels   = 60_000_000 // what Decode takes: a bigger picture would hold the memory of the server
	storedSide  = 1600       // the longest side ToWebP keeps
	webpQuality = 85         // the quality of ToWebP
)

// kinds are the raster formats an upload may be: the detected MIME type and its file extension.
var kinds = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
	"image/bmp":  ".bmp",
	"image/avif": ".avif",
}

// Sniff is the MIME type of data when it is one of the accepted image kinds, else "".
func Sniff(data []byte) string {
	if len(data) >= 12 && string(data[4:8]) == "ftyp" && (string(data[8:12]) == "avif" || string(data[8:12]) == "avis") {
		return "image/avif"
	}
	kind := http.DetectContentType(data)
	if _, ok := kinds[kind]; ok {
		return kind
	}
	return ""
}

// Ext is the file extension of a Sniff kind, with the dot.
func Ext(kind string) string { return kinds[kind] }

// ErrFormat is data Decode has no decoder for (AVIF and SVG too).
var ErrFormat = errors.New("img: unknown image format")

// codec reads one format; config reads the size alone.
type codec struct {
	config func(io.Reader) (image.Config, error)
	decode func(io.Reader) (image.Image, error)
}

var codecs = map[string]codec{
	"image/png":  {png.DecodeConfig, png.Decode},
	"image/jpeg": {jpeg.DecodeConfig, jpeg.Decode},
	"image/gif":  {gif.DecodeConfig, gif.Decode},
	"image/bmp":  {bmp.DecodeConfig, bmp.Decode},
	"image/tiff": {tiff.DecodeConfig, tiff.Decode},
	"image/webp": {webp.DecodeConfig, func(r io.Reader) (image.Image, error) {
		return webp.Decode(r, webp.Options{AutoRotate: true})
	}},
}

// Decode reads a PNG, JPEG, GIF (its first frame), WebP, BMP or TIFF picture, upright: the EXIF
// orientation of a JPEG or WebP is applied. A picture over 60 megapixels is refused unread.
func Decode(data []byte) (im image.Image, err error) {
	kind := Sniff(data)
	if bytes.HasPrefix(data, []byte("II*\x00")) || bytes.HasPrefix(data, []byte("MM\x00*")) {
		kind = "image/tiff"
	}
	c, ok := codecs[kind]
	if !ok {
		return nil, ErrFormat
	}
	// a decoder must not take the server down over a broken file: the transpiled libwebp panics
	// where the original would trap
	defer func() {
		if r := recover(); r != nil {
			im, err = nil, fmt.Errorf("img: %s: %v", kind, r)
		}
	}()
	cfg, err := c.config(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("img: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return nil, fmt.Errorf("img: %dx%d is over %d megapixels", cfg.Width, cfg.Height, maxPixels/1_000_000)
	}
	if im, err = c.decode(bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("img: %w", err)
	}
	switch kind {
	case "image/jpeg":
		im = orient(im, jpegOrientation(data))
	case "image/gif":
		// the first frame may cover only a part of the picture
		if screen := image.Rect(0, 0, cfg.Width, cfg.Height); im.Bounds() != screen {
			full := image.NewRGBA(screen)
			draw.Draw(full, im.Bounds(), im, im.Bounds().Min, draw.Src)
			im = full
		}
	}
	return im, nil
}

// Fit is im scaled down to fit inside w x h, transparency kept; one that fits already is
// returned as it is.
func Fit(im image.Image, w, h int) image.Image {
	b := im.Bounds()
	if b.Dx() <= w && b.Dy() <= h {
		return im
	}
	f := min(float64(w)/float64(b.Dx()), float64(h)/float64(b.Dy()))
	side := func(n int) int { return max(1, int(math.Round(float64(n)*f))) }
	out := image.NewRGBA(image.Rect(0, 0, side(b.Dx()), side(b.Dy())))
	xdraw.CatmullRom.Scale(out, out.Bounds(), im, b, xdraw.Src, nil)
	return out
}

// EncodeWebP is im as a lossy WebP of quality 0 to 100, transparency kept.
func EncodeWebP(im image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := webp.Encode(&buf, im, webp.Options{Quality: quality, Method: webp.DefaultMethod}); err != nil {
		return nil, fmt.Errorf("img: %w", err)
	}
	return buf.Bytes(), nil
}

// ToWebP converts an image of a Sniff kind to WebP (longest side 1600, quality 85). nil keeps the
// original: an AVIF, an animation, a WebP that is small enough already, and what does not decode.
func ToWebP(data []byte, kind string) []byte {
	if kind == "image/avif" || animated(data, kind) {
		return nil
	}
	if kind == "image/webp" {
		if cfg, err := webp.DecodeConfig(bytes.NewReader(data)); err == nil && max(cfg.Width, cfg.Height) <= storedSide {
			return nil
		}
	}
	im, err := Decode(data)
	if err != nil {
		slog.Warn("img: webp conversion failed", "kind", kind, "err", err)
		return nil
	}
	out, err := EncodeWebP(Fit(im, storedSide, storedSide), webpQuality)
	if err != nil {
		slog.Warn("img: webp conversion failed", "kind", kind, "err", err)
		return nil
	}
	return out
}
