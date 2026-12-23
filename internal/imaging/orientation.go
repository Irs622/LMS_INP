// Package imaging holds the image helpers shared by every upload path
// (course thumbnails, lesson materials, profile avatars). Re-encoding strips
// EXIF, so the orientation must be applied to the pixels first or phone
// photos end up sideways.
package imaging

import (
	"encoding/binary"
	"image"
	"image/color"
)

// RGBAAt returns the pixel composited on white (JPEG has no alpha).
func RGBAAt(img image.Image, x, y int) color.RGBA {
	r, g, b, a := img.At(x, y).RGBA() // 16-bit premultiplied
	inv := uint32(0xffff) - a
	return color.RGBA{
		R: uint8((r + inv) >> 8),
		G: uint8((g + inv) >> 8),
		B: uint8((b + inv) >> 8),
		A: 0xff,
	}
}

// JPEGOrientation extracts the EXIF orientation (1-8) from a JPEG
// APP1 segment, or 1 when absent/unparseable. Go's decoder ignores
// orientation, so phone photos would otherwise publish sideways in
// resized variants while browsers auto-orient the original.
func JPEGOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		return 1
	}
	for off := 2; off+4 <= len(data); {
		if data[off] != 0xff {
			return 1
		}
		marker := data[off+1]
		if marker == 0xda || marker == 0xd9 { // SOS / EOI
			return 1
		}
		size := int(binary.BigEndian.Uint16(data[off+2:]))
		if size < 2 || off+2+size > len(data) {
			return 1
		}
		seg := data[off+4 : off+2+size]
		if marker == 0xe1 && len(seg) > 14 && string(seg[:6]) == "Exif\x00\x00" {
			return parseOrientation(seg[6:])
		}
		off += 2 + size
	}
	return 1
}

func parseOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder = binary.BigEndian
	if string(tiff[:2]) == "II" {
		order = binary.LittleEndian
	} else if string(tiff[:2]) != "MM" {
		return 1
	}
	if order.Uint16(tiff[2:]) != 42 {
		return 1
	}
	ifd := int(order.Uint32(tiff[4:]))
	if ifd+2 > len(tiff) {
		return 1
	}
	count := int(order.Uint16(tiff[ifd:]))
	for i := 0; i < count; i++ {
		entry := ifd + 2 + i*12
		if entry+12 > len(tiff) {
			return 1
		}
		if order.Uint16(tiff[entry:]) == 0x0112 { // Orientation
			if v := int(order.Uint16(tiff[entry+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
	}
	return 1
}

// ApplyOrientation returns img transformed to display orientation,
// composited on white like the other thumbnail paths.
func ApplyOrientation(img image.Image, orientation int) image.Image {
	if orientation <= 1 || orientation > 8 {
		return img
	}
	sb := img.Bounds()
	w, h := sb.Dx(), sb.Dy()
	dw, dh := w, h
	if orientation >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			var sx, sy int
			switch orientation {
			case 2:
				sx, sy = w-1-x, y
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sx, sy = x, h-1-y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			dst.SetRGBA(x, y, RGBAAt(img, sb.Min.X+sx, sb.Min.Y+sy))
		}
	}
	return dst
}
