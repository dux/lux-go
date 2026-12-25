package img

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/draw"
)

// What the decoders leave out: the EXIF orientation of a JPEG and whether a file is an animation.

// animated: a GIF with more than one frame or a WebP with the animation flag.
func animated(data []byte, kind string) bool {
	switch kind {
	case "image/gif":
		return gifFrames(data) > 1
	case "image/webp":
		return len(data) > 20 && string(data[12:16]) == "VP8X" && data[20]&0x02 != 0
	}
	return false
}

// gifFrames counts the frames of a GIF up to 2 from its block structure, decoding none.
func gifFrames(data []byte) int {
	const header, descriptor = 13, 10
	if len(data) < header {
		return 0
	}
	table := func(flags byte) int { // the bytes of a color table
		if flags&0x80 == 0 {
			return 0
		}
		return 3 << (flags&7 + 1)
	}
	at, frames := header+table(data[10]), 0
	for at < len(data) && frames < 2 {
		switch data[at] {
		case 0x21: // extension: its label
			at += 2
		case 0x2c: // frame: descriptor, color table, LZW code size
			if at+descriptor > len(data) {
				return frames
			}
			frames++
			at += descriptor + table(data[at+descriptor-1]) + 1
		default: // trailer
			return frames
		}
		for at < len(data) && data[at] != 0 { // sub-blocks up to an empty one
			at += int(data[at]) + 1
		}
		at++
	}
	return frames
}

// jpegOrientation is the EXIF orientation (1 to 8) of a JPEG, 1 without one.
func jpegOrientation(data []byte) int {
	for at := 2; at+4 <= len(data) && data[at] == 0xff; {
		marker, size := data[at+1], int(binary.BigEndian.Uint16(data[at+2:]))
		if marker == 0xda || size < 2 || at+2+size > len(data) { // the picture itself starts
			break
		}
		if tiff, ok := bytes.CutPrefix(data[at+4:at+2+size], []byte("Exif\x00\x00")); ok && marker == 0xe1 {
			return tiffOrientation(tiff)
		}
		at += 2 + size
	}
	return 1
}

// tiffOrientation reads tag 0x0112 of the first directory of an EXIF block.
func tiffOrientation(b []byte) int {
	if len(b) < 8 {
		return 1
	}
	var order binary.ByteOrder = binary.LittleEndian
	if string(b[:2]) == "MM" {
		order = binary.BigEndian
	}
	dir := int64(order.Uint32(b[4:]))
	if dir+2 > int64(len(b)) {
		return 1
	}
	count := int64(order.Uint16(b[dir:]))
	for i := range count {
		at := dir + 2 + i*12
		if at+12 > int64(len(b)) {
			break
		}
		if order.Uint16(b[at:]) == 0x0112 {
			if v := int(order.Uint16(b[at+8:])); v >= 1 && v <= 8 {
				return v
			}
			break
		}
	}
	return 1
}

// orient turns and mirrors im as the EXIF orientation o says.
func orient(im image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return im
	}
	b := im.Bounds()
	w, h := b.Dx(), b.Dy()
	src := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(src, src.Rect, im, b.Min, draw.Src)
	size := src.Rect
	if o >= 5 {
		size = image.Rect(0, 0, h, w)
	}
	out := image.NewRGBA(size)
	for y := range h {
		for x := range w {
			dx, dy := x, y
			switch o {
			case 2:
				dx = w - 1 - x
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dy = h - 1 - y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			from, to := src.PixOffset(x, y), out.PixOffset(dx, dy)
			copy(out.Pix[to:to+4], src.Pix[from:from+4])
		}
	}
	return out
}
