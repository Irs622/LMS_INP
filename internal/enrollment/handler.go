package enrollment

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"inpartner-lms/internal/course"
	"inpartner-lms/internal/lesson"
	"inpartner-lms/internal/schedule"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves admin enrollment management, instructor workspace, self-enrollment, and learner course player.
type Handler struct {
	svc         *Service
	courseSvc   *course.Service
	lessonSvc   *lesson.Service
	scheduleSvc *schedule.Service
}

// NewHandler constructs an enrollment Handler.
func NewHandler(svc *Service, courseSvc *course.Service, lessonSvc *lesson.Service, scheduleSvc *schedule.Service) *Handler {
	return &Handler{
		svc:         svc,
		courseSvc:   courseSvc,
		lessonSvc:   lessonSvc,
		scheduleSvc: scheduleSvc,
	}
}

// RegisterRoutes mounts enrollment, instructor, and learning player routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Group(func(admin chi.Router) {
		admin.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin))
		admin.Get("/admin/enrollments", h.listAdmin)
		admin.Post("/admin/enrollments", h.enrollByAdmin)
		admin.Post("/admin/enrollments/{id}/status", h.updateStatus)
	})

	r.Group(func(inst chi.Router) {
		inst.Use(web.RequireRole(web.RoleInstructor, web.RoleSuperAdmin, web.RoleLearningAdmin))
		inst.Get("/instructor/courses", h.instructorCourses)
		inst.Get("/instructor/courses/{courseID}/participants", h.instructorParticipants)
	})

	r.Group(func(lrn chi.Router) {
		lrn.Use(web.RequireAuth)
		lrn.Post("/courses/{id}/enroll", h.selfEnroll)
		lrn.Get("/my-courses", h.myCourses)
		lrn.Get("/learn/courses/{courseID}", h.learnCourse)
		lrn.Get("/learn/courses/{courseID}/lessons/{lessonID}", h.learnLesson)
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

	items, total, err := h.svc.ListAdmin(r.Context(), courseID, statusFilter, search, page, 20)
	if err != nil {
		slog.Error("list admin enrollments failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500 — Kesalahan Sistem", "Gagal memuat data enrollment.", "/dashboard"))
		return
	}

	courses, _ := h.courseSvc.ListAllMinimal(r.Context())
	users, _ := h.svc.ListActiveUsersMinimal(r.Context())
	schedules, _ := h.scheduleSvc.ListAll(r.Context(), 0, "all")

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "enrolled":
		flash = "Peserta berhasil didaftarkan ke kursus."
	case "status":
		flash = "Status enrollment berhasil diperbarui."
	}

	vm := AdminEnrollmentsVM{
		Items:        items,
		Courses:      courses,
		Users:        users,
		Schedules:    schedules,
		CourseFilter: courseID,
		StatusFilter: statusFilter,
		Search:       search,
		Page:         page,
		PageSize:     20,
		Total:        total,
		Flash:        flash,
		ErrorMsg:     strings.TrimSpace(r.URL.Query().Get("err")),
	}
	if web.IsHTMX(r) {
		web.Render(w, r, http.StatusOK, EnrollmentsTablePartial(vm))
		return
	}
	web.Render(w, r, http.StatusOK, AdminEnrollmentsPage(vm))
}

func (h *Handler) enrollByAdmin(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	_ = r.ParseForm()
	userID, _ := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	courseID, _ := strconv.ParseInt(r.FormValue("course_id"), 10, 64)
	var scheduleID *int64
	if rawSched := strings.TrimSpace(r.FormValue("schedule_id")); rawSched != "" {
		if id, err := strconv.ParseInt(rawSched, 10, 64); err == nil && id > 0 {
			scheduleID = &id
		}
	}

	if _, err := h.svc.Enroll(r.Context(), p.UserID, userID, courseID, scheduleID, false, web.ClientIP(r)); err != nil {
		status := mapErrorStatus(err)
		if web.IsHTMX(r) {
			http.Error(w, err.Error(), status)
			return
		}
		web.Render(w, r, status, web.ErrorPage("Gagal Mendaftarkan Peserta", err.Error(), "/admin/enrollments"))
		return
	}

	web.Redirect(w, r, "/admin/enrollments?flash=enrolled")
}

func (h *Handler) updateStatus(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	enrollID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || enrollID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400 — ID Tidak Valid", "ID enrollment tidak valid.", "/admin/enrollments"))
		return
	}
	_ = r.ParseForm()
	if err := h.svc.UpdateStatus(r.Context(), p.UserID, enrollID, r.FormValue("status"), web.ClientIP(r)); err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Mengubah Status Enrollment", err.Error(), "/admin/enrollments"))
		return
	}
	web.Redirect(w, r, "/admin/enrollments?flash=status")
}

func (h *Handler) selfEnroll(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || courseID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400 — ID Tidak Valid", "ID kursus tidak valid.", "/courses"))
		return
	}
	_ = r.ParseForm()
	var scheduleID *int64
	if rawSched := strings.TrimSpace(r.FormValue("schedule_id")); rawSched != "" {
		if id, parseErr := strconv.ParseInt(rawSched, 10, 64); parseErr == nil && id > 0 {
			scheduleID = &id
		}
	}

	if _, err := h.svc.Enroll(r.Context(), p.UserID, p.UserID, courseID, scheduleID, true, web.ClientIP(r)); err != nil {
		status := mapErrorStatus(err)
		c, getErr := h.courseSvc.GetByID(r.Context(), courseID)
		if getErr == nil && c.Status == "published" && !(c.Audience == "internal_only" && p.Category != "internal") && !web.IsHTMX(r) && status == http.StatusConflict {
			web.Redirect(w, r, fmt.Sprintf("/courses/%s?err=%s", c.Slug, url.QueryEscape(err.Error())))
			return
		}
		web.Render(w, r, status, web.ErrorPage("Gagal Mendaftar Kursus", err.Error(), "/courses"))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/learn/courses/%d", courseID))
}

