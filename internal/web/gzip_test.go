package web

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsHTMXHistoryRestoreNeedsFullPage(t *testing.T) {
	partial := httptest.NewRequest(http.MethodGet, "/courses", nil)
	partial.Header.Set("HX-Request", "true")
	if !IsHTMX(partial) || IsHistoryRestore(partial) {
		t.Fatal("plain HX-Request must be a partial request")
	}

	restore := httptest.NewRequest(http.MethodGet, "/courses", nil)
	restore.Header.Set("HX-Request", "true")
	restore.Header.Set("HX-History-Restore-Request", "true")
	if IsHTMX(restore) {
		t.Fatal("history-restore must not be treated as partial; handler would return a fragment for the whole body")
	}
	if !IsHistoryRestore(restore) {
		t.Fatal("history-restore header not detected")
	}

	plain := httptest.NewRequest(http.MethodGet, "/courses", nil)
	if IsHTMX(plain) || IsHistoryRestore(plain) {
		t.Fatal("plain request misclassified")
	}
}

func TestGzipMiddlewareCompressesHTML(t *testing.T) {
	body := strings.Repeat("<p>katalog kursus</p>", 200)
	handler := GzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, body)
	}))

	req := httptest.NewRequest(http.MethodGet, "/courses", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", rec.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", rec.Header().Get("Vary"))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil || string(plain) != body {
		t.Fatalf("round trip mismatch: err=%v len=%d want %d", err, len(plain), len(body))
	}
	if rec.Body.Len() >= len(body) {
		t.Fatal("compressed body not smaller than identity")
	}
}

func TestGzipMiddlewareSkipsSmallBinaryAndRefused(t *testing.T) {
	big := strings.Repeat("x", 5000)
	cases := []struct {
		name        string
		contentType string
		accept      string
		body        string
	}{
		{"small", "text/html", "gzip", "halo"},
		{"pdf", "application/pdf", "gzip", big},
		{"image", "image/jpeg", "gzip", big},
		{"refused", "text/html", "gzip;q=0", big},
		{"no header", "text/html", "", big},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler := GzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = io.WriteString(w, tc.body)
			}))
			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			if tc.accept != "" {
				req.Header.Set("Accept-Encoding", tc.accept)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Header().Get("Content-Encoding") != "" {
				t.Fatalf("unexpected Content-Encoding %q", rec.Header().Get("Content-Encoding"))
			}
			if rec.Body.String() != tc.body {
				t.Fatal("body altered")
			}
		})
	}
}

func TestStaticHandlerImmutableETagAndGzip(t *testing.T) {
	handler := StaticHandler()
	versioned := AssetURL("/static/css/app.css")
	if !strings.Contains(versioned, "?v=") {
		t.Fatalf("AssetURL not versioned: %s", versioned)
	}

	req := httptest.NewRequest(http.MethodGet, versioned, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") || !strings.Contains(cc, "max-age=31536000") {
		t.Fatalf("versioned Cache-Control = %q, want immutable year", cc)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal("CSS not served pre-gzipped")
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || rec.Header().Get("Last-Modified") == "" {
		t.Fatalf("missing validators: ETag=%q Last-Modified=%q", etag, rec.Header().Get("Last-Modified"))
	}

	// Revalidation with the gzip ETag answers 304 with no body.
	req2 := httptest.NewRequest(http.MethodGet, versioned, nil)
	req2.Header.Set("Accept-Encoding", "gzip")
	req2.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified || rec2.Body.Len() != 0 {
		t.Fatalf("revalidation = %d body %d bytes, want 304 empty", rec2.Code, rec2.Body.Len())
	}

	// Unversioned URL must revalidate, never immutable.
	req3 := httptest.NewRequest(http.MethodGet, "/static/css/app.css", nil)
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if cc := rec3.Header().Get("Cache-Control"); strings.Contains(cc, "immutable") || !strings.Contains(cc, "must-revalidate") {
		t.Fatalf("unversioned Cache-Control = %q", cc)
	}
	if rec3.Header().Get("ETag") == etag {
		t.Fatal("identity and gzip variants share an ETag")
	}

	req4 := httptest.NewRequest(http.MethodGet, "/static/tidak-ada.css", nil)
	rec4 := httptest.NewRecorder()
	handler.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusNotFound {
		t.Fatalf("missing asset status = %d, want 404", rec4.Code)
	}
}

func TestAcceptsGzipQValues(t *testing.T) {
	cases := []struct {
		header string
		want   bool
	}{
		{"gzip", true},
		{"gzip;q=0", false},
		{"gzip;q=0.0", false},
		{"gzip;q=0.000", false},
		{"gzip;q=0.5", true}, // substring "q=0" must not refuse this
		{"gzip;q=1.0", true},
		{"br, gzip;q=0.8", true},
		{"br", false},
		{"*", true},
		{"*;q=0", false},
		{"*;q=0, gzip;q=1", true},  // explicit gzip wins over *
		{"gzip;q=0, *;q=1", false}, // explicit refusal wins over *
		{"GZIP ; q=0.25", true},
		{"gzip;q=banana", false},
		{"", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.header != "" {
			req.Header.Set("Accept-Encoding", tc.header)
		}
		if got := acceptsGzip(req); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}
