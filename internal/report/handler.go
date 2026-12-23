package report

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/course"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves admin reports, CSV export, audit log inspection, super_admin settings, and instructor course reports.
type Handler struct {
	svc           *Service
	courseSvc     *course.Service
	exportLimiter *web.RateLimiter
}

// NewHandler constructs a report Handler.
func NewHandler(svc *Service, courseSvc *course.Service) *Handler {
	return &Handler{
		svc:           svc,
		courseSvc:     courseSvc,
		exportLimiter: web.NewRateLimiter(10, 5*time.Minute),
	}
}

// RegisterRoutes mounts reporting, audit log, and system settings routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Group(func(admin chi.Router) {
		admin.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin))
		admin.Get("/admin/reports", h.adminReports)
		admin.Post("/admin/reports/export.csv", h.exportCSV)
		admin.Get("/admin/audit-logs", h.auditLogs)
	})

	r.Group(func(super chi.Router) {
		super.Use(web.RequireRole(web.RoleSuperAdmin))
		super.Get("/admin/settings", h.showSettings)
		super.Post("/admin/settings", h.updateSettings)
	})

	r.Group(func(inst chi.Router) {
		inst.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin, web.RoleInstructor))
		inst.Get("/instructor/courses/{courseID}/report", h.instructorCourseReport)
	})
}

// failReport renders a service error with the right status: ErrValidation is
// a 400 showing the validation message, anything else is logged and a 500.
func failReport(w http.ResponseWriter, r *http.Request, err error, logMsg, userMsg, backURL string) {
	if errors.Is(err, ErrValidation) {
		// Back to the report page so the admin can fix the filter.
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Filter Tidak Valid", err.Error(), "/admin/reports"))
		return
	}
	slog.Error(logMsg, "error", err)
	web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", userMsg, backURL))
}

func (h *Handler) adminReports(w http.ResponseWriter, r *http.Request) {
	f, err := readReportFilter(r)
	if err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Filter Tidak Valid", err.Error(), "/admin/reports"))
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	const pageSize = 25

	overview, err := h.svc.GetAdminOverview(r.Context())
	if err != nil {
		slog.Error("load admin overview failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat ringkasan laporan.", "/dashboard"))
		return
	}

	courseRows, err := h.svc.ListCourseSummaries(r.Context(), f)
	if err != nil {
		failReport(w, r, err, "list course report summaries failed", "Gagal memuat ringkasan per kursus.", "/dashboard")
		return
	}

	enrollRows, total, err := h.svc.ListEnrollmentReport(r.Context(), f, page, pageSize)
	if err != nil {
		failReport(w, r, err, "list enrollment report failed", "Gagal memuat laporan pendaftaran.", "/dashboard")
		return
	}

	courses, err := h.courseSvc.ListAllMinimal(r.Context())
	if err != nil {
		slog.Error("list courses for report filter failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat daftar kursus.", "/dashboard"))
		return
	}

	vm := AdminReportVM{
		Overview:       overview,
		CourseRows:     courseRows,
		EnrollmentRows: enrollRows,
		Courses:        courses,
		Filter:         f,
		Page:           page,
		PageSize:       pageSize,
		Total:          total,
	}
	if web.IsHTMX(r) {
		web.Render(w, r, http.StatusOK, AdminReportBodyPartial(vm))
		return
	}
	web.Render(w, r, http.StatusOK, AdminReportsPage(vm))
}

// countingWriter tracks how many bytes reached the client so exportCSV can
// tell whether an error happened before any CSV was sent (error page still
// possible) or mid-stream (status already committed, log only).
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func (h *Handler) exportCSV(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	if h.exportLimiter != nil {
		key := "exp:u:" + strconv.FormatInt(p.UserID, 10)
		if !h.exportLimiter.TryAcquire(key) {
			w.Header().Set("Retry-After", strconv.Itoa(int(h.exportLimiter.RetryAfter(key).Seconds())+1))
			web.Render(w, r, http.StatusTooManyRequests, web.ErrorPage(
				"429: Terlalu Banyak Ekspor",
				"Batas ekspor laporan CSV tercapai. Silakan tunggu beberapa menit lalu coba lagi.",
				"/admin/reports"))
			return
		}
	}
	f, err := readReportFilter(r)
	if err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Filter Tidak Valid", err.Error(), "/admin/reports"))
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="laporan-enrollment-inpartner-lms.csv"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")

	// Stream every filtered row; ExportEnrollmentsCSV fetches the first
	// chunk before writing, so validation/query errors arrive with zero
	// bytes sent and can still become a proper error response.
	out := &countingWriter{w: w}
	if _, err := h.svc.ExportEnrollmentsCSV(r.Context(), p.UserID, f, out, web.ClientIP(r)); err != nil {
		if out.n > 0 {
			slog.Error("export enrollments csv truncated mid-stream", "bytes_written", out.n, "error", err)
			return
		}
		w.Header().Del("Content-Type")
		w.Header().Del("Content-Disposition")
		failReport(w, r, err, "export enrollments csv failed", "Gagal mengekspor laporan CSV.", "/admin/reports")
	}
}

