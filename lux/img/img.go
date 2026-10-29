// Package img recognizes uploaded raster images and converts them to AVIF.
package img

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// kinds are the raster formats an upload may be: the detected MIME type, its file extension and
// the ImageMagick coder that reads it (pinned, so a file cannot pick a coder such as svg or msl).
var kinds = map[string]struct{ ext, coder string }{
	"image/png":  {".png", "png"},
	"image/jpeg": {".jpg", "jpeg"},
	"image/gif":  {".gif", "gif"},
	"image/webp": {".webp", "webp"},
	"image/bmp":  {".bmp", "bmp"},
	"image/avif": {".avif", "avif"},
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
func Ext(kind string) string { return kinds[kind].ext }

// ToAVIF converts an image of a Sniff kind with ImageMagick (max 1600px, quality 85); nil keeps
// the original. Without a magick binary every upload keeps its original format, which is a
// supported setup, not an error; input magick cannot decode keeps it too.
func ToAVIF(ctx context.Context, data []byte, kind string) []byte {
	if kind == "image/avif" {
		return nil
	}
	bin, err := exec.LookPath("magick")
	if err != nil {
		return nil
	}
	dir, err := os.MkdirTemp("", "img")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out.avif")
	if os.WriteFile(in, data, 0o600) != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, kinds[kind].coder+":"+in, "-resize", "1600x1600>", "-quality", "85", "avif:"+out)
	if msg, err := cmd.CombinedOutput(); err != nil {
		slog.Warn("img: avif conversion failed", "err", err, "out", strings.TrimSpace(string(msg)))
		return nil
	}
	avif, err := os.ReadFile(out)
	if err != nil || len(avif) == 0 {
		return nil
	}
	return avif
}
