// Package api exposes a read-only internal JSON API under /api/v1 plus
// OpenAPI documentation under /api/docs. It reuses the same service layer
// as the web UI so business rules (audience, enrollment, reporting) are
// never duplicated. There are no write endpoints and no public API keys:
// callers authenticate with the existing session cookie, admin endpoints
// require an admin role, and learner endpoints only return the caller's
// own data.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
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

// CourseService is the read-only course surface used by the API.
type CourseService interface {
	ListCatalogCards(ctx context.Context, viewer *web.Principal, f course.CatalogFilter) (course.CatalogResult, error)
	GetPublishedBySlug(ctx context.Context, slug string, viewer *web.Principal) (course.Course, error)
	GetPublicSyllabus(ctx context.Context, courseID int64) ([]course.CatalogSyllabusModule, error)
	ListInstructors(ctx context.Context, courseID int64) ([]course.InstructorInfo, error)
}

// ScheduleService is the read-only schedule surface used by the API.
type ScheduleService interface {
	ListAdminPaged(ctx context.Context, courseID int64, statusFilter string, upcoming bool, page, pageSize int) ([]schedule.Schedule, int, error)
	ListForViewer(ctx context.Context, courseID int64, viewer *web.Principal) ([]schedule.Schedule, error)
}

// EnrollmentService is the read-only enrollment surface used by the API.
type EnrollmentService interface {
	ListAdmin(ctx context.Context, courseID int64, statusFilter, search string, page, pageSize int) ([]enrollment.EnrollmentRow, int, error)
}

// ProgressService is the read-only learner progress surface used by the API.
type ProgressService interface {
	ListLearnerProgress(ctx context.Context, userID int64) ([]progress.LearnerProgressItem, error)
}

// ReportService is the read-only reporting surface used by the API.
type ReportService interface {
	GetAdminOverview(ctx context.Context) (report.OverviewMetrics, error)
}

// CertificateService is the read-only certificate surface used by the API.
type CertificateService interface {
	GetByVerificationToken(ctx context.Context, token string) (certificate.Certificate, error)
}

// Pinger checks database availability for the health endpoint.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Dependencies groups the services the API handler needs.
type Dependencies struct {
	Courses      CourseService
	Schedules    ScheduleService
	Enrollments  EnrollmentService
	Progress     ProgressService
	Reports      ReportService
	Certificates CertificateService
	DB           Pinger
	// Auditor, when set, records sensitive admin reads (enrollments,
	// schedules, overview). Optional so unit fakes need not implement it.
	Auditor Auditor
	// DocsEnabled gates /api/docs and /api/openapi.yaml. Production
	// defaults to disabled unless API_DOCS_ENABLED=true.
	DocsEnabled bool
}

// Auditor records a sensitive-read audit event.
type Auditor interface {
	AuditEvent(ctx context.Context, actorID int64, action, entityType string, metadata map[string]any, ip string) error
}

// Handler serves the internal read-only API.
type Handler struct {
	deps    Dependencies
	limiter *web.RateLimiter
}

// NewHandler constructs an API Handler.
func NewHandler(deps Dependencies) *Handler {
	return &Handler{deps: deps, limiter: web.NewRateLimiter(300, time.Minute)}
}

// Limiter returns the API rate limiter so the server can run periodic cleanup.
func (h *Handler) Limiter() *web.RateLimiter {
	return h.limiter
}

// Route describes one registered API operation. It is the single registry
// behind the docs page and the contract test that keeps openapi.yaml in
// sync with the router.
type Route struct {
	Method  string
	Path    string
	Summary string
	Access  string // "login", "admin", or "docs"
	Params  []Param
}

// Param describes one path/query parameter shown on the docs page.
type Param struct {
	Name     string
	In       string // "path" or "query"
	Required bool
	Example  string
}