func (h *Handler) instructorCourseReport(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err := strconv.ParseInt(chi.URLParam(r, "courseID"), 10, 64)
	if err != nil || courseID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID kursus tidak valid.", "/instructor/courses"))
		return
	}

	c, err := h.courseSvc.GetByID(r.Context(), courseID)
	if errors.Is(err, course.ErrNotFound) {
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("Kursus Tidak Ditemukan", "Kursus tidak ditemukan.", "/instructor/courses"))
		return
	}
	if err != nil {
		slog.Error("load course for instructor report failed", "course_id", courseID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat kursus.", "/instructor/courses"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, courseID)
	if err != nil {
		slog.Error("check instructor course access failed", "course_id", courseID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memeriksa akses laporan kursus.", "/instructor/courses"))
		return
	}
	if !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk melihat laporan kursus ini.", "/instructor/courses"))
		return
	}

	rep, err := h.svc.GetInstructorCourseReport(r.Context(), courseID)
	if err != nil {
		slog.Error("load instructor course report failed", "course_id", courseID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat laporan kursus.", "/instructor/courses"))
		return
	}

	web.Render(w, r, http.StatusOK, InstructorReportPage(c, rep))
}

func (h *Handler) auditLogs(w http.ResponseWriter, r *http.Request) {
	action := strings.TrimSpace(r.URL.Query().Get("action"))
	entity := strings.TrimSpace(r.URL.Query().Get("entity"))
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	const pageSize = 30

	viewerIsSuperAdmin := false
	if principal := web.PrincipalFromContext(r.Context()); principal != nil {
		viewerIsSuperAdmin = principal.HasRole(web.RoleSuperAdmin)
	}
	if principal := web.PrincipalFromContext(r.Context()); principal != nil {
		if err := h.svc.AuditEvent(r.Context(), principal.UserID, "audit.logs_viewed", "audit_log",
			map[string]any{"action_filter": action, "entity_filter": entity}, web.ClientIP(r)); err != nil {
			slog.Error("audit log view audit write failed", "user_id", principal.UserID, "error", err)
			web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal mencatat audit akses log.", "/dashboard"))
			return
		}
	}
	items, total, err := h.svc.ListAuditLogs(r.Context(), viewerIsSuperAdmin, action, entity, search, page, pageSize)
	if err != nil {
		slog.Error("list audit logs failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat catatan audit.", "/dashboard"))
		return
	}

	vm := AuditLogsVM{
		Items:        items,
		ActionFilter: action,
		EntityFilter: entity,
		Search:       search,
		Page:         page,
		PageSize:     pageSize,
		Total:        total,
	}
	if web.IsHTMX(r) {
		web.Render(w, r, http.StatusOK, AuditLogsTablePartial(vm))
		return
	}
	web.Render(w, r, http.StatusOK, AuditLogsPage(vm))
}

func (h *Handler) showSettings(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.ListSettings(r.Context())
	if err != nil {
		slog.Error("list system settings failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat pengaturan sistem.", "/dashboard"))
		return
	}

	flash := ""
	if r.URL.Query().Get("flash") == "saved" {
		flash = "Pengaturan sistem berhasil diperbarui."
	}
	web.Render(w, r, http.StatusOK, SettingsPage(items, flash, ""))
}

func (h *Handler) updateSettings(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		slog.Error("parse settings form failed", "error", err)
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Formulir pengaturan tidak dapat dibaca.", "/admin/settings"))
		return
	}
	values := make(map[string]string)
	for key := range allowedSettingKeys {
		if r.PostForm.Has(key) {
			values[key] = r.FormValue(key)
		}
	}

	if err := h.svc.UpdateSettings(r.Context(), p.UserID, values, web.ClientIP(r), r.FormValue("actor_password")); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrValidation) {
			status = http.StatusUnprocessableEntity
		} else {
			slog.Error("update system settings failed", "error", err)
		}
		items, listErr := h.svc.ListSettings(r.Context())
		if listErr != nil {
			slog.Error("list system settings after update failure failed", "error", listErr)
			web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat pengaturan sistem.", "/dashboard"))
			return
		}
		msg := err.Error()
		if status == http.StatusInternalServerError {
			msg = "Terjadi kesalahan sistem. Silakan coba lagi."
		}
		web.Render(w, r, status, SettingsPage(items, "", msg))
		return
	}
	web.Redirect(w, r, "/admin/settings?flash=saved")
}

// readReportFilter parses the report filter query parameters. An empty
// course_id means all courses; a non-empty one that is not a positive integer
// is an error instead of silently widening the report to every course. Date
// validity is enforced by the service (ErrValidation).
func readReportFilter(r *http.Request) (ReportFilter, error) {
	var courseID int64
	if raw := strings.TrimSpace(r.URL.Query().Get("course_id")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		// 0 is the "Semua Kursus" option, also carried by pager and export links.
		if err != nil || parsed < 0 {
			return ReportFilter{}, errors.New("filter kursus tidak valid")
		}
		courseID = parsed
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status == "" {
		status = "all"
	}
	return ReportFilter{
		CourseID: courseID,
		Status:   status,
		FromDate: strings.TrimSpace(r.URL.Query().Get("from")),
		ToDate:   strings.TrimSpace(r.URL.Query().Get("to")),
	}, nil
}
