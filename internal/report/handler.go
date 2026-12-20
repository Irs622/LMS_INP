package report

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"inpartner-lms/internal/course"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves admin reports, CSV export, audit log inspection, super_admin settings, and instructor course reports.
type Handler struct {
	svc       *Service
	courseSvc *course.Service
}

// NewHandler constructs a report Handler.
func NewHandler(svc *Service, courseSvc *course.Service) *Handler {
	return &Handler{
		svc:       svc,
		courseSvc: courseSvc,
	}
}

// RegisterRoutes mounts reporting, audit log, and system settings routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Group(func(admin chi.Router) {
		admin.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin))
		admin.Get("/admin/reports", h.adminReports)
		admin.Get("/admin/reports/export.csv", h.exportCSV)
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

func (h *Handler) adminReports(w http.ResponseWriter, r *http.Request) {
	f := readReportFilter(r)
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
		slog.Error("list course report summaries failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat ringkasan per kursus.", "/dashboard"))
		return
	}

	enrollRows, total, err := h.svc.ListEnrollmentReport(r.Context(), f, page, pageSize)
	if err != nil {
		slog.Error("list enrollment report failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat laporan enrollment.", "/dashboard"))
		return
	}

	courses, _ := h.courseSvc.ListAllMinimal(r.Context())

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

func (h *Handler) exportCSV(w http.ResponseWriter, r *http.Request) {
	f := readReportFilter(r)
	rows, _, err := h.svc.ListEnrollmentReport(r.Context(), f, 1, 5000)
	if err != nil {
		slog.Error("export enrollments csv failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal mengekspor laporan CSV.", "/admin/reports"))
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="laporan-enrollment-inpartner-lms.csv"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")

	if err := WriteReportCSVIn(w, rows, h.svc.Location()); err != nil {
		slog.Error("write enrollments csv failed", "error", err)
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
	if err != nil {
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("Kursus Tidak Ditemukan", "Kursus tidak ditemukan.", "/instructor/courses"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, courseID)
	if err != nil || !allowed {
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

	items, total, err := h.svc.ListAuditLogs(r.Context(), action, entity, search, page, pageSize)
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
	_ = r.ParseForm()
	values := make(map[string]string)
	for key := range allowedSettingKeys {
		if r.PostForm.Has(key) {
			values[key] = r.FormValue(key)
		}
	}

	if err := h.svc.UpdateSettings(r.Context(), p.UserID, values, web.ClientIP(r)); err != nil {
		items, _ := h.svc.ListSettings(r.Context())
		status := http.StatusInternalServerError
		if errors.Is(err, ErrValidation) {
			status = http.StatusUnprocessableEntity
		}
		web.Render(w, r, status, SettingsPage(items, "", err.Error()))
		return
	}
	web.Redirect(w, r, "/admin/settings?flash=saved")
}

func readReportFilter(r *http.Request) ReportFilter {
	courseID, _ := strconv.ParseInt(r.URL.Query().Get("course_id"), 10, 64)
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status == "" {
		status = "all"
	}
	return ReportFilter{
		CourseID: courseID,
		Status:   status,
		FromDate: strings.TrimSpace(r.URL.Query().Get("from")),
		ToDate:   strings.TrimSpace(r.URL.Query().Get("to")),
	}
}
