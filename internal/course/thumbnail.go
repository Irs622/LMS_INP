package course

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png" // register PNG decoder for thumbnail variants
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/web"
)

// Thumbnail variant widths served to cards/detail. Originals (up to
// 2 MiB) are never sent to a 400px card again: variants are generated
// at upload time and, for thumbnails uploaded before variants existed,
// lazily on first request (backfill), then stored next to the original
// under a derived key. No schema change is needed because the variant
// key derives deterministically from the original storage key, which
// is random per upload.
// 200w exists for the landing showcase rows (96px display): without it
// the row downloaded the 400w file and the detail panel the 800w file
// of the same image.
var thumbnailWidths = []int{200, 400, 800, 1200}

const (
	maxThumbnailDimension = 8000
	maxThumbnailPixels    = 40_000_000
	thumbnailJPEGQuality  = 80

	// WebP originals are served as-is (no variants; see isWebPKey), so
	// their upload budget is the card's download budget: at most
	// 512 KiB and 1600px on either side — already generous for a
	// 1200px-max display slot, and WebP at that size is normally far
	// below the byte cap. PNG/JPEG keep the 2 MiB cap because resized
	// variants are what cards actually download.
	maxWebPBytes     = 512 << 10
	maxWebPDimension = 1600
)

// thumbnailVersion is the cache-busting token for a thumbnail: it
// changes whenever the underlying storage key changes (re-upload), so
// versioned URLs may be cached immutably.
func thumbnailVersion(storageKey string) string {
	sum := sha256.Sum256([]byte(storageKey))
	return hex.EncodeToString(sum[:6])
}

// ThumbnailURL builds a versioned thumbnail URL for one variant width
// (0 = original).
func ThumbnailURL(courseID int64, storageKey string, width int) string {
	url := fmt.Sprintf("/courses/%d/thumbnail?v=%s", courseID, thumbnailVersion(storageKey))
	if width > 0 {
		url += fmt.Sprintf("&w=%d", width)
	}
	return url
}

// thumbnailKeyWidthRe extracts the intrinsic (post-orientation,
// post-normalization) width encoded in new storage keys
// ("thumbnails/<rand>.w500.jpg"). Without it the render path cannot
// know whether a 800w/1200w candidate is real or an upscale lie: a
// 500px upload served at w=800 is still 500px wide.
var thumbnailKeyWidthRe = regexp.MustCompile(`\.w(\d+)\.[^.]+$`)

func thumbnailIntrinsicWidth(storageKey string) (int, bool) {
	m := thumbnailKeyWidthRe.FindStringSubmatch(storageKey)
	if m == nil {
		return 0, false
	}
	w, err := strconv.Atoi(m[1])
	return w, err == nil && w > 0
}

