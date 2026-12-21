package progress

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves learner lesson completion and progress overview endpoints.
type Handler struct {
	svc *Service
}

// NewHandler constructs a progress Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// RegisterRoutes mounts progress routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Group(func(lrn chi.Router) {
		lrn.Use(web.RequireAuth)
		lrn.Get("/my-progress", h.myProgress)
		lrn.Post("/learn/courses/{courseID}/lessons/{lessonID}/complete", h.completeLesson)
	})
}

func (h *Handler) myProgress(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	items, err := h.svc.ListLearnerProgress(r.Context(), p.UserID)
	if err != nil {
		slog.Error("list learner progress failed", "user_id", p.UserID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat progres pembelajaran Anda.", "/dashboard"))
		return
	}
	web.Render(w, r, http.StatusOK, MyProgressPage(items))
}

func (h *Handler) completeLesson(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err1 := strconv.ParseInt(chi.URLParam(r, "courseID"), 10, 64)
	lessonID, err2 := strconv.ParseInt(chi.URLParam(r, "lessonID"), 10, 64)
	if err1 != nil || err2 != nil || courseID <= 0 || lessonID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Parameter Tidak Valid", "ID kursus atau pelajaran tidak valid.", "/my-courses"))
		return
	}

	_, justCompleted, err := h.svc.MarkLessonCompleted(r.Context(), p.UserID, courseID, lessonID, web.ClientIP(r))
	if err != nil {
		status := http.StatusInternalServerError
		heading := "500: Kesalahan Sistem"
		if errors.Is(err, ErrAccessDenied) {
			status = http.StatusForbidden
			heading = "403: Akses Kursus Ditolak"
		} else if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
			heading = "404: Pelajaran Tidak Ditemukan"
		}
		web.Render(w, r, status, web.ErrorPage(heading, web.SafeErrorMessage(status, err), "/my-courses"))
		return
	}

	flash := "completed"
	if justCompleted {
		flash = "course_completed"
	}
	web.Redirect(w, r, fmt.Sprintf("/learn/courses/%d/lessons/%d?flash=%s", courseID, lessonID, flash))
}
