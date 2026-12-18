package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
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
		"/static/js/catalog.js",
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

func TestAssetURL_CacheBusting(t *testing.T) {
	cssURL := AssetURL("/static/css/app.css")
	matched, err := regexp.MatchString(`^/static/css/app\.css\?v=[0-9a-f]{10}$`, cssURL)
	if err != nil {
		t.Fatalf("regex error: %v", err)
	}
	if !matched {
		t.Fatalf("expected versioned CSS URL with 10-hex hash, got %q", cssURL)
	}
	if unknown := AssetURL("/static/does-not-exist.js"); unknown != "/static/does-not-exist.js" {
		t.Fatalf("expected unknown asset path unchanged, got %q", unknown)
	}

	h := newTestRouter(stubPinger{}, false)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, wantPath := range []string{
		AssetURL("/static/css/app.css"),
		AssetURL("/static/js/htmx.min.js"),
		AssetURL("/static/js/nav.js"),
		AssetURL("/static/js/landing.js"),
	} {
		if !strings.Contains(body, wantPath) {
			t.Fatalf("expected home HTML to reference versioned asset %q", wantPath)
		}
		assetReq := httptest.NewRequest(http.MethodGet, wantPath, nil)
		assetRec := httptest.NewRecorder()
		h.ServeHTTP(assetRec, assetReq)
		if assetRec.Code != http.StatusOK {
			t.Fatalf("GET %s: expected 200, got %d", wantPath, assetRec.Code)
		}
	}
}

type stubLandingCourseProvider struct {
	courses      []LandingCourse
	lastCategory string
}

func (s *stubLandingCourseProvider) ListLandingCourses(_ context.Context, viewerCategory string, _ int) ([]LandingCourse, error) {
	s.lastCategory = viewerCategory
	return s.courses, nil
}

func TestHomeLandingCourses_LiveAndFallback(t *testing.T) {
	// 1. Live public-only courses: hides Internal tab and renders live course info.
	prov := &stubLandingCourseProvider{
		courses: []LandingCourse{
			{
				ID:             "live-course-1",
				ShortTitle:     "Manajemen Proyek Live",
				FullTitle:      "Manajemen Proyek Live",
				Category:       "LIVE-01",
				AccessLabel:    "Publik",
				AccessKey:      "public",
				DurationSort:   4,
				DurationLabel:  "4 pelajaran",
				RemainingSeats: 9,
				HasSeatCap:     true,
				SeatLabel:      "9 kursi tersisa",
				Summary:        "Ringkasan live dari database.",
				Instructor:     "Dewi Lestari",
				ImageURL:       AssetURL("/static/img/course-meal.jpg"),
				Href:           "/courses/live-course-1",
			},
		},
	}

	h := NewRouter(Dependencies{
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		AppEnv:         "test",
		DB:             stubPinger{},
		LandingCourses: prov,
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / with live courses: expected 200, got %d", rec.Code)
	}
	if prov.lastCategory != "" {
		t.Fatalf("expected empty viewerCategory for guest, got %q", prov.lastCategory)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"Manajemen Proyek Live",
		"/courses/live-course-1",
		"4 pelajaran",
		"9 kursi tersisa",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected live landing HTML to contain %q", want)
		}
	}
	if strings.Contains(body, `data-course-filter="internal"`) {
		t.Fatal("expected Internal filter tab to be hidden when no internal courses are present")
	}

	// 2. External vs internal principal category forwarding via auth session resolver.
	extResolver := stubSessionResolver{principal: &Principal{UserID: 2, Status: "active", Category: "external", Roles: []string{RoleLearner}}}
	hExt := NewRouter(Dependencies{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		AppEnv:            "test",
		SessionCookieName: "inpartner_session",
		DB:                stubPinger{},
		SessionResolver:   extResolver,
		LandingCourses:    prov,
	})
	reqExt := httptest.NewRequest(http.MethodGet, "/", nil)
	reqExt.AddCookie(&http.Cookie{Name: "inpartner_session", Value: "tok"})
	hExt.ServeHTTP(httptest.NewRecorder(), reqExt)
	if prov.lastCategory != "" {
		t.Fatalf("expected empty viewerCategory for external user, got %q", prov.lastCategory)
	}

	intResolver := stubSessionResolver{principal: &Principal{UserID: 3, Status: "active", Category: "internal", Roles: []string{RoleLearner}}}
	hInt := NewRouter(Dependencies{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		AppEnv:            "test",
		SessionCookieName: "inpartner_session",
		DB:                stubPinger{},
		SessionResolver:   intResolver,
		LandingCourses:    prov,
	})
	reqInt := httptest.NewRequest(http.MethodGet, "/", nil)
	reqInt.AddCookie(&http.Cookie{Name: "inpartner_session", Value: "tok"})
	hInt.ServeHTTP(httptest.NewRecorder(), reqInt)
	if prov.lastCategory != "internal" {
		t.Fatalf("expected internal viewerCategory for internal user, got %q", prov.lastCategory)
	}

	// 3. Empty provider falls back gracefully to curated showcase courses.
	hEmpty := NewRouter(Dependencies{
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		AppEnv:         "test",
		DB:             stubPinger{},
		LandingCourses: &stubLandingCourseProvider{},
	})
	recEmpty := httptest.NewRecorder()
	hEmpty.ServeHTTP(recEmpty, httptest.NewRequest(http.MethodGet, "/", nil))
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("GET / fallback: expected 200, got %d", recEmpty.Code)
	}
	if !strings.Contains(recEmpty.Body.String(), "Pratinjau kurikulum") {
		t.Fatal("expected fallback showcase badge 'Pratinjau kurikulum'")
	}
}

type stubSessionResolver struct {
	principal *Principal
}

func (s stubSessionResolver) ResolveSession(context.Context, string) (*Principal, error) {
	return s.principal, nil
}