// Routes returns every API operation this handler registers.
func Routes() []Route {
	return []Route{
		{Method: http.MethodGet, Path: "/api/v1/health", Summary: "Status API dan database (publik, tanpa data sensitif)", Access: "public"},
		{Method: http.MethodGet, Path: "/api/v1/courses", Summary: "Katalog kursus terbit (audience ditegakkan)", Access: "login", Params: []Param{
			{Name: "q", In: "query", Example: "ai"},
			{Name: "topic", In: "query"},
			{Name: "code", In: "query"},
			{Name: "audience", In: "query", Example: "public"},
			{Name: "sort", In: "query", Example: "title_asc"},
			{Name: "page", In: "query", Example: "1"},
			{Name: "page_size", In: "query", Example: "20"},
		}},
		{Method: http.MethodGet, Path: "/api/v1/courses/{slug}", Summary: "Detail kursus terbit + silabus + instruktur", Access: "login", Params: []Param{
			{Name: "slug", In: "path", Required: true},
		}},
		{Method: http.MethodGet, Path: "/api/v1/courses/{slug}/schedules", Summary: "Jadwal satu kursus terbit (link hanya untuk yang berhak)", Access: "login", Params: []Param{
			{Name: "slug", In: "path", Required: true},
			{Name: "page", In: "query", Example: "1"},
			{Name: "page_size", In: "query", Example: "20"},
		}},
		{Method: http.MethodGet, Path: "/api/v1/me/enrollments", Summary: "Enrollment dan progres milik pengguna login", Access: "login", Params: []Param{
			{Name: "page", In: "query", Example: "1"},
			{Name: "page_size", In: "query", Example: "20"},
		}},
		{Method: http.MethodGet, Path: "/api/v1/certificates/verify/{token}", Summary: "Verifikasi sertifikat berdasarkan token", Access: "login", Params: []Param{
			{Name: "token", In: "path", Required: true},
		}},
		{Method: http.MethodGet, Path: "/api/v1/admin/schedules", Summary: "Semua jadwal pelatihan (admin)", Access: "admin", Params: []Param{
			{Name: "course_id", In: "query"},
			{Name: "status", In: "query", Example: "scheduled"},
			{Name: "upcoming", In: "query", Example: "true"},
			{Name: "page", In: "query", Example: "1"},
			{Name: "page_size", In: "query", Example: "20"},
		}},
		{Method: http.MethodGet, Path: "/api/v1/admin/enrollments", Summary: "Semua enrollment peserta (admin)", Access: "admin", Params: []Param{
			{Name: "course_id", In: "query"},
			{Name: "status", In: "query", Example: "active"},
			{Name: "q", In: "query"},
			{Name: "page", In: "query", Example: "1"},
			{Name: "page_size", In: "query", Example: "20"},
		}},
		{Method: http.MethodGet, Path: "/api/v1/admin/reports/overview", Summary: "Ringkasan KPI platform (admin)", Access: "admin"},
		{Method: http.MethodGet, Path: "/api/docs", Summary: "Dokumentasi API internal (halaman ini)", Access: "docs"},
		{Method: http.MethodGet, Path: "/api/docs/assets/{file}", Summary: "Aset CSS/JS halaman dokumentasi", Access: "docs", Params: []Param{
			{Name: "file", In: "path", Required: true, Example: "docs.css"},
		}},
		{Method: http.MethodGet, Path: "/api/openapi.yaml", Summary: "Spesifikasi OpenAPI 3.0", Access: "docs"},
	}
}

// RegisterRoutes mounts the API under /api on the web router, inheriting
// session loading from the parent group.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Route("/api", func(api chi.Router) {
		api.Use(h.noStore)
		api.NotFound(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusNotFound, "not_found", "Endpoint API tidak ditemukan.")
		})
		api.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "API internal bersifat read-only; hanya GET yang didukung.")
		})

		// Health is public and minimal (status/database/version only) so
		// load balancers see 503 when the DB is down instead of 401.
		api.With(h.rateLimit).Get("/v1/health", h.health)

		api.Group(func(v1 chi.Router) {
			v1.Use(h.requireAuth)
			v1.Use(h.rateLimit)
			v1.Get("/v1/courses", h.listCourses)
			v1.Get("/v1/courses/{slug}", h.courseDetail)
			v1.Get("/v1/courses/{slug}/schedules", h.courseSchedules)
			v1.Get("/v1/me/enrollments", h.myEnrollments)
			v1.Get("/v1/certificates/verify/{token}", h.verifyCertificate)

			v1.Group(func(admin chi.Router) {
				admin.Use(h.requireAdmin)
				admin.Get("/v1/admin/schedules", h.adminSchedules)
				admin.Get("/v1/admin/enrollments", h.adminEnrollments)
				admin.Get("/v1/admin/reports/overview", h.reportOverview)
			})
		})

		api.Group(func(docs chi.Router) {
			docs.Use(h.docsGuard)
			docs.Use(h.requireAuth)
			docs.Use(h.requireAdmin)
			docs.Use(h.rateLimit)
			docs.Get("/docs", h.docsPage)
			docs.Get("/docs/assets/{file}", h.docsAsset)
			docs.Get("/openapi.yaml", h.openAPISpec)
		})
	})
}

