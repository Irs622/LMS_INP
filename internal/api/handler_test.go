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

func (f *fakeCourses) ListCatalogCards(_ context.Context, viewer *web.Principal, filter course.CatalogFilter) (course.CatalogResult, error) {
	f.lastViewer, f.lastFilter = viewer.ViewerCategory(), filter
	items := []course.CatalogCard{
		{Course: course.Course{ID: 1, Code: "AI-101", Slug: "ai-dasar", Title: "AI Dasar", Status: "published", Audience: "all", UpdatedAt: time.Now()}},
	}
	if viewer.ViewerCategory() == "internal" {
		items = append(items, course.CatalogCard{Course: course.Course{ID: 2, Code: "INT-1", Slug: "internal", Title: "Internal", Status: "published", Audience: "internal_only", UpdatedAt: time.Now()}})
	}
	return course.CatalogResult{Items: items, TotalFiltered: len(items)}, nil
}

func (f *fakeCourses) GetPublishedBySlug(_ context.Context, slug string, viewer *web.Principal) (course.Course, error) {
	// Faithful to the real service: internal-only + no access = ErrForbidden
	// (the handler must map it to 404, not 500). User 7 is the assigned
	// external instructor.
	if slug == "internal" && viewer.ViewerCategory() != "internal" && viewer.UserID != 7 {
		return course.Course{}, course.ErrForbidden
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

func (fakeSchedules) ListAdminPaged(_ context.Context, _ int64, _ string, upcoming bool, page, pageSize int) ([]schedule.Schedule, int, error) {
	now := time.Now()
	all := []schedule.Schedule{
		{ID: 1, CourseID: 1, CourseTitle: "AI Dasar", Title: "Sesi 1", LocationOrLink: "https://meet.example.test/abc", LocationVisible: true, StartsAt: now.Add(time.Hour), EndsAt: now.Add(2 * time.Hour), Status: "scheduled"},
		{ID: 2, CourseID: 1, CourseTitle: "AI Dasar", Title: "Sesi Lama", LocationOrLink: "https://meet.example.test/old", LocationVisible: true, StartsAt: now.Add(-48 * time.Hour), EndsAt: now.Add(-47 * time.Hour), Status: "completed"},
	}
	if upcoming {
		all = all[:1]
	}
	start := (page - 1) * pageSize
	if start > len(all) {
		start = len(all)
	}
	end := start + pageSize
	if end > len(all) {
		end = len(all)
	}
	return all[start:end], len(all), nil
}

// ListForViewer mimics the real scoping: only the actively enrolled user 5
// (and admins) get the meeting link; cancelled/past cohorts are filtered
// for ordinary learners.
func (fakeSchedules) ListForViewerPaged(_ context.Context, _ int64, viewer *web.Principal, _, _ int) ([]schedule.Schedule, int, error) {
	now := time.Now()
	entitled := viewer != nil && (viewer.UserID == 5 || viewer.IsAdmin())
	link := ""
	if entitled {
		link = "https://meet.example.test/abc"
	}
	return []schedule.Schedule{
		{ID: 1, CourseID: 1, Title: "Sesi 1", LocationOrLink: link, LocationVisible: entitled, StartsAt: now.Add(time.Hour), EndsAt: now.Add(2 * time.Hour), Status: "scheduled"},
	}, 1, nil
}

type fakeEnrollments struct{}

func (fakeEnrollments) ListAdmin(_ context.Context, _ int64, _, _ string, _, _ int) ([]enrollment.EnrollmentRow, int, error) {
	return []enrollment.EnrollmentRow{{ID: 1, UserID: 5, UserFullName: "Andi", UserEmail: "andi@example.test", UserCategory: "internal", CourseID: 1, CourseSlug: "ai-dasar", CourseTitle: "AI Dasar", Status: "active", EnrolledAt: time.Now()}}, 1, nil
}

type fakeProgress struct{ lastUserID int64 }

func (f *fakeProgress) ListLearnerProgressPaged(_ context.Context, userID int64, _, _ int) ([]progress.LearnerProgressItem, int, error) {
	f.lastUserID = userID
	return []progress.LearnerProgressItem{{EnrollmentID: 1, CourseID: 1, CourseSlug: "ai-dasar", CourseTitle: "AI Dasar", Status: "active", EnrolledAt: time.Now(),
		Snapshot: enrollment.CourseProgressSnapshot{CompletedMandatoryLessons: 1, TotalMandatoryLessons: 2, LessonPercent: 50}}}, 1, nil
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
	return certificate.Certificate{CertificateNumber: "INP/1", RecipientNameSnapshot: "Andi", CourseTitleSnapshot: "AI Dasar", Status: "active", IssuedAt: time.Now()}, nil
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
	// Every operation documents the shared failure contract.
	for _, route := range Routes() {
		start := strings.Index(spec, "\n  "+route.Path+":")
		block := spec[start:]
		if next := strings.Index(block[1:], "\n  /api/"); next >= 0 {
			block = block[:next+1]
		}
		if next := strings.Index(block, "\ncomponents:"); next >= 0 {
			block = block[:next]
		}
		for _, code := range []string{"'405'", "'429'", "'500'"} {
			if !strings.Contains(block, code) {
				t.Fatalf("route %s tidak mendokumentasikan %s", route.Path, code)
			}
		}
		if route.Access != "public" && !strings.Contains(block, "'403'") {
			t.Fatalf("route %s tidak mendokumentasikan 403", route.Path)
		}
		if route.Access == "public" && strings.Contains(block, "'401'") {
			t.Fatalf("route publik %s tidak boleh mendokumentasikan 401", route.Path)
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

func TestHealthPublicAndDegradedWithoutLogin(t *testing.T) {
	h, _, _ := testHandler(true)
	rec := serve(h, nil, http.MethodGet, "/api/v1/health")
	if rec.Code != http.StatusOK {
		t.Fatalf("health tanpa login status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	h.deps.DB = fakeDB{err: errors.New("down")}
	rec = serve(h, nil, http.MethodGet, "/api/v1/health")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("health DB mati tanpa login status = %d, want 503 (bukan 401)", rec.Code)
	}
}

func TestAudienceInternalFilterExplicit403ForExternal(t *testing.T) {
	h, _, _ := testHandler(true)
	rec := serve(h, learner("external"), http.MethodGet, "/api/v1/courses?audience=internal")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("audience=internal eksternal status = %d, want 403 eksplisit; body=%s", rec.Code, rec.Body)
	}
	rec = serve(h, learner("internal"), http.MethodGet, "/api/v1/courses?audience=internal")
	if rec.Code != http.StatusOK {
		t.Fatalf("audience=internal internal status = %d, want 200", rec.Code)
	}
	// topic/code conflict is a 400, code alone is the clear alias.
	rec = serve(h, learner("internal"), http.MethodGet, "/api/v1/courses?topic=AI-101&code=XX-9")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("topic/code konflik status = %d, want 400", rec.Code)
	}
}

func TestCourseSchedulesLinkOnlyForEntitled(t *testing.T) {
	h, _, _ := testHandler(true)
	// User 5 is enrolled (fake), user 6 is not.
	enrolled := learner("external")
	rec := serve(h, enrolled, http.MethodGet, "/api/v1/courses/ai-dasar/schedules")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "meet.example.test") {
		t.Fatalf("peserta enrolled harus melihat link: %d %s", rec.Code, rec.Body)
	}
	other := learner("external")
	other.UserID = 6
	rec = serve(h, other, http.MethodGet, "/api/v1/courses/ai-dasar/schedules")
	if rec.Code != http.StatusOK {
		t.Fatalf("jadwal non-enrolled status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "meet.example.test") || strings.Contains(rec.Body.String(), "location_or_link") {
		t.Fatalf("link meeting bocor ke non-enrolled: %s", rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"meta"`) {
		t.Fatalf("respons jadwal tanpa meta pagination: %s", rec.Body)
	}
}

func TestRateLimit429WithRetryAfter(t *testing.T) {
	h, _, _ := testHandler(true)
	h.limiter = web.NewRateLimiter(2, time.Minute)
	for i := 0; i < 2; i++ {
		if rec := serve(h, learner("internal"), http.MethodGet, "/api/v1/courses"); rec.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200", i, rec.Code)
		}
	}
	rec := serve(h, learner("internal"), http.MethodGet, "/api/v1/courses")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("request ke-3 status = %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatalf("429 tanpa header Retry-After")
	}
}

// TestAPIViaFullWebRouter proves the JSON contract survives the real router:
// must-change-password gets 403 JSON (not a 303 HTML redirect) and a POST
// without CSRF token gets 405 JSON (not 403 HTML).
func TestAPIViaFullWebRouter(t *testing.T) {
	h, _, _ := testHandler(true)
	mustChange := &web.Principal{UserID: 8, Category: "internal", Status: "active", MustChangePassword: true, Roles: []string{web.RoleLearner}}
	normal := learner("internal")
	resolver := stubResolver{byToken: map[string]*web.Principal{"tok-must": mustChange, "tok-ok": normal}}
	router := web.NewRouter(web.Dependencies{
		SessionCookieName: "inpartner_session",
		SessionResolver:   resolver,
		RegisterAPIRoutes: func(r chi.Router) { h.RegisterRoutes(r) },
	})
	do := func(method, path, cookie string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: "inpartner_session", Value: cookie})
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	rec := do(http.MethodGet, "/api/v1/courses", "tok-must")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "password_change_required") {
		t.Fatalf("must-change via router penuh = %d %s, want 403 JSON", rec.Code, rec.Body)
	}
	rec = do(http.MethodPost, "/api/v1/courses", "tok-ok")
	if rec.Code != http.StatusMethodNotAllowed || !strings.Contains(rec.Body.String(), "method_not_allowed") {
		t.Fatalf("POST tanpa CSRF via router penuh = %d %s, want 405 JSON", rec.Code, rec.Body)
	}
	rec = do(http.MethodGet, "/api/v1/health", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("health publik via router penuh = %d, want 200", rec.Code)
	}
}

type stubResolver struct{ byToken map[string]*web.Principal }

func (s stubResolver) ResolveSession(_ context.Context, raw string) (*web.Principal, error) {
	return s.byToken[raw], nil
}

// TestEveryRouteReachable hits each registered GET route (with example path
// params) through the real handler so a documented-but-unregistered route
// fails here, not in production.
func TestEveryRouteReachable(t *testing.T) {
	h, _, _ := testHandler(true)
	replacer := strings.NewReplacer("{slug}", "ai-dasar", "{token}", "tok-123", "{file}", "docs.css")
	for _, route := range Routes() {
		path := replacer.Replace(route.Path)
		p := admin()
		if route.Access == "public" {
			p = nil
		}
		rec := serve(h, p, http.MethodGet, path)
		if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
			t.Fatalf("route %s %s -> %d; body=%s", route.Method, path, rec.Code, rec.Body)
		}
	}
}

type failingAuditor struct{ err error }

func (f failingAuditor) AuditEvent(context.Context, int64, string, string, map[string]any, string) error {
	return f.err
}

func TestAdminReadFailsClosedWhenAuditFails(t *testing.T) {
	h, _, _ := testHandler(true)
	h.deps.Auditor = failingAuditor{err: errors.New("audit down")}

	for _, path := range []string{
		"/api/v1/admin/schedules",
		"/api/v1/admin/enrollments",
		"/api/v1/admin/reports/overview",
	} {
		rec := serve(h, admin(), http.MethodGet, path)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("%s status = %d, want 500 when audit fails; body=%s", path, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), `"data"`) {
			t.Fatalf("%s leaked data payload despite audit failure: %s", path, rec.Body)
		}
	}
}
