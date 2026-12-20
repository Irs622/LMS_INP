package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/certificate"
	"inpartner-lms/internal/course"
	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/progress"
	"inpartner-lms/internal/report"
	"inpartner-lms/internal/schedule"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

type fakeCourses struct {
	lastViewer string
	lastFilter course.CatalogFilter
}

func (f *fakeCourses) ListCatalogCards(_ context.Context, viewer string, filter course.CatalogFilter) (course.CatalogResult, error) {
	f.lastViewer, f.lastFilter = viewer, filter
	items := []course.CatalogCard{
		{Course: course.Course{ID: 1, Code: "AI-101", Slug: "ai-dasar", Title: "AI Dasar", Status: "published", Audience: "all", UpdatedAt: time.Now()}},
	}
	if viewer == "internal" {
		items = append(items, course.CatalogCard{Course: course.Course{ID: 2, Code: "INT-1", Slug: "internal", Title: "Internal", Status: "published", Audience: "internal_only", UpdatedAt: time.Now()}})
	}
	return course.CatalogResult{Items: items, TotalFiltered: len(items)}, nil
}

func (f *fakeCourses) GetPublishedBySlug(_ context.Context, slug, viewer string) (course.Course, error) {
	if slug == "internal" && viewer != "internal" {
		return course.Course{}, course.ErrNotFound
	}
	if slug != "ai-dasar" && slug != "internal" {
		return course.Course{}, course.ErrNotFound
	}
	return course.Course{ID: 1, Code: "AI-101", Slug: slug, Title: "AI Dasar", Status: "published", Audience: "all"}, nil
}

func (f *fakeCourses) GetPublicSyllabus(_ context.Context, _ int64) ([]course.CatalogSyllabusModule, error) {
	return []course.CatalogSyllabusModule{{ID: 1, Title: "Modul 1", Lessons: []course.CatalogSyllabusLesson{{ID: 1, Title: "Intro", ContentType: "article", IsMandatory: true}}}}, nil
}

func (f *fakeCourses) ListInstructors(_ context.Context, _ int64) ([]course.InstructorInfo, error) {
	return []course.InstructorInfo{{UserID: 9, FullName: "Rina", Email: "rina@example.test"}}, nil
}

type fakeSchedules struct{}

func (fakeSchedules) ListAll(_ context.Context, _ int64, _ string) ([]schedule.Schedule, error) {
	now := time.Now()
	return []schedule.Schedule{
		{ID: 1, CourseID: 1, CourseTitle: "AI Dasar", Title: "Sesi 1", StartsAt: now.Add(time.Hour), EndsAt: now.Add(2 * time.Hour), Status: "scheduled"},
		{ID: 2, CourseID: 1, CourseTitle: "AI Dasar", Title: "Sesi Lama", StartsAt: now.Add(-48 * time.Hour), EndsAt: now.Add(-47 * time.Hour), Status: "completed"},
	}, nil
}

func (fakeSchedules) ListByCourse(_ context.Context, _ int64) ([]schedule.Schedule, error) {
	return []schedule.Schedule{{ID: 1, CourseID: 1, Title: "Sesi 1", StartsAt: time.Now(), EndsAt: time.Now().Add(time.Hour), Status: "scheduled"}}, nil
}

type fakeEnrollments struct{}

func (fakeEnrollments) ListAdmin(_ context.Context, _ int64, _, _ string, _, _ int) ([]enrollment.EnrollmentRow, int, error) {
	return []enrollment.EnrollmentRow{{ID: 1, UserID: 5, UserFullName: "Andi", UserEmail: "andi@example.test", UserCategory: "internal", CourseID: 1, CourseSlug: "ai-dasar", CourseTitle: "AI Dasar", Status: "active", EnrolledAt: time.Now()}}, 1, nil
}

type fakeProgress struct{ lastUserID int64 }

func (f *fakeProgress) ListLearnerProgress(_ context.Context, userID int64) ([]progress.LearnerProgressItem, error) {
	f.lastUserID = userID
	return []progress.LearnerProgressItem{{EnrollmentID: 1, CourseID: 1, CourseSlug: "ai-dasar", CourseTitle: "AI Dasar", Status: "active", EnrolledAt: time.Now(),
		Snapshot: enrollment.CourseProgressSnapshot{CompletedMandatoryLessons: 1, TotalMandatoryLessons: 2, LessonPercent: 50}}}, nil
}