// ThumbnailSrcSet builds a srcset whose width descriptors are true:
// variants narrower than the intrinsic width, plus the intrinsic
// width itself (original) when it is within the variant range. WebP
// originals are served as-is, so they get exactly one honest
// candidate. Legacy keys without an encoded width keep the old
// 400/800/1200 advertisement (their variants are backfilled
// oriented/stripped on first request; descriptors may overstate).
func ThumbnailSrcSet(courseID int64, storageKey string) string {
	if isWebPKey(storageKey) {
		if w, ok := thumbnailIntrinsicWidth(storageKey); ok {
			return fmt.Sprintf("%s %dw", ThumbnailURL(courseID, storageKey, 0), w)
		}
		return ""
	}
	intrinsic, known := thumbnailIntrinsicWidth(storageKey)
	parts := make([]string, 0, len(thumbnailWidths)+1)
	for _, w := range thumbnailWidths {
		if known && w >= intrinsic {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %dw", ThumbnailURL(courseID, storageKey, w), w))
	}
	if known && intrinsic <= thumbnailWidths[len(thumbnailWidths)-1] {
		parts = append(parts, fmt.Sprintf("%s %dw", ThumbnailURL(courseID, storageKey, 0), intrinsic))
	}
	return strings.Join(parts, ", ")
}

// ThumbnailDisplayURL is the card/detail src: the 800w variant when it
// really exists, otherwise the original (never a second URL serving
// the same bytes as a srcset candidate).
func ThumbnailDisplayURL(courseID int64, storageKey string) string {
	if isWebPKey(storageKey) {
		return ThumbnailURL(courseID, storageKey, 0)
	}
	if w, ok := thumbnailIntrinsicWidth(storageKey); ok && w <= 800 {
		return ThumbnailURL(courseID, storageKey, 0)
	}
	return ThumbnailURL(courseID, storageKey, 800)
}

// fallbackImageWidths records the intrinsic widths of the bundled
// fallback course photos and their pre-generated resized variants
// (web/static/img/course-*-400.jpg etc.), so cards can srcset them too.
var fallbackImageWidths = map[string][]int{
	"/static/img/course-meal.jpg":         {400, 800, 960},
	"/static/img/course-ai.jpg":           {400, 800, 960},
	"/static/img/course-finance.jpg":      {400, 800, 960},
	"/static/img/course-operations.jpg":   {400, 566},
	"/static/img/course-presentation.jpg": {400, 580},
}

// fallbackImageSrcSet returns src (800w variant when present) and a
// srcset covering every generated width of a bundled fallback photo.
func fallbackImageSrcSet(assetPath string) (src, srcSet string) {
	widths := fallbackImageWidths[assetPath]
	if len(widths) == 0 {
		return web.AssetURL(assetPath), ""
	}
	base := strings.TrimSuffix(assetPath, ".jpg")
	original := widths[len(widths)-1]
	parts := make([]string, 0, len(widths))
	src = web.AssetURL(assetPath)
	for _, w := range widths {
		p := assetPath
		if w != original {
			p = fmt.Sprintf("%s-%d.jpg", base, w)
		}
		parts = append(parts, fmt.Sprintf("%s %dw", web.AssetURL(p), w))
		if w == 800 {
			src = web.AssetURL(p)
		}
	}
	return src, strings.Join(parts, ", ")
}

// variantKey derives the storage key of one resized variant.
func variantKey(storageKey string, width int) string {
	ext := filepath.Ext(storageKey)
	return strings.TrimSuffix(storageKey, ext) + fmt.Sprintf(".w%d.jpg", width)
}

// deleteThumbnailFiles removes the original and every variant.
func deleteThumbnailFiles(store *storage.LocalStore, storageKey string) error {
	var firstErr error
	for _, w := range thumbnailWidths {
		if err := store.Delete(variantKey(storageKey, w)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if err := store.Delete(storageKey); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// isWebPKey reports whether the original is WebP. Decision (Batch 4):
// the standard library cannot decode WebP, and the pure-Go decoders
// available would add a large dependency (plus cgo in some) solely to
// resize one optional upload format, so WebP originals are served
// as-is (still ETag/immutable-cached) under a strict upload budget
// (maxWebPBytes / maxWebPDimension, enforced from the RIFF header in
// validateWebPThumbnail). PNG/JPEG uploads get resized JPEG variants.
// Revisit if WebP uploads become common or a maintained lightweight
// decoder is adopted for other reasons.
func isWebPKey(storageKey string) bool {
	return strings.EqualFold(filepath.Ext(storageKey), ".webp")
}

// generateThumbnailVariants decodes the uploaded image once and writes
// every variant. A PNG/JPEG that fails to decode (or is absurdly
// large) is rejected as an invalid thumbnail: magic bytes alone are
// not proof of a real image. WebP is accepted without variants
// after its header passes the WebP upload budget.
func generateThumbnailVariants(store *storage.LocalStore, storageKey string, data []byte) error {
	if isWebPKey(storageKey) {
		return validateWebPThumbnail(data)
	}
	img, err := decodeThumbnail(data)
	if err != nil {
		return err
	}
	img = applyEXIFOrientation(img, jpegEXIFOrientation(data))
	for _, w := range thumbnailWidths {
		// Every width gets a re-encoded variant (capped at the
		// intrinsic width, never upscaled) so no served candidate is
		// the raw upload with its EXIF/GPS metadata or sideways
		// orientation. SrcSet descriptors stay honest via the width
		// encoded in the storage key.
		variant, err := encodeJPEGAtWidth(img, w)
		if err != nil {
			return err
		}
		if err := store.WriteKey(variantKey(storageKey, w), variant); err != nil {
			return fmt.Errorf("save thumbnail variant w%d: %w", w, err)
		}
	}
	return nil
}

// ensureThumbnailVariant returns the storage key to serve for a width:
// the variant when it exists, a freshly backfilled variant for legacy
// uploads, or the original when no variant can exist (WebP, or the
// original is narrower than the requested width).
func ensureThumbnailVariant(store *storage.LocalStore, storageKey string, width int) (string, error) {
	if width <= 0 || isWebPKey(storageKey) {
		return storageKey, nil
	}
	vk := variantKey(storageKey, width)
	if store.Exists(vk) {
		return vk, nil
	}
	// Backfill: decode the original and generate all variants at once
	// so the next sizes are already warm.
	f, err := store.Open(storageKey)
	if err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxThumbnailBytes+1))
	_ = f.Close()
	if err != nil {
		return "", fmt.Errorf("read thumbnail for backfill: %w", err)
	}
	if err := generateThumbnailVariants(store, storageKey, data); err != nil {
		// A legacy file that no longer decodes: serve the original
		// rather than breaking the card.
		return storageKey, nil
	}
	if store.Exists(vk) {
		return vk, nil
	}
	return storageKey, nil
}

func decodeThumbnail(data []byte) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, ErrInvalidThumbnail
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		cfg.Width > maxThumbnailDimension || cfg.Height > maxThumbnailDimension ||
		cfg.Width*cfg.Height > maxThumbnailPixels {
		return nil, ErrInvalidThumbnail
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrInvalidThumbnail
	}
	return img, nil
}

// encodeResizedJPEG downscales img to width (never upscales; returns
// nil when the original is already that narrow) and encodes JPEG.
// Transparency is composited on white, matching card backgrounds.
func encodeResizedJPEG(img image.Image, width int) ([]byte, error) {
	bounds := img.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	if srcW <= width {
		return nil, nil
	}
	dstH := srcH * width / srcW
	if dstH < 1 {
		dstH = 1
	}
	dst := resizeBilinear(img, width, dstH)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: thumbnailJPEGQuality}); err != nil {
		return nil, fmt.Errorf("encode thumbnail variant: %w", err)
	}
	return buf.Bytes(), nil
}

