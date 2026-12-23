package course

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"inpartner-lms/internal/imaging"
	"inpartner-lms/internal/storage"
)

func makePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 0xff})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestThumbnailVariantsGeneratedAndBackfilled(t *testing.T) {
	store, err := storage.NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data := makePNG(t, 1600, 900)
	key, _, err := store.Save(storage.BucketThumbnails, ".png", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	// Upload path generates every variant.
	if err := generateThumbnailVariants(store, key, data); err != nil {
		t.Fatal(err)
	}
	for _, w := range thumbnailWidths {
		vk := variantKey(key, w)
		f, err := store.Open(vk)
		if err != nil {
			t.Fatalf("variant w%d missing: %v", w, err)
		}
		cfg, format, err := image.DecodeConfig(f)
		_ = f.Close()
		if err != nil || format != "jpeg" || cfg.Width != w {
			t.Fatalf("variant w%d = format %q width %d err %v", w, format, cfg.Width, err)
		}
	}

	// Legacy upload without variants backfills on first request.
	legacyKey, _, err := store.Save(storage.BucketThumbnails, ".png", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	serveKey, err := ensureThumbnailVariant(store, legacyKey, 400)
	if err != nil {
		t.Fatal(err)
	}
	if serveKey != variantKey(legacyKey, 400) || !store.Exists(variantKey(legacyKey, 1200)) {
		t.Fatalf("backfill serveKey=%q, w1200 exists=%v", serveKey, store.Exists(variantKey(legacyKey, 1200)))
	}

	// Narrow original: variants are re-encoded at intrinsic width
	// (metadata stripped, never upscaled), so no candidate is the raw
	// upload; srcset honesty comes from the encoded key width.
	small := makePNG(t, 300, 200)
	smallKey, _, err := store.Save(storage.BucketThumbnails, ".w300.jpg", bytes.NewReader(small))
	if err != nil {
		t.Fatal(err)
	}
	if err := generateThumbnailVariants(store, smallKey, small); err != nil {
		t.Fatal(err)
	}
	f, err := store.Open(variantKey(smallKey, 400))
	if err != nil {
		t.Fatalf("narrow variant missing: %v", err)
	}
	cfg, _, err := image.DecodeConfig(f)
	_ = f.Close()
	if err != nil || cfg.Width != 300 {
		t.Fatalf("narrow variant width = %d err %v, want 300 (no upscale)", cfg.Width, err)
	}
	if got, _ := ensureThumbnailVariant(store, smallKey, 400); got != variantKey(smallKey, 400) {
		t.Fatalf("narrow serveKey = %q, want re-encoded variant", got)
	}

	// Deleting removes original + variants.
	if err := deleteThumbnailFiles(store, key); err != nil {
		t.Fatal(err)
	}
	if store.Exists(key) || store.Exists(variantKey(key, 400)) {
		t.Fatal("thumbnail files remain after delete")
	}
}

func TestThumbnailRejectsFakeImageAndSkipsWebP(t *testing.T) {
	store, err := storage.NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fake := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
	key, _, _ := store.Save(storage.BucketThumbnails, ".png", bytes.NewReader(fake))
	if err := generateThumbnailVariants(store, key, fake); err != ErrInvalidThumbnail {
		t.Fatalf("fake PNG err = %v, want ErrInvalidThumbnail", err)
	}

	// WebP within budget is accepted without variants and served as-is;
	// fake, oversized, or over-dimension WebP is rejected at upload
	// because the original is what cards download (no resize path).
	webp := makeWebPHeader("VP8X", 1200, 675)
	webpKey, _, _ := store.Save(storage.BucketThumbnails, ".webp", bytes.NewReader(webp))
	if err := generateThumbnailVariants(store, webpKey, webp); err != nil {
		t.Fatalf("webp within budget must be accepted: %v", err)
	}
	if got, _ := ensureThumbnailVariant(store, webpKey, 400); got != webpKey {
		t.Fatalf("webp serveKey = %q, want original", got)
	}
	for name, data := range map[string][]byte{
		"fake":           []byte("RIFFxxxxWEBP"),
		"over-dimension": makeWebPHeader("VP8X", 4000, 2000),
		"over-height":    makeWebPHeader("VP8L", 800, 2000),
		"oversized":      append(makeWebPHeader("VP8 ", 1200, 675), bytes.Repeat([]byte{0}, maxWebPBytes)...),
	} {
		if err := validateWebPThumbnail(data); err != ErrInvalidThumbnail {
			t.Errorf("webp %s err = %v, want ErrInvalidThumbnail", name, err)
		}
	}
	for _, fourcc := range []string{"VP8X", "VP8L", "VP8 "} {
		w, h, ok := webPDimensions(makeWebPHeader(fourcc, 1024, 576))
		if !ok || w != 1024 || h != 576 {
			t.Errorf("webPDimensions(%s) = %dx%d ok=%v, want 1024x576", fourcc, w, h, ok)
		}
	}
}

// makeWebPHeader builds a minimal RIFF/WebP header with the given canvas
// size for one chunk type; payload beyond the header is not needed by
// the dimension parser.
func makeWebPHeader(fourcc string, w, h int) []byte {
	data := make([]byte, 30)
	copy(data[0:4], "RIFF")
	copy(data[8:12], "WEBP")
	copy(data[12:16], fourcc)
	switch fourcc {
	case "VP8X":
		w-- // stored minus one, 24-bit LE at 24/27
		h--
		data[24], data[25], data[26] = byte(w), byte(w>>8), byte(w>>16)
		data[27], data[28], data[29] = byte(h), byte(h>>8), byte(h>>16)
	case "VP8L":
		data[20] = 0x2f
		bits := uint32(w-1) | uint32(h-1)<<14
		data[21], data[22], data[23], data[24] = byte(bits), byte(bits>>8), byte(bits>>16), byte(bits>>24)
	case "VP8 ":
		data[23], data[24], data[25] = 0x9d, 0x01, 0x2a
		data[26], data[27] = byte(w), byte(w>>8)&0x3f
		data[28], data[29] = byte(h), byte(h>>8)&0x3f
	}
	return data
}

func TestThumbnailURLAndSrcSetVersioned(t *testing.T) {
	url := ThumbnailURL(7, "thumbnails/abc.png", 400)
	if !strings.HasPrefix(url, "/courses/7/thumbnail?v=") || !strings.HasSuffix(url, "&w=400") {
		t.Fatalf("url = %q", url)
	}
	if ThumbnailURL(7, "thumbnails/abc.png", 400) != url {
		t.Fatal("version token not deterministic")
	}
	if ThumbnailURL(7, "thumbnails/xyz.png", 400) == url {
		t.Fatal("version token does not change with storage key")
	}
	srcSet := ThumbnailSrcSet(7, "thumbnails/abc.png")
	for _, want := range []string{"400w", "800w", "1200w"} {
		if !strings.Contains(srcSet, want) {
			t.Fatalf("srcset %q missing %s", srcSet, want)
		}
	}

	// JPEG originals resize too.
	img := image.NewRGBA(image.Rect(0, 0, 900, 500))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeThumbnail(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	variant, err := encodeResizedJPEG(decoded, 400)
	if err != nil || len(variant) == 0 {
		t.Fatalf("jpeg variant len=%d err=%v", len(variant), err)
	}
	if none, _ := encodeResizedJPEG(decoded, 1200); none != nil {
		t.Fatal("upscale variant must be nil")
	}
}

func TestFallbackImageSrcSet(t *testing.T) {
	src, srcSet := fallbackImageSrcSet("/static/img/course-meal.jpg")
	if !strings.Contains(src, "course-meal-800.jpg?v=") {
		t.Fatalf("fallback src = %q, want 800w variant", src)
	}
	for _, want := range []string{"course-meal-400.jpg", "400w", "800w", "960w"} {
		if !strings.Contains(srcSet, want) {
			t.Fatalf("fallback srcset %q missing %s", srcSet, want)
		}
	}
	src, srcSet = fallbackImageSrcSet("/static/img/course-operations.jpg")
	if !strings.Contains(srcSet, "566w") || strings.Contains(srcSet, "800w") {
		t.Fatalf("operations srcset = %q", srcSet)
	}
	_ = src
}

func TestThumbnailSrcSetHonestWidths(t *testing.T) {
	cases := []struct {
		key  string
		want []string
		not  []string
	}{
		{"thumbnails/a.w500.jpg", []string{"w=400 400w", " 500w"}, []string{"800w", "1200w"}},
		{"thumbnails/a.w300.jpg", []string{"200w", " 300w"}, []string{"400w", "800w"}},
		{"thumbnails/a.w1600.jpg", []string{"400w", "800w", "1200w"}, []string{"1600w"}},
		{"thumbnails/a.w900.webp", []string{" 900w"}, []string{"400w", "800w", "1200w"}},
		{"thumbnails/legacy.jpg", []string{"400w", "800w", "1200w"}, nil},
	}
	for _, tc := range cases {
		got := ThumbnailSrcSet(7, tc.key)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("srcset %q missing %q", got, want)
			}
		}
		for _, not := range tc.not {
			if strings.Contains(got, not) {
				t.Errorf("srcset %q must not advertise %q", got, not)
			}
		}
	}
	if got := ThumbnailDisplayURL(7, "thumbnails/a.w500.jpg"); strings.Contains(got, "w=800") {
		t.Errorf("display URL for 500px original = %q, must be the original", got)
	}
	if got := ThumbnailDisplayURL(7, "thumbnails/a.w1600.jpg"); !strings.Contains(got, "w=800") {
		t.Errorf("display URL for 1600px original = %q, want w=800 variant", got)
	}
}

func TestPrepareThumbnailUploadEXIFOrientation(t *testing.T) {
	// 200x100 JPEG with EXIF orientation 6 (rotate 90 CW): stored
	// image must be 100x200 with no EXIF left.
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	exif := []byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	segLen := len(exif) + 2
	withEXIF := append([]byte{}, raw[:2]...)
	withEXIF = append(withEXIF, 0xff, 0xe1, byte(segLen>>8), byte(segLen))
	withEXIF = append(withEXIF, exif...)
	withEXIF = append(withEXIF, raw[2:]...)
	if got := imaging.JPEGOrientation(withEXIF); got != 6 {
		t.Fatalf("orientation = %d, want 6", got)
	}
	stored, ext, err := prepareThumbnailUpload(".jpg", withEXIF)
	if err != nil {
		t.Fatal(err)
	}
	if ext != ".w100.jpg" {
		t.Fatalf("stored ext = %q, want .w100.jpg", ext)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(stored))
	if err != nil || cfg.Width != 100 || cfg.Height != 200 {
		t.Fatalf("stored dims = %dx%d err %v, want 100x200", cfg.Width, cfg.Height, err)
	}
	if bytes.Contains(stored, []byte("Exif")) {
		t.Fatal("stored thumbnail still carries EXIF")
	}
}

func TestPrepareThumbnailUploadRejectsAnimated(t *testing.T) {
	// APNG: acTL chunk right after IHDR.
	pngData := makePNG(t, 100, 50)
	ihdrEnd := 8 + 12 + 13
	actl := []byte{0, 0, 0, 8, 'a', 'c', 'T', 'L', 0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0}
	apng := append(append(append([]byte{}, pngData[:ihdrEnd]...), actl...), pngData[ihdrEnd:]...)
	if _, _, err := prepareThumbnailUpload(".png", apng); err != ErrInvalidThumbnail {
		t.Fatalf("APNG err = %v, want ErrInvalidThumbnail", err)
	}
	// Animated WebP: VP8X animation flag.
	webp := makeWebPHeader("VP8X", 800, 450)
	webp[16] = 10 // VP8X payload size
	webp[20] |= 0x02
	if _, _, err := prepareThumbnailUpload(".webp", webp); err != ErrInvalidThumbnail {
		t.Fatalf("animated WebP err = %v, want ErrInvalidThumbnail", err)
	}
	// WebP EXIF chunk is stripped, dimensions/key width preserved.
	webp = makeWebPHeader("VP8X", 800, 450)
	webp[16] = 10
	webp[20] |= 0x08
	exifChunk := []byte("EXIF\x08\x00\x00\x00GPSDATA!")
	webp = append(webp, exifChunk...)
	binary.LittleEndian.PutUint32(webp[4:], uint32(len(webp)-8))
	stored, ext, err := prepareThumbnailUpload(".webp", webp)
	if err != nil {
		t.Fatal(err)
	}
	if ext != ".w800.webp" || bytes.Contains(stored, []byte("GPSDATA")) || stored[20]&0x08 != 0 {
		t.Fatalf("webp strip: ext=%q stored=%q flags=%b", ext, stored, stored[20])
	}
}
