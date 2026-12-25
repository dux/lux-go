package img

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"

	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
)

var (
	red  = color.RGBA{220, 20, 20, 255}
	blue = color.RGBA{20, 20, 220, 255}
)

// picture is w x h, its top left quarter red and the rest blue.
func picture(w, h int) *image.RGBA {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			if x < w/2 && y < h/2 {
				im.Set(x, y, red)
			} else {
				im.Set(x, y, blue)
			}
		}
	}
	return im
}

func encoded(t *testing.T, write func(*bytes.Buffer) error) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func pngOf(t *testing.T, im image.Image) []byte {
	return encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, im) })
}

func jpegOf(t *testing.T, im image.Image) []byte {
	return encoded(t, func(b *bytes.Buffer) error { return jpeg.Encode(b, im, &jpeg.Options{Quality: 95}) })
}

func webpOf(t *testing.T, im image.Image) []byte {
	t.Helper()
	data, err := EncodeWebP(im, 90)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// gifOf is a GIF of w x h with the given frames.
func gifOf(t *testing.T, w, h int, frames ...image.Rectangle) []byte {
	g := &gif.GIF{Config: image.Config{Width: w, Height: h}}
	for _, r := range frames {
		im := image.NewPaletted(r, color.Palette{blue, red})
		for i := range im.Pix {
			im.Pix[i] = 1
		}
		g.Image, g.Delay = append(g.Image, im), append(g.Delay, 10)
	}
	return encoded(t, func(b *bytes.Buffer) error { return gif.EncodeAll(b, g) })
}

// exifBlock is a TIFF directory that holds the orientation alone.
func exifBlock(order binary.AppendByteOrder, mark string, orientation uint16) []byte {
	b := order.AppendUint16([]byte(mark), 42)
	b = order.AppendUint32(b, 8)
	b = order.AppendUint16(b, 1)
	b = order.AppendUint16(b, 0x0112)
	b = order.AppendUint16(b, 3)
	b = order.AppendUint32(b, 1)
	b = order.AppendUint16(b, orientation)
	return append(b, 0, 0, 0, 0, 0, 0)
}

// jpegTurned is the JPEG with an EXIF orientation behind its first marker.
func jpegTurned(data, exif []byte) []byte {
	body := append([]byte("Exif\x00\x00"), exif...)
	out := append([]byte{}, data[:2]...)
	out = append(out, 0xff, 0xe1)
	out = binary.BigEndian.AppendUint16(out, uint16(len(body)+2))
	return append(append(out, body...), data[2:]...)
}

func near(a, b color.Color) bool {
	r1, g1, b1, a1 := a.RGBA()
	r2, g2, b2, a2 := b.RGBA()
	for _, d := range [4]int{int(r1) - int(r2), int(g1) - int(g2), int(b1) - int(b2), int(a1) - int(a2)} {
		if d > 60<<8 || d < -60<<8 { // a GIF dithers to its palette
			return false
		}
	}
	return true
}

func wantPixel(t *testing.T, what string, im image.Image, x, y int, want color.Color) {
	t.Helper()
	b := im.Bounds()
	if got := im.At(b.Min.X+x, b.Min.Y+y); !near(got, want) {
		t.Errorf("%s: pixel %d,%d = %v, want %v", what, x, y, got, want)
	}
}

func wantSize(t *testing.T, what string, im image.Image, w, h int) {
	t.Helper()
	if b := im.Bounds(); b.Dx() != w || b.Dy() != h {
		t.Fatalf("%s: %dx%d, want %dx%d", what, b.Dx(), b.Dy(), w, h)
	}
}

func TestDecodeFormats(t *testing.T) {
	im := picture(40, 20)
	for name, data := range map[string][]byte{
		"png":  pngOf(t, im),
		"jpeg": jpegOf(t, im),
		"gif":  encoded(t, func(b *bytes.Buffer) error { return gif.Encode(b, im, nil) }),
		"webp": webpOf(t, im),
		"bmp":  encoded(t, func(b *bytes.Buffer) error { return bmp.Encode(b, im) }),
		"tiff": encoded(t, func(b *bytes.Buffer) error { return tiff.Encode(b, im, nil) }),
	} {
		got, err := Decode(data)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		wantSize(t, name, got, 40, 20)
		wantPixel(t, name, got, 4, 4, red)
		wantPixel(t, name, got, 35, 15, blue)
	}
	for _, data := range [][]byte{nil, []byte("<svg/>"), []byte("\x00\x00\x00\x1cftypavif0000"), []byte("ISO-10303-21;")} {
		if _, err := Decode(data); err != ErrFormat {
			t.Errorf("Decode(%q) = %v, want ErrFormat", data, err)
		}
	}
}

// A first frame smaller than the picture keeps its place.
func TestDecodeGIFFrame(t *testing.T) {
	im, err := Decode(gifOf(t, 40, 20, image.Rect(20, 10, 40, 20), image.Rect(0, 0, 40, 20)))
	if err != nil {
		t.Fatal(err)
	}
	wantSize(t, "gif", im, 40, 20)
	wantPixel(t, "gif", im, 30, 15, red)
	wantPixel(t, "gif", im, 4, 4, color.Transparent)
}

// The red quarter of the stored picture lands where each orientation puts its top left corner.
func TestDecodeOrientation(t *testing.T) {
	data := jpegOf(t, picture(64, 32))
	corners := map[uint16][2]bool{ // red is {right, bottom}
		1: {false, false}, 2: {true, false}, 3: {true, true}, 4: {false, true},
		5: {false, false}, 6: {true, false}, 7: {true, true}, 8: {false, true},
	}
	for o, at := range corners {
		w, h := 64, 32
		if o >= 5 {
			w, h = 32, 64
		}
		for mark, order := range map[string]binary.AppendByteOrder{"II": binary.LittleEndian, "MM": binary.BigEndian} {
			im, err := Decode(jpegTurned(data, exifBlock(order, mark, o)))
			if err != nil {
				t.Fatal(err)
			}
			wantSize(t, mark, im, w, h)
			for _, right := range []bool{false, true} {
				for _, bottom := range []bool{false, true} {
					x, y, want := 6, 6, blue
					if right {
						x = w - 7
					}
					if bottom {
						y = h - 7
					}
					if at == [2]bool{right, bottom} {
						want = red
					}
					if !near(im.At(x, y), want) {
						t.Errorf("orientation %d %s: pixel %d,%d = %v, want %v", o, mark, x, y, im.At(x, y), want)
					}
				}
			}
		}
	}

	// a WebP carries it in an EXIF chunk behind the extended header
	plain := webpOf(t, picture(64, 32))
	exif := exifBlock(binary.LittleEndian, "II", 6)
	body := []byte("WEBPVP8X\x0a\x00\x00\x00\x08\x00\x00\x00\x3f\x00\x00\x1f\x00\x00")
	body = append(body, plain[12:]...)
	body = append(body, "EXIF"...)
	body = append(binary.LittleEndian.AppendUint32(body, uint32(len(exif))), exif...)
	turned := append(binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body))), body...)
	im, err := Decode(turned)
	if err != nil {
		t.Fatal(err)
	}
	wantSize(t, "webp", im, 32, 64)
	wantPixel(t, "webp", im, 26, 6, red)
	wantPixel(t, "webp", im, 6, 6, blue)
}

