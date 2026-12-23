package certificate

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// The landing form sends one field that may hold a number, a code, or a
// pasted link. A number used to be treated as a code and always answered
// "not found", even for a valid certificate.
func TestVerifyFormRoutesNumberAndCode(t *testing.T) {
	h := NewHandler(nil, nil)
	r := chi.NewRouter()
	h.RegisterRoutes(r)

	for name, tc := range map[string]struct{ path, want string }{
		"number":         {"/verify?token=INP%2FCERT%2F2026%2F00033", "/verify?number=INP%2FCERT%2F2026%2F00033"},
		"code":           {"/verify?token=abc123", "/verify/abc123"},
		"pasted link":    {"/verify?token=https%3A%2F%2Flms.example%2Fverify%2Fabc123", "/verify/abc123"},
		"number in path": {"/verify/INP%2FCERT%2F2026%2F00033", "/verify?number=INP%2FCERT%2F2026%2F00033"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if got := rec.Header().Get("Location"); got != tc.want {
				t.Fatalf("Location = %q (status %d), want %q", got, rec.Code, tc.want)
			}
		})
	}
}
