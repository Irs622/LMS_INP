package user

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func makeTestPNG(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 40, G: 120, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestEncodeAvatarJPEGValidationErrors(t *testing.T) {
	t.Run("empty file", func(t *testing.T) {
		if _, err := encodeAvatarJPEG(nil); !errors.Is(err, ErrValidation) {
			t.Fatalf("err = %v, want ErrValidation", err)
		}
	})

	t.Run("oversized file", func(t *testing.T) {
		raw := make([]byte, MaxAvatarBytes+1)
		if _, err := encodeAvatarJPEG(raw); !errors.Is(err, ErrValidation) {
			t.Fatalf("err = %v, want ErrValidation", err)
		}
	})

	t.Run("unsupported format", func(t *testing.T) {
		if _, err := encodeAvatarJPEG([]byte("not an image file")); !errors.Is(err, ErrValidation) {
			t.Fatalf("err = %v, want ErrValidation", err)
		}
	})

	t.Run("fake png header", func(t *testing.T) {
		fake := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
		if _, err := encodeAvatarJPEG(fake); !errors.Is(err, ErrValidation) {
			t.Fatalf("err = %v, want ErrValidation", err)
		}
	})

	t.Run("over dimension png", func(t *testing.T) {
		// Minimal valid PNG signature + IHDR with width 5000 > maxAvatarDimension.
		raw := makeTestPNG(t, 16, 16, color.NRGBA{R: 10, G: 20, B: 30, A: 255})
		binary.BigEndian.PutUint32(raw[16:20], 5000)
		if _, err := encodeAvatarJPEG(raw); !errors.Is(err, ErrValidation) {
			t.Fatalf("err = %v, want ErrValidation", err)
		}
	})
}

func TestEncodeAvatarJPEGResizesCropsAndFlattensAlpha(t *testing.T) {
	t.Run("non-square jpeg resized to 256x256 and strips EXIF", func(t *testing.T) {
		raw := makeTestJPEG(t, 400, 200)
		exif := []byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x01\x00\x00\x00\x00\x00\x00")
		segLen := len(exif) + 2
		withEXIF := append([]byte{}, raw[:2]...)
		withEXIF = append(withEXIF, 0xff, 0xe1, byte(segLen>>8), byte(segLen))
		withEXIF = append(withEXIF, exif...)
		withEXIF = append(withEXIF, raw[2:]...)

		out, err := encodeAvatarJPEG(withEXIF)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("decode output config: %v", err)
		}
		if format != "jpeg" || cfg.Width != avatarTargetSize || cfg.Height != avatarTargetSize {
			t.Fatalf("got %s %dx%d, want jpeg %dx%d", format, cfg.Width, cfg.Height, avatarTargetSize, avatarTargetSize)
		}
		if bytes.Contains(out, []byte("Exif")) {
			t.Fatal("output avatar still contains EXIF metadata")
		}
	})

	t.Run("transparent png flattened onto white background", func(t *testing.T) {
		raw := makeTestPNG(t, 100, 150, color.NRGBA{R: 0, G: 0, B: 0, A: 0})
		out, err := encodeAvatarJPEG(raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		img, err := jpeg.Decode(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("decode jpeg output: %v", err)
		}
		if img.Bounds().Dx() != avatarTargetSize || img.Bounds().Dy() != avatarTargetSize {
			t.Fatalf("got %dx%d, want %dx%d", img.Bounds().Dx(), img.Bounds().Dy(), avatarTargetSize, avatarTargetSize)
		}
		r, g, b, _ := img.At(avatarTargetSize/2, avatarTargetSize/2).RGBA()
		if r>>8 < 250 || g>>8 < 250 || b>>8 < 250 {
			t.Fatalf("center pixel = (%d,%d,%d), want white background", r>>8, g>>8, b>>8)
		}
	})
}