// encodeJPEGAtWidth encodes img as JPEG at min(width, intrinsic)
// width: downscale when wider, plain re-encode (metadata stripped,
// orientation already applied) when narrower.
func encodeJPEGAtWidth(img image.Image, width int) ([]byte, error) {
	bounds := img.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	if srcW > width {
		return encodeResizedJPEG(img, width)
	}
	dst := resizeBilinear(img, srcW, srcH)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: thumbnailJPEGQuality}); err != nil {
		return nil, fmt.Errorf("encode thumbnail variant: %w", err)
	}
	return buf.Bytes(), nil
}

// resizeBilinear is a small dependency-free bilinear downscaler.
// Thumbnail sizes are modest (<= 2 MiB uploads), so clarity beats a
// fancier filter; quality is well above what a 400px card can show.
func resizeBilinear(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	xRatio := float64(srcW) / float64(dstW)
	yRatio := float64(srcH) / float64(dstH)
	for y := 0; y < dstH; y++ {
		srcY := (float64(y)+0.5)*yRatio - 0.5
		y0 := int(srcY)
		if y0 < 0 {
			y0 = 0
		}
		y1 := y0 + 1
		if y1 >= srcH {
			y1 = srcH - 1
		}
		yWeight := srcY - float64(y0)
		if yWeight < 0 {
			yWeight = 0
		}
		if yWeight > 1 {
			yWeight = 1
		}
		for x := 0; x < dstW; x++ {
			srcX := (float64(x)+0.5)*xRatio - 0.5
			x0 := int(srcX)
			if x0 < 0 {
				x0 = 0
			}
			x1 := x0 + 1
			if x1 >= srcW {
				x1 = srcW - 1
			}
			xWeight := srcX - float64(x0)
			if xWeight < 0 {
				xWeight = 0
			}
			if xWeight > 1 {
				xWeight = 1
			}
			c00 := rgbaAt(src, sb.Min.X+x0, sb.Min.Y+y0)
			c10 := rgbaAt(src, sb.Min.X+x1, sb.Min.Y+y0)
			c01 := rgbaAt(src, sb.Min.X+x0, sb.Min.Y+y1)
			c11 := rgbaAt(src, sb.Min.X+x1, sb.Min.Y+y1)
			dst.SetRGBA(x, y, color.RGBA{
				R: bilinearChannel(c00.R, c10.R, c01.R, c11.R, xWeight, yWeight),
				G: bilinearChannel(c00.G, c10.G, c01.G, c11.G, xWeight, yWeight),
				B: bilinearChannel(c00.B, c10.B, c01.B, c11.B, xWeight, yWeight),
				A: 0xff,
			})
		}
	}
	return dst
}

