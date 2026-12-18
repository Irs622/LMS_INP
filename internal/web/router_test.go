package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type stubPinger struct {
	err error
}

func (s stubPinger) Ping(context.Context) error {
	return s.err
}

func newTestRouter(db Pinger, isProd bool) http.Handler {
	return NewRouter(Dependencies{
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		IsProduction: isProd,
		AppEnv:       "test",
		DB:           db,
	})
}

func TestHealthz_UpAndDown(t *testing.T) {
	t.Run("database up returns 200", func(t *testing.T) {
		h := newTestRouter(stubPinger{}, false)
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `"database":"up"`) {
			t.Fatalf("unexpected body: %s", rec.Body.String())
		}
	})

	t.Run("database down returns 503", func(t *testing.T) {
		h := newTestRouter(stubPinger{err: errors.New("conn refused")}, false)
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503, got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `"database":"down"`) {
			t.Fatalf("unexpected body: %s", rec.Body.String())
		}
	})
}

func TestHomeAndSecurityHeaders(t *testing.T) {
	h := newTestRouter(stubPinger{}, true)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "INPARTNER LMS") {
		t.Fatal("expected home page to contain INPARTNER LMS")
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing X-Frame-Options header")
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing X-Content-Type-Options header")
	}
	if rec.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("expected HSTS header in production mode")
	}
}

func TestStaticAssetsServedLocally(t *testing.T) {
	h := newTestRouter(stubPinger{}, false)
	for _, assetPath := range []string{
		"/static/css/app.css",
		"/static/js/htmx.min.js",
		"/static/js/nav.js",
		"/static/js/landing.js",
		"/static/img/hero-workshop.jpg",
		"/static/img/logo-mark.svg",
		"/static/img/logo-mark-dark.svg",
	} {
		req := httptest.NewRequest(http.MethodGet, assetPath, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %d", assetPath, rec.Code)
		}
		if rec.Body.Len() == 0 {
			t.Fatalf("expected non-empty body for %s", assetPath)
		}
	}
}

func TestPartialStatus(t *testing.T) {
	h := newTestRouter(stubPinger{}, false)
	req := httptest.NewRequest(http.MethodGet, "/partials/status", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "Koneksi PostgreSQL aktif dan sehat.") {
		t.Fatalf("unexpected partial body: %s", rec.Body.String())
	}
}

type stubBrandingProvider struct {
	brand SiteBranding
}

func (s stubBrandingProvider) GetSiteBranding(context.Context) SiteBranding {
	return s.brand
}

func TestDynamicSiteBranding(t *testing.T) {
	h := NewRouter(Dependencies{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AppEnv: "test",
		DB:     stubPinger{},
		Branding: stubBrandingProvider{
			brand: SiteBranding{
				AppName: "Akademi Mitra",
				OrgName: "PT Mitra Nusantara",
			},
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Beranda | Akademi Mitra",
		"Akademi",
		"Mitra",
		"PT Mitra Nusantara",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected home response to contain %q", want)
		}
	}
}

func TestHeadRoutes_HomeAndHealthz(t *testing.T) {
	h := newTestRouter(stubPinger{}, true)

	for _, tc := range []struct {
		path     string
		wantType string
	}{
		{"/", "text/html; charset=utf-8"},
		{"/healthz", "application/json; charset=utf-8"},
	} {
		req := httptest.NewRequest(http.MethodHead, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("HEAD %s: expected 200, got %d", tc.path, rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("HEAD %s: expected empty body, got %q", tc.path, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != tc.wantType {
			t.Fatalf("HEAD %s: expected Content-Type %q, got %q", tc.path, tc.wantType, ct)
		}
		if rec.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatalf("HEAD %s: missing X-Frame-Options header", tc.path)
		}
		if rec.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("HEAD %s: missing Content-Security-Policy header", tc.path)
		}
	}
}