type fakeReports struct{}

func (fakeReports) GetAdminOverview(_ context.Context) (report.OverviewMetrics, error) {
	return report.OverviewMetrics{TotalUsers: 10, PublishedCourses: 3}, nil
}

type fakeCertificates struct{}

func (fakeCertificates) GetByVerificationToken(_ context.Context, token string) (certificate.Certificate, error) {
	if token != "tok-123" {
		return certificate.Certificate{}, certificate.ErrNotFound
	}
	return certificate.Certificate{CertificateNumber: "INP/1", VerificationToken: token, RecipientNameSnapshot: "Andi", CourseTitleSnapshot: "AI Dasar", Status: "active", IssuedAt: time.Now()}, nil
}

type fakeDB struct{ err error }

func (f fakeDB) Ping(_ context.Context) error { return f.err }

func testHandler(docsEnabled bool) (*Handler, *fakeCourses, *fakeProgress) {
	courses := &fakeCourses{}
	prog := &fakeProgress{}
	h := NewHandler(Dependencies{
		Courses: courses, Schedules: fakeSchedules{}, Enrollments: fakeEnrollments{},
		Progress: prog, Reports: fakeReports{}, Certificates: fakeCertificates{},
		DB: fakeDB{}, DocsEnabled: docsEnabled,
	})
	return h, courses, prog
}

func serve(h *Handler, p *web.Principal, method, path string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	h.RegisterRoutes(r)
	req := httptest.NewRequest(method, path, nil)
	if p != nil {
		req = req.WithContext(web.WithPrincipal(req.Context(), p))
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func admin() *web.Principal {
	return &web.Principal{UserID: 1, Email: "admin@example.test", Category: "internal", Status: "active", Roles: []string{web.RoleSuperAdmin}}
}

func learner(category string) *web.Principal {
	return &web.Principal{UserID: 5, Email: "andi@example.test", Category: category, Status: "active", Roles: []string{web.RoleLearner}}
}

func TestUnauthenticatedGets401JSON(t *testing.T) {
	h, _, _ := testHandler(true)
	rec := serve(h, nil, http.MethodGet, "/api/v1/courses")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401; body=%s", rec.Code, rec.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] == nil {
		t.Fatalf("body bukan error JSON: %s", rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
}

func TestLearnerForbiddenFromAdminAndDocs(t *testing.T) {
	h, _, _ := testHandler(true)
	for _, path := range []string{"/api/v1/admin/reports/overview", "/api/v1/admin/enrollments", "/api/v1/admin/schedules", "/api/docs", "/api/openapi.yaml"} {
		rec := serve(h, learner("internal"), http.MethodGet, path)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s status = %d, want 403", path, rec.Code)
		}
	}
}

func TestDocsDisabledReturns404(t *testing.T) {
	h, _, _ := testHandler(false)
	for _, path := range []string{"/api/docs", "/api/openapi.yaml"} {
		rec := serve(h, admin(), http.MethodGet, path)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404 saat docs nonaktif", path, rec.Code)
		}
	}
}

func TestExternalLearnerCannotSeeInternalCourse(t *testing.T) {
	h, courses, _ := testHandler(true)
	rec := serve(h, learner("external"), http.MethodGet, "/api/v1/courses")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body)
	}
	if courses.lastViewer != "" {
		t.Fatalf("viewerCategory eksternal = %q, want kosong", courses.lastViewer)
	}
	if strings.Contains(rec.Body.String(), "internal_only") {
		t.Fatalf("kursus internal bocor ke eksternal: %s", rec.Body)
	}
	rec = serve(h, learner("external"), http.MethodGet, "/api/v1/courses/internal")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("detail internal untuk eksternal status = %d, want 404", rec.Code)
	}
	rec = serve(h, learner("external"), http.MethodGet, "/api/v1/courses/internal/schedules")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("jadwal internal untuk eksternal status = %d, want 404", rec.Code)
	}
}

func TestInvalidPaginationAndFilters400(t *testing.T) {
	h, _, _ := testHandler(true)
	for _, path := range []string{
		"/api/v1/courses?page=0", "/api/v1/courses?page=abc", "/api/v1/courses?page_size=51",
		"/api/v1/courses?audience=secret", "/api/v1/courses?sort=random",
		"/api/v1/admin/enrollments?status=pending", "/api/v1/admin/enrollments?course_id=-1",
		"/api/v1/admin/schedules?status=pending", "/api/v1/admin/schedules?upcoming=maybe",
	} {
		rec := serve(h, admin(), http.MethodGet, path)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, want 400; body=%s", path, rec.Code, rec.Body)
		}
	}
}

