package module

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"inpartner-lms/internal/course"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves course module management endpoints for admins and assigned instructors.
type Handler struct {
	svc       *Service
	courseSvc *course.Service
}

// NewHandler constructs a module Handler.
func NewHandler(svc *Service, courseSvc *course.Service) *Handler {
	return &Handler{svc: svc, courseSvc: courseSvc}
}

// RegisterRoutes mounts module routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Group(func(mgr chi.Router) {
		mgr.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin, web.RoleInstructor))
		mgr.Post("/manage/courses/{courseID}/modules", h.create)
		mgr.Post("/manage/modules/{id}", h.update)
		mgr.Post("/manage/modules/{id}/delete", h.delete)
	})
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err := strconv.ParseInt(chi.URLParam(r, "courseID"), 10, 64)
	if err != nil || courseID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID kursus tidak valid.", "/dashboard"))
		return
	}

	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, courseID)
	if err != nil {
		slog.Error("check course access failed", "course_id", courseID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memeriksa akses kursus.", "/dashboard"))
		return
	}
	if !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola kursus ini.", "/dashboard"))
		return
	}

	_ = r.ParseForm()
	sortOrder, _ := strconv.Atoi(r.FormValue("sort_order"))
	if sortOrder <= 0 {
		sortOrder = 1
	}
	isPublished := r.FormValue("is_published") == "on"

	if _, err := h.svc.Create(r.Context(), p.UserID, courseID, r.FormValue("title"), r.FormValue("description"), sortOrder, isPublished, web.ClientIP(r)); err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Membuat Modul", web.SafeErrorMessage(mapErrorStatus(err), err), fmt.Sprintf("/manage/courses/%d/curriculum", courseID)))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/courses/%d/curriculum?flash=module_saved", courseID))
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	moduleID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || moduleID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID modul tidak valid.", "/dashboard"))
		return
	}

	m, err := h.svc.GetByID(r.Context(), moduleID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Modul Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/dashboard"))
		return
	}

	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, m.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola modul ini.", "/dashboard"))
		return
	}

	_ = r.ParseForm()
	sortOrder, _ := strconv.Atoi(r.FormValue("sort_order"))
	isPublished := r.FormValue("is_published") == "on"

	if err := h.svc.Update(r.Context(), p.UserID, moduleID, r.FormValue("title"), r.FormValue("description"), sortOrder, isPublished, web.ClientIP(r)); err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Memperbarui Modul", web.SafeErrorMessage(mapErrorStatus(err), err), fmt.Sprintf("/manage/courses/%d/curriculum", m.CourseID)))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/courses/%d/curriculum?flash=module_saved", m.CourseID))
}

func (h *Handler) delete(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	moduleID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || moduleID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID modul tidak valid.", "/dashboard"))
		return
	}

	m, err := h.svc.GetByID(r.Context(), moduleID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Modul Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/dashboard"))
		return
	}

	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, m.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola modul ini.", "/dashboard"))
		return
	}

	courseID, err := h.svc.Delete(r.Context(), p.UserID, moduleID, web.ClientIP(r))
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Menghapus Modul", web.SafeErrorMessage(mapErrorStatus(err), err), fmt.Sprintf("/manage/courses/%d/curriculum", m.CourseID)))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/courses/%d/curriculum?flash=module_deleted", courseID))
}

func mapErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrInUse):
		return http.StatusConflict
	case errors.Is(err, ErrValidation):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}
