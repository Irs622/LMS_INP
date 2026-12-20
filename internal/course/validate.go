package course

import (
	"fmt"
	"inpartner-lms/internal/validate"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
)

func normalizeAndValidate(in SaveInput) (SaveInput, *float64, error) {
	out := in
	out.Code = strings.ToUpper(strings.TrimSpace(in.Code))
	out.Slug = strings.ToLower(strings.TrimSpace(in.Slug))
	out.Title = strings.TrimSpace(in.Title)
	out.Summary = strings.TrimSpace(in.Summary)
	out.Description = strings.TrimSpace(in.Description)

	if out.Code == "" {
		return out, nil, fmt.Errorf("%w: kode kursus wajib diisi", ErrValidation)
	}
	if out.Slug == "" {
		out.Slug = toSlug(out.Title)
	}
	if !slugRegex.MatchString(out.Slug) {
		return out, nil, fmt.Errorf("%w: slug hanya boleh berisi huruf kecil, angka, dan tanda hubung (-)", ErrValidation)
	}
	if out.Title == "" {
		return out, nil, fmt.Errorf("%w: judul kursus wajib diisi", ErrValidation)
	}
	for _, chk := range []error{
		validate.MaxLen("kode kursus", out.Code, 50),
		validate.MaxLen("slug kursus", out.Slug, 100),
		validate.MaxLen("judul kursus", out.Title, 200),
		validate.MaxLen("ringkasan kursus", out.Summary, 500),
		validate.MaxLen("deskripsi kursus", out.Description, 10000),
	} {
		if chk != nil {
			return out, nil, fmt.Errorf("%w: %s", ErrValidation, chk.Error())
		}
	}
	if out.Status != "draft" && out.Status != "published" && out.Status != "archived" {
		return out, nil, fmt.Errorf("%w: status kursus tidak valid", ErrValidation)
	}
	if out.Audience != "all" && out.Audience != "internal_only" {
		return out, nil, fmt.Errorf("%w: visibilitas kursus tidak valid", ErrValidation)
	}
	if !out.RequireMandatoryLessons && !out.RequireAssessments && !out.RequireAttendance {
		return out, nil, fmt.Errorf("%w: minimal satu syarat kelulusan harus aktif (pelajaran wajib, asesmen, atau kehadiran); kursus tanpa syarat tidak dapat menerbitkan sertifikat", ErrValidation)
	}
	if out.EnrollmentMode != "admin_only" && out.EnrollmentMode != "self_enroll" {
		return out, nil, fmt.Errorf("%w: mode enrollment tidak valid", ErrValidation)
	}

	var minScore *float64
	scoreStr := strings.TrimSpace(in.MinAssessmentScoreStr)
	if scoreStr != "" {
		val, err := strconv.ParseFloat(scoreStr, 64)
		if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || val > 100 {
			return out, nil, fmt.Errorf("%w: nilai minimum kelulusan harus antara 0 hingga 100", ErrValidation)
		}
		minScore = &val
	}
	return out, minScore, nil
}

func toSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func validateImageMagic(filename string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", ErrInvalidThumbnail
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	detected := http.DetectContentType(data)

	switch ext {
	case ".png":
		if detected != "image/png" {
			return "", ErrInvalidThumbnail
		}
		return ".png", nil
	case ".jpg", ".jpeg":
		if detected != "image/jpeg" {
			return "", ErrInvalidThumbnail
		}
		return ".jpg", nil
	case ".webp":
		if detected != "image/webp" {
			return "", ErrInvalidThumbnail
		}
		return ".webp", nil
	default:
		return "", ErrInvalidThumbnail
	}
}
