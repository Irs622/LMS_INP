package web

import "strings"

var allowedErrorBanners = map[string]string{
	"enroll_conflict":  "Pendaftaran tidak dapat diproses karena konflik status atau kapasitas kursus.",
	"already_enrolled": "Anda sudah terdaftar pada kursus ini.",
	"enroll_full":      "Kuota jadwal pelatihan ini sudah penuh.",
	"forbidden":        "Anda tidak memiliki akses untuk melakukan tindakan tersebut.",
	"invalid_request":  "Permintaan tidak valid.",
}

// AllowedErrorBanner maps an allowlisted error code from a redirect query
// parameter (?err=<code>) to a fixed server-controlled message. Arbitrary
// free-text values are discarded to prevent banner content spoofing.
func AllowedErrorBanner(code string) string {
	return allowedErrorBanners[strings.TrimSpace(code)]
}
