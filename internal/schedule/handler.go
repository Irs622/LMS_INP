package schedule

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/course"
	"inpartner-lms/internal/validate"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves admin schedule CRUD and admin/instructor manual attendance marking.
type Handler struct {
	svc       *Service
	courseSvc *course.Service
}

// NewHandler constructs a schedule Handler.
func NewHandler(svc *Service, courseSvc *course.Service) *Handler {
	return &Handler{svc: svc, courseSvc: courseSvc}
}

// RegisterRoutes mounts schedule and attendance routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Group(func(admin chi.Router) {
		admin.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin))
		admin.Get("/admin/schedules", h.listAdmin)
		admin.Get("/admin/schedules/new", h.showCreate)
		admin.Post("/admin/schedules", h.create)
		admin.Get("/admin/schedules/{id}/edit", h.showEdit)
		admin.Post("/admin/schedules/{id}", h.update)
		admin.Post("/admin/schedules/{id}/status", h.updateStatus)
	})

	r.Group(func(mgr chi.Router) {
		mgr.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin, web.RoleInstructor))
		mgr.Get("/manage/schedules/{id}/attendance", h.showAttendance)
		mgr.Post("/manage/schedules/{id}/attendance", h.markAttendance)
	})
}

func (h *Handler) listAdmin(w http.ResponseWriter, r *http.Request) {
	courseID, _ := strconv.ParseInt(r.URL.Query().Get("course_id"), 10, 64)
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	if statusFilter == "" {
		statusFilter = "all"
	}
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	const pageSize = 20

	items, total, err := h.svc.ListAdmin(r.Context(), courseID, statusFilter, search, page, pageSize)
	if err != nil {
		slog.Error("list schedules failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat jadwal pelatihan.", "/dashboard"))
		return
	}
	courses, _ := h.courseSvc.ListAllMinimal(r.Context())

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "created":
		flash = "Jadwal pelatihan berhasil dibuat."
	case "updated":
		flash = "Jadwal pelatihan berhasil diperbarui."
	case "status":
		flash = "Status jadwal pelatihan diperbarui."
	}

	vm := AdminSchedulesVM{
		Items:        items,
		Courses:      courses,
		CourseFilter: courseID,
		StatusFilter: statusFilter,
		Search:       search,
		Page:         page,
		PageSize:     pageSize,
		Total:        total,
		Flash:        flash,
	}
	if web.IsHTMX(r) {
		web.Render(w, r, http.StatusOK, SchedulesTablePartial(vm))
		return
	}
	web.Render(w, r, http.StatusOK, AdminSchedulesPage(vm))
}

func (h *Handler) showCreate(w http.ResponseWriter, r *http.Request) {
	courses, _ := h.courseSvc.ListAllMinimal(r.Context())
	instructors, _ := h.courseSvc.ListEligibleInstructors(r.Context())
	web.Render(w, r, http.StatusOK, ScheduleFormPage(nil, SaveInput{
		DeliveryMode: "online",
		Status:       "scheduled",
	}, courses, instructors, ""))
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	_ = r.ParseForm()
	in := readScheduleInput(r, 0)
	if _, err := h.svc.Create(r.Context(), p.UserID, in, web.ClientIP(r)); err != nil {
		courses, _ := h.courseSvc.ListAllMinimal(r.Context())
		instructors, _ := h.courseSvc.ListEligibleInstructors(r.Context())
		web.Render(w, r, mapErrorStatus(err), ScheduleFormPage(nil, in, courses, instructors, web.SafeErrorMessage(mapErrorStatus(err), err)))
		return
	}
	web.Redirect(w, r, "/admin/schedules?flash=created")
}

func (h *Handler) showEdit(w http.ResponseWriter, r *http.Request) {
	scheduleID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || scheduleID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID jadwal tidak valid.", "/admin/schedules"))
		return
	}

	sc, err := h.svc.GetByID(r.Context(), scheduleID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Jadwal Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/admin/schedules"))
		return
	}

	courses, _ := h.courseSvc.ListAllMinimal(r.Context())
	instructors, _ := h.courseSvc.ListEligibleInstructors(r.Context())
	web.Render(w, r, http.StatusOK, ScheduleFormPage(&sc, scheduleToInput(sc, h.svc.Location()), courses, instructors, ""))
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	scheduleID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || scheduleID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID jadwal tidak valid.", "/admin/schedules"))
		return
	}
	sc, err := h.svc.GetByID(r.Context(), scheduleID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Jadwal Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/admin/schedules"))
		return
	}

	_ = r.ParseForm()
	in := readScheduleInput(r, sc.CourseID)
	if err := h.svc.Update(r.Context(), p.UserID, scheduleID, in, web.ClientIP(r)); err != nil {
		courses, _ := h.courseSvc.ListAllMinimal(r.Context())
		instructors, _ := h.courseSvc.ListEligibleInstructors(r.Context())
		web.Render(w, r, mapErrorStatus(err), ScheduleFormPage(&sc, in, courses, instructors, web.SafeErrorMessage(mapErrorStatus(err), err)))
		return
	}
	web.Redirect(w, r, "/admin/schedules?flash=updated")
}

