package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUnknownPageIsBranded404(t *testing.T) {
	h := newTestRouter(stubPinger{}, false)
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	rec := get("/tidak-ada")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Halaman tidak ditemukan") ||
		!strings.Contains(rec.Body.String(), `href="/static/css/app.css`) {
		t.Fatalf("GET /tidak-ada: status %d, want branded 404", rec.Code)
	}
	for _, path := range []string{"/static/tidak-ada.js", "/api/tidak-ada"} {
		if rec := get(path); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<html") {
			t.Errorf("GET %s: status %d, want plain 404", path, rec.Code)
		}
	}
}
