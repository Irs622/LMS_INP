package course

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestToSlug(t *testing.T) {
	cases := map[string]string{
		"MEAL Dasar 101":           "meal-dasar-101",
		"  Spasi   Berlebih  ":     "spasi-berlebih",
		"Kursus: AI & Data!":       "kursus-ai-data",
		"--tanda--hubung--":        "tanda-hubung",
		"Sudah-slug-123":           "sudah-slug-123",
		"!!!":                      "",
		"":                         "",
		"Pelatihan Kepemimpinan 🚀": "pelatihan-kepemimpinan",
	}
	for in, want := range cases {
		if got := toSlug(in); got != want {
			t.Errorf("toSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeAndValidate(t *testing.T) {
	t.Run("normalizes and derives slug from title", func(t *testing.T) {
		in := validCourseInput()
		in.Code = " meal-101 "
		in.Slug = ""
		in.Title = "  MEAL Dasar!  "
		out, score, err := normalizeAndValidate(in)
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if out.Code != "MEAL-101" || out.Slug != "meal-dasar" || out.Title != "MEAL Dasar!" {
			t.Errorf("normalized = %+v", out)
		}
		if score != nil {
			t.Errorf("score = %v, want nil when empty", *score)
		}
	})

	t.Run("min score bounds", func(t *testing.T) {
		for raw, wantErr := range map[string]bool{
			"0": false, "100": false, " 72.5 ": false,
			"-1": true, "100.1": true, "abc": true,
		} {
			in := validCourseInput()
			in.MinAssessmentScoreStr = raw
			_, score, err := normalizeAndValidate(in)
			if wantErr && !errors.Is(err, ErrValidation) {
				t.Errorf("score %q: err = %v, want ErrValidation", raw, err)
			}
			if !wantErr && (err != nil || score == nil) {
				t.Errorf("score %q: score=%v err=%v, want value", raw, score, err)
			}
		}
	})

	invalid := map[string]func(*SaveInput){
		"empty code":       func(in *SaveInput) { in.Code = " " },
		"empty title":      func(in *SaveInput) { in.Title = " "; in.Slug = "x" },
		"bad slug chars":   func(in *SaveInput) { in.Slug = "Meal_Dasar" },
		"slug leading -":   func(in *SaveInput) { in.Slug = "-meal" },
		"unknown status":   func(in *SaveInput) { in.Status = "live" },
		"unknown audience": func(in *SaveInput) { in.Audience = "public" },
		"unknown mode":     func(in *SaveInput) { in.EnrollmentMode = "open" },
		"overlong code":    func(in *SaveInput) { in.Code = strings.Repeat("A", 51) },
		"overlong slug":    func(in *SaveInput) { in.Slug = strings.Repeat("a", 101) },
		"overlong summary": func(in *SaveInput) { in.Summary = strings.Repeat("s", 501) },
		"all completion requirements off": func(in *SaveInput) {
			in.RequireMandatoryLessons = false
			in.RequireAssessments = false
			in.RequireAttendance = false
		},
	}
	for name, mutate := range invalid {
		t.Run(name, func(t *testing.T) {
			in := validCourseInput()
			mutate(&in)
			if _, _, err := normalizeAndValidate(in); !errors.Is(err, ErrValidation) {
				t.Errorf("err = %v, want ErrValidation", err)
			}
		})
	}
}

// Thumbnail acceptance is decided by magic bytes matching the extension, so
// a renamed executable or mismatched image cannot slip through.
func TestValidateImageMagic(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0x10, 'J', 'F', 'I', 'F', 0}
	webp := []byte("RIFF\x10\x00\x00\x00WEBPVP8 ")

	valid := []struct {
		name string
		data []byte
		ext  string
	}{
		{"thumb.png", png, ".png"},
		{"thumb.PNG", png, ".png"},
		{"thumb.jpg", jpeg, ".jpg"},
		{"thumb.jpeg", jpeg, ".jpg"},
		{"thumb.webp", webp, ".webp"},
	}
	for _, tc := range valid {
		if ext, err := validateImageMagic(tc.name, tc.data); err != nil || ext != tc.ext {
			t.Errorf("validateImageMagic(%q) = %q, %v; want %q", tc.name, ext, err, tc.ext)
		}
	}

	invalid := []struct {
		name string
		data []byte
	}{
		{"thumb.png", jpeg}, // extension/content mismatch
		{"thumb.jpg", png},
		{"thumb.webp", png},
		{"thumb.gif", []byte("GIF89a")},
		{"thumb.svg", []byte("<svg xmlns='http://www.w3.org/2000/svg'></svg>")},
		{"thumb.png", nil},
		{"thumb", png},
		{"thumb.png.exe", png},
	}
	for _, tc := range invalid {
		if _, err := validateImageMagic(tc.name, tc.data); !errors.Is(err, ErrInvalidThumbnail) {
			t.Errorf("validateImageMagic(%q, %d bytes): err = %v, want ErrInvalidThumbnail", tc.name, len(tc.data), err)
		}
	}
}

func TestFormatCourseShowcaseMeta(t *testing.T) {
	// Defaults for an empty showcase row.
	category, duration, hasCap, seats, seatLabel, summary, instructor, image, srcSet :=
		formatCourseShowcaseMeta(1, " ", "", "", 0, "", 0, 0, 0)
	if category != "Pelatihan INPARTNER" || duration != "Mandiri" || hasCap || seats != 0 ||
		seatLabel != "Kursus mandiri" || summary == "" || instructor != "Tim Praktisi INPARTNER" || image == "" {
		t.Errorf("defaults = %q %q %v %d %q %q %q %q", category, duration, hasCap, seats, seatLabel, summary, instructor, image)
	}

	// Capped schedule: remaining seats are shown and thumbnail wins.
	_, duration, hasCap, seats, seatLabel, _, _, image, srcSet =
		formatCourseShowcaseMeta(7, "MEAL", "Ringkasan", "thumbs/7.png", 12, "Budi", 2, 1, 5)
	if duration != "12 pelajaran" || !hasCap || seats != 5 || seatLabel != "5 kursi tersisa" || !strings.HasPrefix(image, "/courses/7/thumbnail?v=") || !strings.Contains(image, "&w=800") || !strings.Contains(srcSet, "400w") {
		t.Errorf("capped = %q %v %d %q %q", duration, hasCap, seats, seatLabel, image)
	}

	// Open schedule without a cap.
	_, _, hasCap, _, seatLabel, _, _, _, _ = formatCourseShowcaseMeta(2, "AI", "S", "", 3, "Ani", 1, 0, 0)
	if hasCap || seatLabel != "Kuota terbuka" {
		t.Errorf("open = hasCap %v seatLabel %q", hasCap, seatLabel)
	}
}

func TestMapCourseErrorStatus(t *testing.T) {
	cases := map[error]int{
		ErrForbidden:           http.StatusForbidden,
		ErrNotFound:            http.StatusNotFound,
		ErrDuplicateCodeOrSlug: http.StatusConflict,
		ErrValidation:          http.StatusUnprocessableEntity,
		ErrInvalidThumbnail:    http.StatusUnprocessableEntity,
		errors.New("boom"):     http.StatusInternalServerError,
	}
	for err, want := range cases {
		if got := mapCourseErrorStatus(err); got != want {
			t.Errorf("mapCourseErrorStatus(%v) = %d, want %d", err, got, want)
		}
	}
}
