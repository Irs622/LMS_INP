package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

const (
	anonCSRFCookieName           = "inpartner_csrf"
	anonCSRFCookieNameProd       = "__Host-inpartner_csrf"
	maxFormBodyBytes       int64 = 1 << 20  // 1 MiB for regular forms and non-upload multipart
	maxMultipartBodyBytes  int64 = 52 << 20 // 52 MiB: lesson-material upload route only (50 MiB cap + overhead)
	maxThumbnailBodyBytes  int64 = 3 << 20  // 3 MiB: course-thumbnail route only (2 MiB cap + overhead)
	maxAvatarBodyBytes     int64 = 3 << 20  // 3 MiB: profile-avatar route only (2 MiB cap + overhead)
	maxMultipartMemory     int64 = 8 << 20  // 8 MiB RAM buffer before spilling to temp files
)

// UploadAuthorizer decides, BEFORE a large multipart body is parsed
// (spooled to temp files), whether the principal may upload to the target
// of this specific request (per-course authorization, not just role).
// Returning false rejects without spooling. Nil falls back to role checks.
type UploadAuthorizer func(r *http.Request, p *Principal) bool

// CSRFMiddleware enforces Go CrossOriginProtection plus per-session / double-submit synchronizer tokens.
func CSRFMiddleware(isProd bool, uploadAuthorizer ...UploadAuthorizer) func(http.Handler) http.Handler {
	var authorizeUpload UploadAuthorizer
	if len(uploadAuthorizer) > 0 {
		authorizeUpload = uploadAuthorizer[0]
	}
	crossOrigin := http.NewCrossOriginProtection()

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The read-only JSON API lives outside CSRF: it only serves GET
			// and answers other methods with 405 JSON itself.
			if strings.HasPrefix(r.URL.Path, "/api/") {
				next.ServeHTTP(w, r)
				return
			}
			isSafe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions

			if !isSafe {
				if err := crossOrigin.Check(r); err != nil {
					Render(w, r, http.StatusForbidden, ErrorPage("403: Permintaan Ditolak", "Permintaan lintas situs (cross-origin) tidak diizinkan.", "/"))
					return
				}
			}

			principal := PrincipalFromContext(r.Context())
			var expectedToken string

			if principal != nil && principal.CSRFToken != "" {
				expectedToken = principal.CSRFToken
			} else {
				cookie, err := r.Cookie(anonCSRFCookieNameFor(isProd))
				if err == nil && len(cookie.Value) >= 32 {
					expectedToken = cookie.Value
				} else if isSafe {
					generated, genErr := generateRandomHex(32)
					if genErr != nil {
						http.Error(w, "kesalahan internal", http.StatusInternalServerError)
						return
					}
					expectedToken = generated
					http.SetCookie(w, &http.Cookie{
						Name:     anonCSRFCookieNameFor(isProd),
						Value:    expectedToken,
						Path:     "/",
						HttpOnly: true,
						SameSite: http.SameSiteLaxMode,
						Secure:   isProd,
					})
				}
			}

			if !isSafe {
				// Cap the body before any parsing and regardless of where the
				// CSRF token arrives from. Previously a header token skipped
				// MaxBytesReader entirely, while a form token on any route
				// allowed a 52 MiB multipart parse before authorization.
				limit := bodyLimitForRequest(r)
				if r.ContentLength > limit {
					Render(w, r, http.StatusRequestEntityTooLarge, ErrorPage("413: Ukuran Permintaan Terlalu Besar", "Ukuran berkas atau formulir yang dikirim melebihi batas maksimum server.", r.URL.Path))
					return
				}
				if r.Body != nil {
					r.Body = http.MaxBytesReader(w, r.Body, limit)
				}

				submitted := r.Header.Get("X-CSRF-Token")
				if submitted == "" {
					if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
						// Only parse a large upload body to find the form token
						// when the principal could plausibly use that route;
						// everyone else is rejected without spooling temp files.
						if limit <= maxFormBodyBytes || mayUseLargeUploadRoute(principal, r, authorizeUpload) {
							if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
								var maxErr *http.MaxBytesError
								if errors.As(err, &maxErr) {
									Render(w, r, http.StatusRequestEntityTooLarge, ErrorPage("413: Ukuran Permintaan Terlalu Besar", "Ukuran berkas atau formulir yang dikirim melebihi batas maksimum server.", r.URL.Path))
									return
								}
							} else {
								submitted = r.FormValue("csrf_token")
							}
						}
					} else {
						if err := r.ParseForm(); err != nil {
							var maxErr *http.MaxBytesError
							if errors.As(err, &maxErr) {
								Render(w, r, http.StatusRequestEntityTooLarge, ErrorPage("413: Ukuran Permintaan Terlalu Besar", "Ukuran berkas atau formulir yang dikirim melebihi batas maksimum server.", r.URL.Path))
								return
							}
						} else {
							submitted = r.FormValue("csrf_token")
						}
					}
				}
				if !tokensEqual(expectedToken, submitted) {
					Render(w, r, http.StatusForbidden, ErrorPage("403: Token Keamanan Tidak Valid", "Sesi formulir Anda telah kedaluwarsa atau token CSRF tidak valid. Muat ulang halaman lalu coba kembali.", r.URL.Path))
					return
				}
			}

			defer func() {
				if r.MultipartForm != nil {
					_ = r.MultipartForm.RemoveAll()
				}
			}()

			ctx := WithCSRFToken(r.Context(), expectedToken)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// bodyLimitForRequest returns the maximum request-body size for a mutating
