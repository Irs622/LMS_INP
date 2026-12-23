package course

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// Every width the srcset advertises must be accepted by the handler: 200w
// was once advertised but answered 400, breaking the landing thumbnails.
func TestServeThumbnailAcceptsAdvertisedWidths(t *testing.T) {
	r := chi.NewRouter()
	reached := false
	h := &Handler{}
	r.Get("/courses/{id}/thumbnail", func(w http.ResponseWriter, req *http.Request) {
		// Past width validation the nil service panics; that is the proof
		// the width itself was accepted.
		defer func() {
			if recover() != nil {
				reached = true
			}
		}()
		h.serveThumbnail(w, req)
	})
	for _, width := range thumbnailWidths {
		reached = false
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, fmt.Sprintf("/courses/1/thumbnail?w=%d", width), nil))
		if !reached {
			t.Errorf("w=%d rejected although ThumbnailSrcSet advertises it", width)
		}
	}
	rec := httptest.NewRecorder()
	reached = false
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/courses/1/thumbnail?w=123", nil))
	if reached || rec.Code != http.StatusBadRequest {
		t.Errorf("w=123: status %d, want 400", rec.Code)
	}
}