func TestDecodeRefuses(t *testing.T) {
	// a header that claims 10000 x 10000 is refused before a pixel is read
	big := pngOf(t, picture(4, 4))
	binary.BigEndian.PutUint32(big[16:], 10000)
	binary.BigEndian.PutUint32(big[20:], 10000)
	binary.BigEndian.PutUint32(big[29:], crc32.ChecksumIEEE(big[12:29]))
	if _, err := Decode(big); err == nil || err.Error() != "img: 10000x10000 is over 60 megapixels" {
		t.Errorf("big picture: %v", err)
	}
	for name, data := range map[string][]byte{
		"png": pngOf(t, picture(40, 20)), "jpeg": jpegOf(t, picture(40, 20)), "webp": webpOf(t, picture(40, 20)),
	} {
		if _, err := Decode(data[:len(data)/3]); err == nil {
			t.Errorf("a cut %s was decoded", name)
		}
	}
}

func TestFit(t *testing.T) {
	im := picture(400, 100)
	if got := Fit(im, 400, 400); got != image.Image(im) {
		t.Error("a picture that fits was changed")
	}
	wantSize(t, "wide", Fit(im, 200, 200), 200, 50)
	wantSize(t, "low box", Fit(im, 400, 10), 40, 10)
	wantSize(t, "never 0", Fit(picture(1000, 2), 10, 10), 10, 1)

	// transparency survives scaling and encoding
	clear := image.NewNRGBA(image.Rect(0, 0, 400, 100))
	for y := range 100 {
		for x := range 200 {
			clear.Set(x, y, red)
		}
	}
	got, err := Decode(webpOf(t, Fit(clear, 100, 100)))
	if err != nil {
		t.Fatal(err)
	}
	wantSize(t, "transparent", got, 100, 25)
	wantPixel(t, "transparent", got, 10, 10, red)
	if _, _, _, a := got.At(90, 10).RGBA(); a != 0 {
		t.Errorf("alpha = %d, want 0", a)
	}
}

func TestToWebP(t *testing.T) {
	convert := func(data []byte) image.Image {
		t.Helper()
		out := ToWebP(data, Sniff(data))
		if Sniff(out) != "image/webp" {
			t.Fatalf("not a webp: %d bytes", len(out))
		}
		im, err := Decode(out)
		if err != nil {
			t.Fatal(err)
		}
		return im
	}
	wantSize(t, "big png", convert(pngOf(t, picture(2000, 1000))), 1600, 800)
	wantSize(t, "small jpeg", convert(jpegOf(t, picture(40, 20))), 40, 20)
	wantSize(t, "big webp", convert(webpOf(t, picture(1000, 2000))), 800, 1600)
	wantSize(t, "still gif", convert(gifOf(t, 40, 20, image.Rect(0, 0, 40, 20))), 40, 20)

	png := pngOf(t, picture(40, 20))
	for name, data := range map[string][]byte{
		"small webp":    webpOf(t, picture(1600, 20)),
		"animated gif":  gifOf(t, 40, 20, image.Rect(0, 0, 40, 20), image.Rect(0, 0, 40, 20)),
		"animated webp": []byte("RIFF\x00\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00\x02\x00\x00\x00"),
		"avif":          []byte("\x00\x00\x00\x1cftypavif0000"),
		"broken png":    png[:len(png)/2],
		"empty":         nil,
	} {
		if out := ToWebP(data, Sniff(data)); out != nil {
			t.Errorf("%s was converted to %d bytes", name, len(out))
		}
	}
}

// A cut GIF never reads past its end.
func TestGIFFramesCut(t *testing.T) {
	data := gifOf(t, 40, 20, image.Rect(0, 0, 40, 20), image.Rect(0, 0, 40, 20))
	if n := gifFrames(data); n != 2 {
		t.Fatalf("frames = %d", n)
	}
	for i := range data {
		gifFrames(data[:i])
		jpegOrientation(data[:i])
	}
}