// request. Only the two legitimate multipart upload routes get a large limit;
// every other route, multipart or not, is capped at the regular form size.
func bodyLimitForRequest(r *http.Request) int64 {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		return maxFormBodyBytes
	}
	if isLessonMaterialUploadPath(r.URL.Path) {
		return maxMultipartBodyBytes
	}
	if isCourseThumbnailPath(r.URL.Path) {
		return maxThumbnailBodyBytes
	}
	if isProfileAvatarPath(r.URL.Path) {
		return maxAvatarBodyBytes
	}
	return maxFormBodyBytes
}

// mayUseLargeUploadRoute reports whether the principal holds a role that the
// target upload route requires, mirroring the route-group RBAC so a large
// multipart body is never parsed for users who would be rejected anyway.
func mayUseLargeUploadRoute(p *Principal, r *http.Request, authorize UploadAuthorizer) bool {
	if isLessonMaterialUploadPath(r.URL.Path) {
		if !p.HasAnyRole(RoleSuperAdmin, RoleLearningAdmin, RoleInstructor) {
			return false
		}
		// Per-course authorization before spooling up to 52 MiB: an
		// instructor assigned to a different course gets rejected
		// without the body ever hitting disk.
		if authorize != nil {
			return authorize(r, p)
		}
		return true
	}
	if isCourseThumbnailPath(r.URL.Path) {
		return p.HasAnyRole(RoleSuperAdmin, RoleLearningAdmin)
	}
	if isProfileAvatarPath(r.URL.Path) {
		return p != nil
	}
	return false
}

// isProfileAvatarPath matches POST /profile/avatar.
func isProfileAvatarPath(path string) bool {
	return path == "/profile/avatar"
}

// isLessonMaterialUploadPath matches POST /manage/lessons/{lessonID}/materials.
func isLessonMaterialUploadPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/manage/lessons/")
	if !ok {
		return false
	}
	id, ok := strings.CutSuffix(rest, "/materials")
	return ok && isNumericPathSegment(id)
}

// isCourseThumbnailPath matches POST /admin/courses/{id} (course update with
// optional thumbnail upload).
func isCourseThumbnailPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/admin/courses/")
	if !ok {
		return false
	}
	return isNumericPathSegment(rest)
}

func isNumericPathSegment(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// CSRFHeaderJSON returns a JSON object string suitable for HTMX hx-headers on <body>.
func CSRFHeaderJSON(ctx context.Context) string {
	tok := CSRFTokenFromContext(ctx)
	if tok == "" {
		return "{}"
	}
	b, err := json.Marshal(map[string]string{"X-CSRF-Token": tok})
	if err != nil {
		return "{}"
	}
	return string(b)
}

func tokensEqual(expected, actual string) bool {
	if expected == "" || actual == "" || len(expected) != len(actual) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) == 1
}

func generateRandomHex(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// anonCSRFCookieNameFor uses the __Host- prefix in production (Secure,
// Path=/, no Domain — all already set) so a sibling subdomain cannot
// toss/overwrite the cookie.
func anonCSRFCookieNameFor(isProd bool) string {
	if isProd {
		return anonCSRFCookieNameProd
	}
	return anonCSRFCookieName
}
