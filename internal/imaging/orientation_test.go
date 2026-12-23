package imaging

import (
	"image"
	"image/color"
	"testing"
)

func TestApplyOrientationRotatesPixels(t *testing.T) {
	red := color.RGBA{R: 255, A: 255}
	src := image.NewRGBA(image.Rect(0, 0, 4, 2))
	src.SetRGBA(0, 0, red) // stored top-left

	if got := ApplyOrientation(src, 1); got != image.Image(src) {
		t.Fatal("orientation 1 must return the image unchanged")
	}
	// 6 = rotate 90 degrees clockwise for display: top-left goes to top-right.
	got := ApplyOrientation(src, 6)
	if b := got.Bounds(); b.Dx() != 2 || b.Dy() != 4 {
		t.Fatalf("bounds = %v, want 2x4", b)
	}
	if c := RGBAAt(got, 1, 0); c != red {
		t.Fatalf("top-right = %v, want red", c)
	}
}

func TestJPEGOrientationIgnoresOtherData(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("\x89PNG\r\n"), {0xff, 0xd8, 0xff, 0xe1, 0xff}} {
		if got := JPEGOrientation(data); got != 1 {
			t.Errorf("JPEGOrientation(%q) = %d, want 1", data, got)
		}
	}
}
