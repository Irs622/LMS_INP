package course

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png" // register PNG decoder for thumbnail variants
	"io"
	"path/filepath"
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
var thumbnailWidths = []int{400, 800, 1200}

const (
	maxThumbnailDimension = 8000
	maxThumbnailPixels    = 40_000_000
	thumbnailJPEGQuality  = 80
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

// ThumbnailSrcSet builds the srcset for all generated variants.
func ThumbnailSrcSet(courseID int64, storageKey string) string {
	parts := make([]string, 0, len(thumbnailWidths))
	for _, w := range thumbnailWidths {
		parts = append(parts, fmt.Sprintf("%s %dw", ThumbnailURL(courseID, storageKey, w), w))
	}
	return strings.Join(parts, ", ")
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

// isWebPKey reports whether the original is WebP. The standard library
// cannot decode WebP and no heavy image dependency is added for it, so
// WebP originals are served as-is (still ETag/immutable-cached);
// PNG/JPEG uploads get resized JPEG variants.
func isWebPKey(storageKey string) bool {
	return strings.EqualFold(filepath.Ext(storageKey), ".webp")
}

// generateThumbnailVariants decodes the uploaded image once and writes
// every variant. A PNG/JPEG that fails to decode (or is absurdly
// large) is rejected as an invalid thumbnail: magic bytes alone are
// not proof of a real image. WebP is accepted without variants.
func generateThumbnailVariants(store *storage.LocalStore, storageKey string, data []byte) error {
	if isWebPKey(storageKey) {
		return nil
	}
	img, err := decodeThumbnail(data)
	if err != nil {
		return err
	}
	for _, w := range thumbnailWidths {
		variant, err := encodeResizedJPEG(img, w)
		if err != nil {
			return err
		}
		if variant == nil {
			continue // original already narrower than this variant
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
