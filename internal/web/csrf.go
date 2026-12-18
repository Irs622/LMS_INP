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
	anonCSRFCookieName          = "inpartner_csrf"
	maxFormBodyBytes      int64 = 1 << 20  // 1 MiB for regular URL-encoded forms
	maxMultipartBodyBytes int64 = 52 << 20 // 52 MiB upper bound matching 50 MiB upload cap + multipart overhead
	maxMultipartMemory    int64 = 8 << 20  // 8 MiB RAM buffer before spilling to temp files
)

// CSRFMiddleware enforces Go CrossOriginProtection plus per-session / double-submit synchronizer tokens.
func CSRFMiddleware(isProd bool) func(http.Handler) http.Handler {
	crossOrigin := http.NewCrossOriginProtection()

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			isSafe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions

			if !isSafe {
				if err := crossOrigin.Check(r); err != nil {
					Render(w, r, http.StatusForbidden, ErrorPage("403 — Permintaan Ditolak", "Permintaan lintas situs (cross-origin) tidak diizinkan.", "/"))
					return
				}
			}

			principal := PrincipalFromContext(r.Context())
			var expectedToken string

			if principal != nil && principal.CSRFToken != "" {
				expectedToken = principal.CSRFToken
			} else {
				cookie, err := r.Cookie(anonCSRFCookieName)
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
						Name:     anonCSRFCookieName,
						Value:    expectedToken,
						Path:     "/",
						HttpOnly: true,
						SameSite: http.SameSiteLaxMode,
						Secure:   isProd,
					})
				}
			}

			if !isSafe {
				submitted := r.Header.Get("X-CSRF-Token")
				if submitted == "" {
					if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
						r.Body = http.MaxBytesReader(w, r.Body, maxMultipartBodyBytes)
						if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
							var maxErr *http.MaxBytesError
							if errors.As(err, &maxErr) {
								Render(w, r, http.StatusRequestEntityTooLarge, ErrorPage("413 — Ukuran Permintaan Terlalu Besar", "Ukuran berkas atau formulir yang dikirim melebihi batas maksimum server.", r.URL.Path))
								return
							}
						} else {
							submitted = r.FormValue("csrf_token")
						}
					} else {
						r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
						if err := r.ParseForm(); err != nil {
							var maxErr *http.MaxBytesError
							if errors.As(err, &maxErr) {
								Render(w, r, http.StatusRequestEntityTooLarge, ErrorPage("413 — Ukuran Permintaan Terlalu Besar", "Ukuran berkas atau formulir yang dikirim melebihi batas maksimum server.", r.URL.Path))
								return
							}
						} else {
							submitted = r.FormValue("csrf_token")
						}
					}
				}
				if !tokensEqual(expectedToken, submitted) {
					Render(w, r, http.StatusForbidden, ErrorPage("403 — Token Keamanan Tidak Valid", "Sesi formulir Anda telah kedaluwarsa atau token CSRF tidak valid. Muat ulang halaman lalu coba kembali.", r.URL.Path))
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
