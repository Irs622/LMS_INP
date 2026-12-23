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

type stubBrandingProvider struct {
	brand SiteBranding
}

func (s stubBrandingProvider) GetSiteBranding(context.Context) SiteBranding {
	return s.brand
}

func TestDynamicSiteBranding(t *testing.T) {
	h := NewRouter(Dependencies{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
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
	err          error
	lastCategory string
}

func (s *stubLandingCourseProvider) ListLandingCourses(_ context.Context, viewer *Principal, _ int) ([]LandingCourse, error) {
	s.lastCategory = viewer.ViewerCategory()
	return s.courses, s.err
}

func TestHomeLandingCourses_LiveEmptyAndError(t *testing.T) {
	// 1. Live public-only courses: hides Internal tab and renders live course info.
	prov := &stubLandingCourseProvider{
		courses: []LandingCourse{
			{
				ID:             "live-course-1",
				ShortTitle:     "Manajemen Proyek Live",
				FullTitle:      "Manajemen Proyek Live",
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

	// Live page must not claim simulation data in the footer, and the sample
	// certificate code must not be fillable into the real verification form.
	for _, banned := range []string{"Data simulasi</span>", "data-fill-sample-code", "Gunakan kode contoh"} {
		if strings.Contains(body, banned) {
			t.Fatalf("live landing must not contain %q", banned)
		}
	}

	// 3. Empty provider shows an honest empty state, never fictional courses.
	hEmpty := NewRouter(Dependencies{
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		DB:             stubPinger{},
		LandingCourses: &stubLandingCourseProvider{},
	})
	recEmpty := httptest.NewRecorder()
	hEmpty.ServeHTTP(recEmpty, httptest.NewRequest(http.MethodGet, "/", nil))
	if recEmpty.Code != http.StatusOK {
		t.Fatalf("GET / empty: expected 200, got %d", recEmpty.Code)
	}
	emptyBody := recEmpty.Body.String()
	if !strings.Contains(emptyBody, "Belum ada kursus yang diterbitkan") {
		t.Fatal("expected honest empty-state heading")
	}
	for _, fictional := range []string{"Ratna Wulandari", "Bima Pratama", "12 kursi tersisa", "Pratinjau kurikulum"} {
		if strings.Contains(emptyBody, fictional) {
			t.Fatalf("empty landing must not present fictional course data %q", fictional)
		}
	}

	// 4. Provider error shows an honest error state, not fictional courses.
	hErr := NewRouter(Dependencies{
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		DB:             stubPinger{},
		LandingCourses: &stubLandingCourseProvider{err: errors.New("db down")},
	})
	recErr := httptest.NewRecorder()
	hErr.ServeHTTP(recErr, httptest.NewRequest(http.MethodGet, "/", nil))
	if recErr.Code != http.StatusOK {
		t.Fatalf("GET / provider error: expected 200, got %d", recErr.Code)
	}
	errBody := recErr.Body.String()
	if !strings.Contains(errBody, "Daftar kursus belum dapat dimuat") {
		t.Fatal("expected honest error-state heading")
	}
	if strings.Contains(errBody, "Ratna Wulandari") {
		t.Fatal("error landing must not present fictional course data")
	}
}

type stubSessionResolver struct {
	principal *Principal
}

func (s stubSessionResolver) ResolveSession(context.Context, string) (*Principal, error) {
	return s.principal, nil
}

type stubDashboardStatsProvider struct {
	stats DashboardStats
	err   error
}

func (s stubDashboardStatsProvider) GetDashboardStats(context.Context, *Principal) (DashboardStats, error) {
	if s.err != nil {
		return DashboardStats{}, s.err
	}
	return s.stats, nil
}

func TestWorkspaceShellAndDashboard_AllRoles(t *testing.T) {
	if got := UserInitials("Peserta Internal"); got != "PI" {
		t.Fatalf("UserInitials('Peserta Internal') = %q, want PI", got)
	}
	if got := UserInitials("irsal"); got != "IR" {
		t.Fatalf("UserInitials('irsal') = %q, want IR", got)
	}
	if got := UserInitials(""); got != "U" {
		t.Fatalf("UserInitials('') = %q, want U", got)
	}

	makeRouter := func(p *Principal, statsProvider DashboardStatsProvider) http.Handler {
		if p != nil && p.CSRFToken == "" {
			p.CSRFToken = strings.Repeat("x", 64)
		}
		return NewRouter(Dependencies{
			Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
			SessionCookieName: "inpartner_session",
			DB:                stubPinger{},
			SessionResolver:   stubSessionResolver{principal: p},
			DashboardStats:    statsProvider,
		})
	}
	getDashboard := func(t *testing.T, h http.Handler) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
		req.AddCookie(&http.Cookie{Name: "inpartner_session", Value: "tok"})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /dashboard: expected 200, got %d", rec.Code)
		}
		return rec.Body.String()
	}

	t.Run("pure learner with active course", func(t *testing.T) {
		learner := &Principal{
			UserID:   11,
			Email:    "learner@inpartner.co.id",
			FullName: "Irsal Shydiq",
			Category: "internal",
			Status:   "active",
			Roles:    []string{RoleLearner},
		}
		if learner.PrimaryRoleLabel() != "Peserta" || learner.FirstName() != "Irsal" {
			t.Fatalf("unexpected learner helpers: role=%q first=%q", learner.PrimaryRoleLabel(), learner.FirstName())
		}

		body := getDashboard(t, makeRouter(learner, stubDashboardStatsProvider{
			stats: DashboardStats{
				HasLearner:       true,
				LearnerCourses:   2,
				LearnerActive:    1,
				LearnerCompleted: 1,
				LearnerCerts:     1,
				LearnerEnrolls: []DashboardLearnerCourse{
					{
						EnrollmentID:     1,
						CourseID:         42,
						CourseCode:       "AI-101",
						CourseTitle:      "AI untuk Operasional",
						Status:           "active",
						CompletedLessons: 3,
						TotalLessons:     5,
						ProgressPct:      60,
						ScheduleTitle:    "Batch Januari",
					},
				},
			},
		}))
		for _, want := range []string{
			`id="workspace-sidebar"`,
			`id="workspace-mobile-sidebar"`,
			`id="workspace-user-menu"`,
			"Halo, Irsal.",
			"Lanjutkan belajar hari ini.",
			"Pembelajaran Saya",
			"Verifikasi sertifikat",
			"AI untuk Operasional",
			"/learn/courses/42",
			"3/5 materi (60%)",
			"IS",
			`name="csrf_token"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("learner dashboard missing %q", want)
			}
		}
		for _, forbid := range []string{"Operasional Pelatihan", "Administrasi Sistem", "Kursus Diampu"} {
			if strings.Contains(body, forbid) {
				t.Fatalf("learner dashboard must not contain %q", forbid)
			}
		}
	})

	t.Run("pure learner empty state", func(t *testing.T) {
		learner := &Principal{
			UserID:   14,
			Email:    "ext@mitra.co.id",
			FullName: "Nadia Kusuma",
			Category: "external",
			Status:   "active",
			Roles:    []string{RoleLearner},
		}
		body := getDashboard(t, makeRouter(learner, stubDashboardStatsProvider{
			stats: DashboardStats{HasLearner: true},
		}))
		for _, want := range []string{
			"Anda belum terdaftar pada kursus mana pun saat ini.",
			"Jelajahi katalog kursus",
			"Peserta &middot; Eksternal",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("learner empty dashboard missing %q", want)
			}
		}
	})

	t.Run("pure instructor", func(t *testing.T) {
		instructor := &Principal{
			UserID:   13,
			Email:    "inst@inpartner.co.id",
			FullName: "Budi Santoso",
			Category: "internal",
			Status:   "active",
			Roles:    []string{RoleInstructor},
		}
		body := getDashboard(t, makeRouter(instructor, stubDashboardStatsProvider{
			stats: DashboardStats{
				HasInstructor:               true,
				InstructorCourseCount:       1,
				InstructorActiveLearners:    8,
				InstructorCompletedLearners: 3,
				InstructorUpcomingCount:     1,
				InstructorCourses: []DashboardInstructorCourse{
					{
						CourseID:          7,
						Code:              "FIN-201",
						Title:             "Literasi Keuangan Tim",
						Status:            "published",
						ActiveLearners:    8,
						CompletedLearners: 3,
					},
				},
				InstructorSchedules: []DashboardUpcomingSchedule{
					{
						ScheduleID:    19,
						CourseID:      7,
						CourseTitle:   "Literasi Keuangan Tim",
						Title:         "Sesi Pembuka",
						DeliveryMode:  "online",
						StartsAt:      "20 Jan 2027, 09:00",
						EnrolledCount: 8,
					},
				},
			},
		}))
		for _, want := range []string{
			`id="workspace-sidebar"`,
			"Kelas dan sesi mengajar Anda.",
			"Pengajaran",
			"/instructor/courses",
			"Literasi Keuangan Tim",
			"/manage/courses/7/curriculum",
			"/manage/courses/7/assessments",
			"/instructor/courses/7/participants",
			"/manage/schedules/19/attendance",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("instructor dashboard missing %q", want)
			}
		}
		for _, forbid := range []string{"Operasional Pelatihan", "Administrasi Sistem", "Pengguna &amp; Pengawasan"} {
			if strings.Contains(body, forbid) {
				t.Fatalf("instructor dashboard must not contain %q", forbid)
			}
		}
	})

	t.Run("learning_admin", func(t *testing.T) {
		admin := &Principal{
			UserID:   12,
			Email:    "admin@inpartner.co.id",
			FullName: "Admin Pembelajaran",
			Category: "internal",
			Status:   "active",
			Roles:    []string{RoleLearningAdmin, RoleLearner},
		}
		body := getDashboard(t, makeRouter(admin, stubDashboardStatsProvider{
			stats: DashboardStats{
				HasAdmin:           true,
				TotalUsers:         25,
				ActiveUsers:        22,
				PendingRegs:        2,
				PublishedCourses:   6,
				DraftCourses:       1,
				ActiveEnrollments:  14,
				CompletedEnrolls:   9,
				ActiveCertificates: 7,
				UpcomingSchedules:  3,
				RecentPendingRegs: []DashboardPendingReg{
					{
						ID:             101,
						ApplicantName:  "Siti Rahma",
						ApplicantEmail: "siti@mitra.co.id",
						Organization:   "PT Mitra Sejahtera",
						SubmittedAt:    "18 Des 2026",
					},
				},
			},
		}))
		for _, want := range []string{
			`id="workspace-sidebar"`,
			"Operasional pelatihan hari ini.",
			"Operasional Pelatihan",
			"Pengguna &amp; Pengawasan",
			"Antrean Registrasi Eksternal",
			"2 permohonan menunggu keputusan Anda.",
			"Siti Rahma",
			"/admin/registrations?status=pending",
			"/admin/courses",
			"/admin/schedules",
			"/admin/reports",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("learning_admin dashboard missing %q", want)
			}
		}
		for _, forbid := range []string{"Administrasi Sistem", "Tambah pengguna internal", "Aktivitas Audit Terbaru", "/admin/settings", "/admin/roles"} {
			if strings.Contains(body, forbid) {
				t.Fatalf("learning_admin dashboard must not contain %q", forbid)
			}
		}
	})

	t.Run("super_admin", func(t *testing.T) {
		super := &Principal{
			UserID:   1,
			Email:    "super@inpartner.co.id",
			FullName: "Raka Pratama",
			Category: "internal",
			Status:   "active",
			Roles:    []string{RoleSuperAdmin},
		}
		body := getDashboard(t, makeRouter(super, stubDashboardStatsProvider{
			stats: DashboardStats{
				HasAdmin:       true,
				FailedCertPDFs: 1,
				RecentAuditLogs: []DashboardAuditItem{
					{
						ActorName:  "Raka Pratama",
						Action:     "settings.updated",
						EntityType: "system_settings",
						CreatedAt:  "19 Des 10:15",
					},
				},
			},
		}))
		for _, want := range []string{
			`id="workspace-sidebar"`,
			"Kendali sistem dan tata kelola.",
			"Administrasi Sistem",
			"Peran &amp; Hak Akses",
			"Pengaturan Sistem",
			"Aktivitas Audit Terbaru",
			"Mengubah pengaturan sistem",
			"Tambah pengguna internal",
			"Tindakan Prioritas",
			"1 berkas PDF sertifikat gagal dibuat",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("super_admin dashboard missing %q", want)
			}
		}
	})

	t.Run("stats load error banner", func(t *testing.T) {
		learner := &Principal{
			UserID:   15,
			Email:    "err@inpartner.co.id",
			FullName: "Peserta Uji",
			Category: "internal",
			Status:   "active",
			Roles:    []string{RoleLearner},
		}
		body := getDashboard(t, makeRouter(learner, stubDashboardStatsProvider{
			err: errors.New("db timeout"),
		}))
		for _, want := range []string{
			`role="alert"`,
			"Sebagian metrik dashboard tidak dapat dimuat saat ini.",
			"Muat ulang",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("error dashboard missing %q", want)
			}
		}
	})

	t.Run("anonymous landing page has no workspace sidebar", func(t *testing.T) {
		h := newTestRouter(stubPinger{}, false)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /: expected 200, got %d", rec.Code)
		}
		if strings.Contains(rec.Body.String(), `id="workspace-sidebar"`) {
			t.Fatal("anonymous landing page must not render workspace-sidebar")
		}
	})
}

func TestHealthzDeepReport(t *testing.T) {
	mk := func(rep HealthReport) http.Handler {
		return NewRouter(Dependencies{
			Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
			Version:     "v9.9.9",
			HealthCheck: func(context.Context) HealthReport { return rep },
		})
	}
	ok := HealthReport{DatabaseUp: true, SchemaVersion: 11, ExpectedSchema: 11, SchemaOK: true, WriteOK: true, StorageOK: true}
	rec := httptest.NewRecorder()
	mk(ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"schema":"ok"`) || !strings.Contains(rec.Body.String(), `"storage":"ok"`) {
		t.Fatalf("deep ok: %d %s", rec.Code, rec.Body.String())
	}
	// Schema mismatch (rollback to old binary) must be degraded, never ok.
	bad := ok
	bad.SchemaVersion, bad.SchemaOK = 12, false
	rec = httptest.NewRecorder()
	mk(bad).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"schema":"mismatch"`) {
		t.Fatalf("schema mismatch: %d %s", rec.Code, rec.Body.String())
	}
	// Root-owned storage after restore: degraded.
	bad = ok
	bad.StorageOK = false
	rec = httptest.NewRecorder()
	mk(bad).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"storage":"fail"`) {
		t.Fatalf("storage fail: %d %s", rec.Code, rec.Body.String())
	}
}

// Batch 3 (analisis ketiga): HTMX must not snapshot authenticated pages
// into sessionStorage, og:image must be absolute, authenticated HTML is
// no-store, and the workspace has a no-JS mobile navigation fallback.
func TestHistoryCacheOffOgAbsoluteAndNoScriptWorkspace(t *testing.T) {
	resolver := stubSessionResolver{principal: &Principal{
		UserID: 7, FullName: "Pengguna Uji", Email: "uji@example.test",
		Status: "active", Category: "internal", Roles: []string{RoleLearner},
	}}
	h := NewRouter(Dependencies{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		SessionCookieName: "inpartner_session",
		DB:                stubPinger{},
		SessionResolver:   resolver,
		BaseURL:           "https://lms.inpartner.co.id/",
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{
		`"historyCacheSize":0`,
		`"refreshOnHistoryMiss":true`,
		`property="og:image" content="https://lms.inpartner.co.id/static/img/hero-workshop.jpg?v=`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("landing missing %q", want)
		}
	}

	req = httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	req.AddCookie(&http.Cookie{Name: "inpartner_session", Value: "tok"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /dashboard: got %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Errorf("authenticated Cache-Control = %q, want private, no-store", cc)
	}
	body = rec.Body.String()
	for _, want := range []string{"<noscript>", "Menu ruang kerja", `href="/my-courses"`, `action="/logout"`} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard no-JS fallback missing %q", want)
		}
	}
}

func TestSafeErrorMessage(t *testing.T) {
	domain := errors.New("jadwal sudah penuh")
	if got := SafeErrorMessage(http.StatusConflict, domain); got != domain.Error() {
		t.Errorf("domain message = %q, want preserved", got)
	}
	internal := errors.New("pq: duplicate key violates unique constraint \"users_email_key\"")
	got := SafeErrorMessage(http.StatusInternalServerError, internal)
	if strings.Contains(got, "constraint") || strings.Contains(got, "pq:") {
		t.Errorf("internal message leaked detail: %q", got)
	}
	if SafeErrorMessage(500, nil) != "" {
		t.Error("nil error must give empty message")
	}
}