func (h *Handler) noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// requireAuth answers 401 JSON instead of the web redirect to /login.
func (h *Handler) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := web.PrincipalFromContext(r.Context())
		if p == nil || p.Status != "active" {
			writeError(w, http.StatusUnauthorized, "unauthorized", "Login diperlukan untuk mengakses API internal.")
			return
		}
		if p.MustChangePassword {
			writeError(w, http.StatusForbidden, "password_change_required", "Ganti password terlebih dahulu sebelum memakai API.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := web.PrincipalFromContext(r.Context())
		if p == nil || !p.IsAdmin() {
			writeError(w, http.StatusForbidden, "forbidden", "Endpoint ini hanya untuk super admin dan admin pembelajaran.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// docsGuard hides the documentation entirely (404) when disabled, so a
// production deployment does not advertise the API surface.
func (h *Handler) docsGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.deps.DocsEnabled {
			writeError(w, http.StatusNotFound, "not_found", "Endpoint API tidak ditemukan.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) rateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := web.PrincipalFromContext(r.Context())
		key := web.ClientIP(r)
		if p != nil {
			key = strconv.FormatInt(p.UserID, 10) + "|" + key
		}
		if !h.limiter.TryAcquire(key) {
			retry := int(h.limiter.RetryAfter(key).Seconds()) + 1
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			writeError(w, http.StatusTooManyRequests, "rate_limited", "Terlalu banyak permintaan API; coba lagi sebentar lagi.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	dbState := "up"
	status := http.StatusOK
	if h.deps.DB == nil {
		dbState, status = "down", http.StatusServiceUnavailable
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := h.deps.DB.Ping(ctx); err != nil {
			dbState, status = "down", http.StatusServiceUnavailable
		}
	}
	appState := "ok"
	if status != http.StatusOK {
		appState = "degraded"
	}
	writeJSON(w, status, map[string]any{
		"data": map[string]string{"status": appState, "database": dbState, "version": "v1"},
	})
}

func (h *Handler) listCourses(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	q := r.URL.Query()
	page, pageSize, err := parsePagination(q.Get("page"), q.Get("page_size"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	audience := strings.ToLower(strings.TrimSpace(q.Get("audience")))
	if audience != "" && audience != "public" && audience != "internal" {
		writeError(w, http.StatusBadRequest, "invalid_filter", "Parameter audience harus public atau internal.")
		return
	}
	sortBy := strings.ToLower(strings.TrimSpace(q.Get("sort")))
	switch sortBy {
	case "", "newest", "lessons_desc", "seats_desc", "title_asc":
	default:
		writeError(w, http.StatusBadRequest, "invalid_filter", "Parameter sort tidak dikenal.")
		return
	}
	if audience == "internal" && p.ViewerCategory() != "internal" && !p.IsInstructor() {
		writeError(w, http.StatusForbidden, "audience_forbidden", "Filter audience=internal hanya untuk pengguna internal, admin, atau instruktur yang ditugaskan.")
		return
	}
	search := strings.TrimSpace(q.Get("q"))
	// topic is the exact course code (legacy name); code is the clear alias.
	topic := strings.TrimSpace(q.Get("topic"))
	if code := strings.TrimSpace(q.Get("code")); code != "" {
		if topic != "" && !strings.EqualFold(topic, code) {
			writeError(w, http.StatusBadRequest, "invalid_filter", "Parameter topic dan code bertentangan; gunakan salah satu (keduanya berarti kode kursus persis).")
			return
		}
		topic = code
	}
	if len(search) > 100 || len(topic) > 100 {
		writeError(w, http.StatusBadRequest, "invalid_filter", "Parameter q/topic maksimal 100 karakter.")
		return
	}
	res, err := h.deps.Courses.ListCatalogCards(r.Context(), p, course.CatalogFilter{
		Search: search, Topic: topic, Audience: audience, Sort: sortBy, Page: page, PageSize: pageSize,
	})
	if err != nil {
		h.internalError(w, r, "list courses", err)
		return
	}
	items := make([]courseCardDTO, 0, len(res.Items))
	for _, card := range res.Items {
		items = append(items, toCourseCardDTO(card))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": items,
		"meta": pageMeta(page, pageSize, res.TotalFiltered),
	})
}

func (h *Handler) courseDetail(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	slug := strings.TrimSpace(chi.URLParam(r, "slug"))
	if slug == "" || len(slug) > 200 {
		writeError(w, http.StatusBadRequest, "invalid_slug", "Slug kursus tidak valid.")
		return
	}
	c, err := h.deps.Courses.GetPublishedBySlug(r.Context(), slug, p)
	if errors.Is(err, course.ErrNotFound) || errors.Is(err, course.ErrForbidden) {
		writeError(w, http.StatusNotFound, "course_not_found", "Kursus tidak ditemukan atau tidak tersedia untuk akun Anda.")
		return
	}
	if err != nil {
		h.internalError(w, r, "get course", err)
		return
	}
	syllabus, err := h.deps.Courses.GetPublicSyllabus(r.Context(), c.ID)
	if err != nil {
		h.internalError(w, r, "get syllabus", err)
		return
	}
	instructors, err := h.deps.Courses.ListInstructors(r.Context(), c.ID)
	if err != nil {
		h.internalError(w, r, "list instructors", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": toCourseDetailDTO(c, syllabus, instructors)})
}

func (h *Handler) courseSchedules(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	slug := strings.TrimSpace(chi.URLParam(r, "slug"))
	if slug == "" || len(slug) > 200 {
		writeError(w, http.StatusBadRequest, "invalid_slug", "Slug kursus tidak valid.")
		return
	}
	// Audience gate first: schedules of an internal-only course must not
	// leak to external learners.
	c, err := h.deps.Courses.GetPublishedBySlug(r.Context(), slug, p)
	if errors.Is(err, course.ErrNotFound) || errors.Is(err, course.ErrForbidden) {
		writeError(w, http.StatusNotFound, "course_not_found", "Kursus tidak ditemukan atau tidak tersedia untuk akun Anda.")
		return
	}
	if err != nil {
		h.internalError(w, r, "get course", err)
		return
	}
	page, pageSize, err := parsePagination(r.URL.Query().Get("page"), r.URL.Query().Get("page_size"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	items, err := h.deps.Schedules.ListForViewer(r.Context(), c.ID, p)
	if err != nil {
		h.internalError(w, r, "list course schedules", err)
		return
	}
	total := len(items)
	start, end := pageBounds(page, pageSize, total)
	dtos := make([]scheduleDTO, 0, end-start)
	for _, s := range items[start:end] {
		dtos = append(dtos, toScheduleDTO(s))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": dtos, "meta": pageMeta(page, pageSize, total)})
}

func (h *Handler) myEnrollments(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	page, pageSize, err := parsePagination(r.URL.Query().Get("page"), r.URL.Query().Get("page_size"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	items, err := h.deps.Progress.ListLearnerProgress(r.Context(), p.UserID)
	if err != nil {
		h.internalError(w, r, "list my enrollments", err)
		return
	}
	total := len(items)
	start, end := pageBounds(page, pageSize, total)
	dtos := make([]myEnrollmentDTO, 0, end-start)
	for _, item := range items[start:end] {
		dtos = append(dtos, toMyEnrollmentDTO(item))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": dtos, "meta": pageMeta(page, pageSize, total)})
}

func pageBounds(page, pageSize, total int) (int, int) {
	start := (page - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return start, end
}

func (h *Handler) verifyCertificate(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(chi.URLParam(r, "token"))
	if token == "" || len(token) > 200 {
		writeError(w, http.StatusBadRequest, "invalid_token", "Token verifikasi tidak valid.")
		return
	}
	cert, err := h.deps.Certificates.GetByVerificationToken(r.Context(), token)
	if errors.Is(err, certificate.ErrNotFound) {
		writeError(w, http.StatusNotFound, "certificate_not_found", "Sertifikat tidak ditemukan.")
		return
	}
	if err != nil {
		h.internalError(w, r, "verify certificate", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": toCertificateVerifyDTO(cert)})
}

func (h *Handler) adminSchedules(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, pageSize, err := parsePagination(q.Get("page"), q.Get("page_size"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	courseID, err := parseOptionalID(q.Get("course_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_filter", "Parameter course_id harus bilangan bulat positif.")
		return
	}
	status := strings.ToLower(strings.TrimSpace(q.Get("status")))
	switch status {
	case "", "scheduled", "ongoing", "completed", "cancelled":
	default:
		writeError(w, http.StatusBadRequest, "invalid_filter", "Parameter status jadwal tidak dikenal.")
		return
	}
	upcoming := false
	if raw := strings.TrimSpace(q.Get("upcoming")); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_filter", "Parameter upcoming harus true atau false.")
			return
		}
		upcoming = parsed
	}
	items, total, err := h.deps.Schedules.ListAdminPaged(r.Context(), courseID, status, upcoming, page, pageSize)
	if err != nil {
		h.internalError(w, r, "list schedules", err)
		return
	}
	if err := h.auditAdminRead(r, "api.admin_schedules_read", map[string]any{"course_id": courseID, "status": status, "total": total}); err != nil {
		h.internalError(w, r, "audit admin schedules read", err)
		return
	}
	dtos := make([]scheduleDTO, 0, len(items))
	for _, s := range items {
		dtos = append(dtos, toScheduleDTO(s))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": dtos,
		"meta": pageMeta(page, pageSize, total),
	})
}

func (h *Handler) adminEnrollments(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, pageSize, err := parsePagination(q.Get("page"), q.Get("page_size"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_pagination", err.Error())
		return
	}
	courseID, err := parseOptionalID(q.Get("course_id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_filter", "Parameter course_id harus bilangan bulat positif.")
		return
	}
	status := strings.ToLower(strings.TrimSpace(q.Get("status")))
	switch status {
	case "", "active", "completed", "dropped":
	default:
		writeError(w, http.StatusBadRequest, "invalid_filter", "Parameter status enrollment tidak dikenal.")
		return
	}
	search := strings.TrimSpace(q.Get("q"))
	if len(search) > 100 {
		writeError(w, http.StatusBadRequest, "invalid_filter", "Parameter q maksimal 100 karakter.")
		return
	}
	rows, total, err := h.deps.Enrollments.ListAdmin(r.Context(), courseID, status, search, page, pageSize)
	if err != nil {
		h.internalError(w, r, "list enrollments", err)
		return
	}
	if err := h.auditAdminRead(r, "api.admin_enrollments_read", map[string]any{"course_id": courseID, "status": status, "total": total}); err != nil {
		h.internalError(w, r, "audit admin enrollments read", err)
		return
	}
	dtos := make([]adminEnrollmentDTO, 0, len(rows))
	for _, row := range rows {
		dtos = append(dtos, toAdminEnrollmentDTO(row))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": dtos,
		"meta": pageMeta(page, pageSize, total),
	})
}

func (h *Handler) reportOverview(w http.ResponseWriter, r *http.Request) {
	metrics, err := h.deps.Reports.GetAdminOverview(r.Context())
	if err != nil {
		h.internalError(w, r, "report overview", err)
		return
	}
	if err := h.auditAdminRead(r, "api.admin_overview_read", nil); err != nil {
		h.internalError(w, r, "audit admin overview read", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": toOverviewDTO(metrics)})
}

func (h *Handler) auditAdminRead(r *http.Request, action string, metadata map[string]any) error {
	if h.deps.Auditor == nil {
		return nil
	}
	p := web.PrincipalFromContext(r.Context())
	if p == nil {
		return nil
	}
	if err := h.deps.Auditor.AuditEvent(r.Context(), p.UserID, action, "api", metadata, web.ClientIP(r)); err != nil {
		slog.Warn("audit api admin read failed", "action", action, "error", err)
		return err
	}
	return nil
}

func (h *Handler) internalError(w http.ResponseWriter, r *http.Request, op string, err error) {
	slog.Error("api request failed", "op", op, "path", web.RedactSensitivePath(r.URL.Path), "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "Terjadi kesalahan sistem; coba lagi nanti.")
}

const (
	maxPage     = 1000
	maxPageSize = 50
)

func parsePagination(pageRaw, sizeRaw string) (int, int, error) {
	page, size := 1, 20
	if strings.TrimSpace(pageRaw) != "" {
		v, err := strconv.Atoi(strings.TrimSpace(pageRaw))
		if err != nil || v < 1 || v > maxPage {
			return 0, 0, errors.New("Parameter page harus bilangan 1-1000.")
		}
		page = v
	}
	if strings.TrimSpace(sizeRaw) != "" {
		v, err := strconv.Atoi(strings.TrimSpace(sizeRaw))
		if err != nil || v < 1 || v > maxPageSize {
			return 0, 0, errors.New("Parameter page_size harus bilangan 1-50.")
		}
		size = v
	}
	return page, size, nil
}

func parseOptionalID(raw string) (int64, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || v <= 0 {
		return 0, errors.New("invalid id")
	}
	return v, nil
}

func pageMeta(page, pageSize, total int) map[string]any {
	totalPages := 0
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	return map[string]any{
		"page": page, "page_size": pageSize, "total": total, "total_pages": totalPages,
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}