// rgbaAt returns the pixel composited on white (JPEG has no alpha).
func rgbaAt(img image.Image, x, y int) color.RGBA {
	r, g, b, a := img.At(x, y).RGBA() // 16-bit premultiplied
	inv := uint32(0xffff) - a
	return color.RGBA{
		R: uint8((r + inv) >> 8),
		G: uint8((g + inv) >> 8),
		B: uint8((b + inv) >> 8),
		A: 0xff,
	}
}

func bilinearChannel(c00, c10, c01, c11 uint8, xw, yw float64) uint8 {
	top := float64(c00)*(1-xw) + float64(c10)*xw
	bottom := float64(c01)*(1-xw) + float64(c11)*xw
	v := top*(1-yw) + bottom*yw
	if v < 0 {
		v = 0
	}
	if v > 255 {
		v = 255
	}
	return uint8(v + 0.5)
}

// validateWebPThumbnail enforces the WebP upload budget from the RIFF
// container header alone (no decoder): the file must be a well-formed
// WebP chunk (VP8 lossy, VP8L lossless, or VP8X extended) whose canvas
// fits maxWebPDimension, and the whole file must fit maxWebPBytes.
// Anything unparseable is rejected like a fake PNG/JPEG.
func validateWebPThumbnail(data []byte) error {
	if len(data) > maxWebPBytes {
		return ErrInvalidThumbnail
	}
	w, h, ok := webPDimensions(data)
	if !ok || w <= 0 || h <= 0 || w > maxWebPDimension || h > maxWebPDimension {
		return ErrInvalidThumbnail
	}
	if webPAnimated(data) {
		return ErrInvalidThumbnail
	}
	return nil
}

// webPDimensions extracts canvas dimensions from a WebP header.
// Layout: "RIFF" <size:4> "WEBP" <fourcc:4> <chunk size:4> <payload>.
// VP8X payload: flags(1) reserved(3) width-1(3 LE) height-1(3 LE).
// VP8L payload: signature 0x2f(1), then width-1 and height-1 as two
// 14-bit little-endian fields. VP8 (lossy) payload: frame tag(3),
// start code 9d 01 2a(3), then width and height as 14-bit fields each
// preceded by 2 scale bits.
func webPDimensions(data []byte) (int, int, bool) {
	if len(data) < 21 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, false
	}
	le24 := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
	switch string(data[12:16]) {
	case "VP8X":
		if len(data) < 30 {
			return 0, 0, false
		}
		return le24(data[24:27]) + 1, le24(data[27:30]) + 1, true
	case "VP8L":
		if len(data) < 25 || data[20] != 0x2f {
			return 0, 0, false
		}
		bits := uint32(data[21]) | uint32(data[22])<<8 | uint32(data[23])<<16 | uint32(data[24])<<24
		return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1, true
	case "VP8 ":
		if len(data) < 30 || data[23] != 0x9d || data[24] != 0x01 || data[25] != 0x2a {
			return 0, 0, false
		}
		w := int(data[26]) | int(data[27]&0x3f)<<8
		h := int(data[28]) | int(data[29]&0x3f)<<8
		return w, h, true
	}
	return 0, 0, false
}

// maxStoredThumbnailWidth caps the normalized stored original: cards
// display at most 1200w, so keeping a 8000px original only wastes
// storage and download bytes when it is the intrinsic candidate.
const maxStoredThumbnailWidth = 1600