func (h *Handler) instructorCourses(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	var courses []course.Course
	var err error
	if p.IsAdmin() {
		courses, err = h.courseSvc.ListAllMinimal(r.Context())
	} else {
		courses, err = h.courseSvc.ListAssignedCourses(r.Context(), p.UserID)
	}
	if err != nil {
		slog.Error("list instructor courses failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500 — Kesalahan Sistem", "Gagal memuat kursus instruktur.", "/dashboard"))
		return
	}
	web.Render(w, r, http.StatusOK, InstructorCoursesPage(courses))
}

func (h *Handler) instructorParticipants(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err := strconv.ParseInt(chi.URLParam(r, "courseID"), 10, 64)
	if err != nil || courseID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400 — ID Tidak Valid", "ID kursus tidak valid.", "/instructor/courses"))
		return
	}

	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, courseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403 — Akses Ditolak", "Anda tidak ditugaskan untuk melihat peserta kursus ini.", "/instructor/courses"))
		return
	}

	c, err := h.courseSvc.GetByID(r.Context(), courseID)
	if err != nil {
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("Kursus Tidak Ditemukan", err.Error(), "/instructor/courses"))
		return
	}
	participants, err := h.svc.ListByCourse(r.Context(), courseID)
	if err != nil {
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500 — Kesalahan Sistem", "Gagal memuat peserta.", "/instructor/courses"))
		return
	}
	schedules, _ := h.scheduleSvc.ListByCourse(r.Context(), courseID)
	web.Render(w, r, http.StatusOK, InstructorParticipantsPage(c, participants, schedules))
}

func (h *Handler) myCourses(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	cards, err := h.svc.ListLearnerCourses(r.Context(), p.UserID)
	if err != nil {
		slog.Error("list learner courses failed", "user_id", p.UserID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500 — Kesalahan Sistem", "Gagal memuat daftar kursus Anda.", "/dashboard"))
		return
	}
	web.Render(w, r, http.StatusOK, MyCoursesPage(cards))
}

func (h *Handler) learnCourse(w http.ResponseWriter, r *http.Request) {
	h.renderPlayer(w, r, 0)
}

func (h *Handler) learnLesson(w http.ResponseWriter, r *http.Request) {
	lessonID, err := strconv.ParseInt(chi.URLParam(r, "lessonID"), 10, 64)
	if err != nil || lessonID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400 — ID Tidak Valid", "ID pelajaran tidak valid.", "/my-courses"))
		return
	}
	h.renderPlayer(w, r, lessonID)
}

func (h *Handler) renderPlayer(w http.ResponseWriter, r *http.Request, selectedLessonID int64) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err := strconv.ParseInt(chi.URLParam(r, "courseID"), 10, 64)
	if err != nil || courseID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400 — ID Tidak Valid", "ID kursus tidak valid.", "/my-courses"))
		return
	}

	enrollRow, err := h.svc.GetActiveEnrollment(r.Context(), p.UserID, courseID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("403 — Akses Kursus Ditolak", "Anda tidak memiliki enrollment aktif pada kursus ini.", "/courses"))
		return
	}

	c, err := h.courseSvc.GetByID(r.Context(), courseID)
	if err != nil || c.Status != "published" {
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("Kursus Tidak Tersedia", "Kursus tidak ditemukan atau belum dipublikasikan.", "/my-courses"))
		return
	}

	curriculum, err := h.lessonSvc.ListCurriculum(r.Context(), courseID, true)
	if err != nil {
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500 — Kesalahan Sistem", "Gagal memuat materi pembelajaran.", "/my-courses"))
		return
	}

	var activeLesson *lesson.Lesson
	for _, mod := range curriculum {
		for i := range mod.Lessons {
			les := mod.Lessons[i]
			if selectedLessonID == 0 && activeLesson == nil {
				activeLesson = &les
				break
			}
			if selectedLessonID > 0 && les.ID == selectedLessonID {
				activeLesson = &les
				break
			}
		}
		if activeLesson != nil {
			break
		}
	}
	if selectedLessonID > 0 && activeLesson == nil {
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("404 — Pelajaran Tidak Ditemukan", "Pelajaran tidak ditemukan atau belum dipublikasikan pada kursus ini.", fmt.Sprintf("/learn/courses/%d", courseID)))
		return
	}

	schedules, _ := h.scheduleSvc.ListByCourse(r.Context(), courseID)
	embedURL := ""
	if activeLesson != nil && activeLesson.VideoURL != "" {
		embedURL = lesson.SafeVideoEmbedURL(activeLesson.VideoURL)
	}

	web.Render(w, r, http.StatusOK, LearningPlayerPage(PlayerVM{
		Course:       c,
		Enrollment:   enrollRow,
		Curriculum:   curriculum,
		ActiveLesson: activeLesson,
		EmbedURL:     embedURL,
		Schedules:    schedules,
	}))
}

func mapErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrAudienceForbidden), errors.Is(err, ErrSelfEnrollDisabled), errors.Is(err, ErrAccessDenied), errors.Is(err, ErrInstructorConflict):
		return http.StatusForbidden
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrAlreadyEnrolled), errors.Is(err, ErrScheduleFull), errors.Is(err, ErrAlreadyCompleted):
		return http.StatusConflict
	case errors.Is(err, ErrCourseNotPublished), errors.Is(err, ErrScheduleInvalid), errors.Is(err, ErrUserNotActive), errors.Is(err, ErrValidation):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}