func (h *Handler) updateStatus(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	scheduleID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || scheduleID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID jadwal tidak valid.", "/admin/schedules"))
		return
	}
	_ = r.ParseForm()
	if err := h.svc.UpdateStatus(r.Context(), p.UserID, scheduleID, r.FormValue("status"), web.ClientIP(r)); err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Mengubah Status Jadwal", web.SafeErrorMessage(mapErrorStatus(err), err), "/admin/schedules"))
		return
	}
	web.Redirect(w, r, "/admin/schedules?flash=status")
}

func (h *Handler) showAttendance(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	scheduleID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || scheduleID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID jadwal tidak valid.", "/dashboard"))
		return
	}

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = web.ClampPage(page)
	sc, rows, total, err := h.svc.ListAttendanceForSchedule(r.Context(), scheduleID, page)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Jadwal Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/dashboard"))
		return
	}

	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, sc.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan pada kursus jadwal ini.", "/dashboard"))
		return
	}

	flash := ""
	if r.URL.Query().Get("flash") == "saved" {
		flash = "Kehadiran peserta berhasil disimpan."
	}
	web.Render(w, r, http.StatusOK, AttendancePage(AttendanceVM{Schedule: sc, Rows: rows, Page: page, Total: total, Flash: flash}))
}

func (h *Handler) markAttendance(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	scheduleID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || scheduleID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID jadwal tidak valid.", "/dashboard"))
		return
	}

	sc, err := h.svc.GetByID(r.Context(), scheduleID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Jadwal Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, sc.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mencatat kehadiran kursus ini.", "/dashboard"))
		return
	}

	_ = r.ParseForm()
	enrollmentID, err := strconv.ParseInt(r.FormValue("enrollment_id"), 10, 64)
	if err != nil || enrollmentID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Pendaftaran Tidak Valid", "Pendaftaran peserta tidak valid.", fmt.Sprintf("/manage/schedules/%d/attendance", scheduleID)))
		return
	}

	if err := h.svc.MarkAttendance(r.Context(), p.UserID, scheduleID, enrollmentID, r.FormValue("status"), r.FormValue("notes"), web.ClientIP(r)); err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Mencatat Kehadiran", web.SafeErrorMessage(mapErrorStatus(err), err), fmt.Sprintf("/manage/schedules/%d/attendance", scheduleID)))
		return
	}

	// Return to the page the instructor was marking.
	page, _ := strconv.Atoi(r.FormValue("page"))
	web.Redirect(w, r, fmt.Sprintf("/manage/schedules/%d/attendance?flash=saved&page=%d", scheduleID, web.ClampPage(page)))
}

func readScheduleInput(r *http.Request, defaultCourseID int64) SaveInput {
	// Invalid IDs become sentinels the service rejects, instead of silently
	// meaning "not selected" / falling back to the default course.
	courseID := defaultCourseID
	if rawCourse := strings.TrimSpace(r.FormValue("course_id")); rawCourse != "" {
		parsed, err := strconv.ParseInt(rawCourse, 10, 64)
		if err != nil || parsed <= 0 {
			courseID = -1
		} else {
			courseID = parsed
		}
	}
	instID, err := validate.OptionalID(r.FormValue("instructor_id"))
	if err != nil {
		invalid := int64(-1)
		instID = &invalid
	}
	return SaveInput{
		CourseID:       courseID,
		InstructorID:   instID,
		Title:          r.FormValue("title"),
		DeliveryMode:   r.FormValue("delivery_mode"),
		LocationOrLink: r.FormValue("location_or_link"),
		StartsAtStr:    r.FormValue("starts_at"),
		EndsAtStr:      r.FormValue("ends_at"),
		CapacityStr:    r.FormValue("capacity"),
		Status:         r.FormValue("status"),
	}
}

func scheduleToInput(sc Schedule, loc *time.Location) SaveInput {
	capStr := ""
	if sc.Capacity != nil {
		capStr = strconv.Itoa(*sc.Capacity)
	}
	return SaveInput{
		CourseID:       sc.CourseID,
		InstructorID:   sc.InstructorID,
		Title:          sc.Title,
		DeliveryMode:   sc.DeliveryMode,
		LocationOrLink: sc.LocationOrLink,
		StartsAtStr:    sc.StartsAt.In(loc).Format("2006-01-02T15:04"),
		EndsAtStr:      sc.EndsAt.In(loc).Format("2006-01-02T15:04"),
		CapacityStr:    capStr,
		Status:         sc.Status,
	}
}

func mapErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrCancelled):
		return http.StatusConflict
	case errors.Is(err, ErrValidation):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}