func TestMyEnrollmentsOnlyOwnData(t *testing.T) {
	h, _, prog := testHandler(true)
	rec := serve(h, learner("internal"), http.MethodGet, "/api/v1/me/enrollments")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", rec.Code, rec.Body)
	}
	if prog.lastUserID != 5 {
		t.Fatalf("progress diminta untuk user %d, want 5 (pemilik session)", prog.lastUserID)
	}
	if !strings.Contains(rec.Body.String(), `"lesson_percent":50`) {
		t.Fatalf("progres tidak tampil: %s", rec.Body)
	}
}

func TestResponsesDoNotLeakSensitiveFields(t *testing.T) {
	h, _, _ := testHandler(true)
	for _, path := range []string{"/api/v1/courses/ai-dasar", "/api/v1/admin/enrollments", "/api/v1/certificates/verify/tok-123"} {
		rec := serve(h, admin(), http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d; body=%s", path, rec.Code, rec.Body)
		}
		body := rec.Body.String()
		for _, secret := range []string{"example.test", "tok-123", "verification_token", "storage_key", "password"} {
			if strings.Contains(body, secret) {
				t.Fatalf("%s membocorkan %q: %s", path, secret, body)
			}
		}
	}
}

func TestCertificateVerifyNotFoundAndValid(t *testing.T) {
	h, _, _ := testHandler(true)
	if rec := serve(h, learner("external"), http.MethodGet, "/api/v1/certificates/verify/tidak-ada"); rec.Code != http.StatusNotFound {
		t.Fatalf("token asing status = %d, want 404", rec.Code)
	}
	rec := serve(h, learner("external"), http.MethodGet, "/api/v1/certificates/verify/tok-123")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"valid":true`) {
		t.Fatalf("verifikasi sah gagal: %d %s", rec.Code, rec.Body)
	}
}

func TestAdminOverviewAndDocsPage(t *testing.T) {
	h, _, _ := testHandler(true)
	rec := serve(h, admin(), http.MethodGet, "/api/v1/admin/reports/overview")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"total_users":10`) {
		t.Fatalf("overview gagal: %d %s", rec.Code, rec.Body)
	}
	rec = serve(h, admin(), http.MethodGet, "/api/docs")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/api/v1/courses") {
		t.Fatalf("docs page gagal: %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "https://") || strings.Contains(rec.Body.String(), "http://cdn") {
		t.Fatalf("docs page memuat aset eksternal/CDN")
	}
}

func TestWriteMethodsRejected(t *testing.T) {
	h, _, _ := testHandler(true)
	rec := serve(h, admin(), http.MethodPost, "/api/v1/courses")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", rec.Code)
	}
}

func TestHealthDegradedWhenDBDown(t *testing.T) {
	h, _, _ := testHandler(true)
	h.deps.DB = fakeDB{err: errors.New("down")}
	rec := serve(h, admin(), http.MethodGet, "/api/v1/health")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("health status = %d, want 503", rec.Code)
	}
}

// TestOpenAPIContractMatchesRoutes keeps the spec honest: every registered
// route must be documented and every documented path must be registered.
func TestOpenAPIContractMatchesRoutes(t *testing.T) {
	spec := string(OpenAPISpec())
	if !strings.HasPrefix(spec, "openapi: 3.") {
		t.Fatalf("spec bukan OpenAPI 3.x")
	}
	for _, route := range Routes() {
		if !strings.Contains(spec, "\n  "+route.Path+":") {
			t.Fatalf("route %s %s tidak ada di openapi.yaml", route.Method, route.Path)
		}
	}
	registered := map[string]bool{}
	for _, route := range Routes() {
		registered[route.Path] = true
	}
	for _, line := range strings.Split(spec, "\n") {
		if strings.HasPrefix(line, "  /api/") && strings.HasSuffix(line, ":") {
			path := strings.TrimSuffix(strings.TrimSpace(line), ":")
			if !registered[path] {
				t.Fatalf("path %s di openapi.yaml tidak terdaftar di router", path)
			}
		}
	}
}