// prepareThumbnailUpload validates and normalizes an upload before it
// is stored, returning the bytes to store and the storage extension
// (which encodes the intrinsic width for honest srcset descriptors).
// PNG/JPEG become a metadata-stripped, EXIF-oriented JPEG capped at
// maxStoredThumbnailWidth; animated PNG/WebP are rejected (a moving
// thumbnail is never intended, and frame budgets cannot be verified
// from headers alone); WebP keeps its bytes minus EXIF/XMP chunks.
func prepareThumbnailUpload(ext string, data []byte) (stored []byte, storedExt string, err error) {
	if ext == ".webp" {
		if err := validateWebPThumbnail(data); err != nil {
			return nil, "", err
		}
		// Chunk structure must parse exactly, otherwise metadata
		// stripping could silently truncate the image.
		covered := 12
		for _, c := range webPChunks(data) {
			covered += c[2].(int)
		}
		if covered != len(data) {
			return nil, "", ErrInvalidThumbnail
		}
		w, _, _ := webPDimensions(data)
		return stripWebPMetadata(data), fmt.Sprintf(".w%d.webp", w), nil
	}
	if ext == ".png" && pngAnimated(data) {
		return nil, "", ErrInvalidThumbnail
	}
	img, err := decodeThumbnail(data)
	if err != nil {
		return nil, "", err
	}
	img = applyEXIFOrientation(img, jpegEXIFOrientation(data))
	if img.Bounds().Dx() > maxStoredThumbnailWidth {
		img = resizeBilinear(img, maxStoredThumbnailWidth,
			max(1, img.Bounds().Dy()*maxStoredThumbnailWidth/img.Bounds().Dx()))
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return nil, "", ErrInvalidThumbnail
	}
	return buf.Bytes(), fmt.Sprintf(".w%d.jpg", img.Bounds().Dx()), nil
}

// pngAnimated reports whether a PNG carries an acTL chunk (APNG)
// before the first IDAT.
func pngAnimated(data []byte) bool {
	if len(data) < 8 || string(data[1:4]) != "PNG" {
		return false
	}
	for off := 8; off+8 <= len(data); {
		size := int(binary.BigEndian.Uint32(data[off:]))
		typ := string(data[off+4 : off+8])
		if typ == "acTL" {
			return true
		}
		if typ == "IDAT" || size < 0 {
			return false
		}
		off += 12 + size
	}
	return false
}

// webPChunks iterates RIFF chunks: fourcc, payload offset, total size
// including header and padding.
func webPChunks(data []byte) [][3]any {
	var chunks [][3]any
	for off := 12; off+8 <= len(data); {
		size := int(binary.LittleEndian.Uint32(data[off+4:]))
		total := 8 + size + (size & 1)
		if size < 0 || off+total > len(data) {
			break
		}
		chunks = append(chunks, [3]any{string(data[off : off+4]), off, total})
		off += total
	}
	return chunks
}

func webPAnimated(data []byte) bool {
	for _, c := range webPChunks(data) {
		switch c[0].(string) {
		case "ANIM", "ANMF":
			return true
		case "VP8X":
			off := c[1].(int)
			if off+9 <= len(data) && data[off+8]&0x02 != 0 {
				return true
			}
		}
	}
	return false
}

// stripWebPMetadata removes EXIF/XMP chunks (GPS/camera metadata must
// not be republished) and clears their VP8X feature flags.
func stripWebPMetadata(data []byte) []byte {
	var out bytes.Buffer
	out.WriteString("RIFF")
	out.Write([]byte{0, 0, 0, 0}) // size patched below
	out.WriteString("WEBP")
	for _, c := range webPChunks(data) {
		typ, off, total := c[0].(string), c[1].(int), c[2].(int)
		if typ == "EXIF" || typ == "XMP " {
			continue
		}
		chunk := append([]byte{}, data[off:off+total]...)
		if typ == "VP8X" && len(chunk) > 8 {
			chunk[8] &^= 0x08 | 0x04 // EXIF | XMP flags
		}
		out.Write(chunk)
	}
	b := out.Bytes()
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	return b
}

// jpegEXIFOrientation extracts the EXIF orientation (1-8) from a JPEG
// APP1 segment, or 1 when absent/unparseable. Go's decoder ignores
// orientation, so phone photos would otherwise publish sideways in
// resized variants while browsers auto-orient the original.
func jpegEXIFOrientation(data []byte) int {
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
			return parseEXIFOrientation(seg[6:])
		}
		off += 2 + size
	}
	return 1
}

func parseEXIFOrientation(tiff []byte) int {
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

// applyEXIFOrientation returns img transformed to display orientation,
// composited on white like the other thumbnail paths.
func applyEXIFOrientation(img image.Image, orientation int) image.Image {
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
			dst.SetRGBA(x, y, rgbaAt(img, sb.Min.X+sx, sb.Min.Y+sy))
		}
	}
	return dst
}
