package lesson

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"inpartner-lms/internal/course"
	"inpartner-lms/internal/module"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves curriculum (module/lesson/material) management and authorized material downloads.
type Handler struct {
	svc           *Service
	courseSvc     *course.Service
	moduleSvc     *module.Service
	enrollChecker EnrollmentChecker
}

// NewHandler constructs a lesson Handler.
func NewHandler(svc *Service, courseSvc *course.Service, moduleSvc *module.Service, enrollChecker EnrollmentChecker) *Handler {
	return &Handler{
		svc:           svc,
		courseSvc:     courseSvc,
		moduleSvc:     moduleSvc,
		enrollChecker: enrollChecker,
	}
}

// RegisterRoutes mounts curriculum management and material download routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Group(func(mgr chi.Router) {
		mgr.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin, web.RoleInstructor))
		mgr.Get("/manage/courses/{courseID}/curriculum", h.curriculum)
		mgr.Get("/manage/modules/{moduleID}/lessons/new", h.showCreateLesson)
		mgr.Post("/manage/modules/{moduleID}/lessons", h.createLesson)
		mgr.Get("/manage/lessons/{id}/edit", h.showEditLesson)
		mgr.Post("/manage/lessons/{id}", h.updateLesson)
		mgr.Post("/manage/lessons/{id}/delete", h.deleteLesson)
		mgr.Post("/manage/lessons/{lessonID}/materials", h.uploadMaterial)
		mgr.Post("/manage/materials/{id}/delete", h.deleteMaterial)
	})

	r.With(web.RequireAuth).Get("/materials/{id}/download", h.downloadMaterial)
}

func (h *Handler) curriculum(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err := strconv.ParseInt(chi.URLParam(r, "courseID"), 10, 64)
	if err != nil || courseID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID kursus tidak valid.", "/dashboard"))
		return
	}

	c, err := h.courseSvc.GetByID(r.Context(), courseID)
	if err != nil {
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("Kursus Tidak Ditemukan", "Kursus tidak ditemukan.", "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, courseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola kursus ini.", "/dashboard"))
		return
	}

	curriculum, err := h.svc.ListCurriculum(r.Context(), courseID, false)
	if err != nil {
		slog.Error("list curriculum failed", "course_id", courseID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat kurikulum kursus.", "/dashboard"))
		return
	}

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "module_saved":
		flash = "Modul berhasil disimpan."
	case "module_deleted":
		flash = "Modul berhasil dihapus."
	case "lesson_saved":
		flash = "Pelajaran berhasil disimpan."
	case "lesson_deleted":
		flash = "Pelajaran berhasil dihapus."
	}

	web.Render(w, r, http.StatusOK, CurriculumPage(c, curriculum, flash))
}

func (h *Handler) showCreateLesson(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	moduleID, err := strconv.ParseInt(chi.URLParam(r, "moduleID"), 10, 64)
	if err != nil || moduleID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID modul tidak valid.", "/dashboard"))
		return
	}

	m, err := h.moduleSvc.GetByID(r.Context(), moduleID)
	if err != nil {
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("Modul Tidak Ditemukan", err.Error(), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, m.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola modul ini.", "/dashboard"))
		return
	}

	c, _ := h.courseSvc.GetByID(r.Context(), m.CourseID)
	web.Render(w, r, http.StatusOK, LessonFormPage(c, m, nil, SaveLessonInput{
		ContentType: "article",
		SortOrder:   1,
		IsMandatory: true,
		IsPublished: true,
	}, "", ""))
}

func (h *Handler) createLesson(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	moduleID, err := strconv.ParseInt(chi.URLParam(r, "moduleID"), 10, 64)
	if err != nil || moduleID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID modul tidak valid.", "/dashboard"))
		return
	}

	m, err := h.moduleSvc.GetByID(r.Context(), moduleID)
	if err != nil {
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("Modul Tidak Ditemukan", err.Error(), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, m.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola modul ini.", "/dashboard"))
		return
	}

	_ = r.ParseForm()
	in := readLessonInput(r)
	lessonID, err := h.svc.CreateLesson(r.Context(), p.UserID, moduleID, in, web.ClientIP(r))
	if err != nil {
		c, _ := h.courseSvc.GetByID(r.Context(), m.CourseID)
		web.Render(w, r, mapErrorStatus(err), LessonFormPage(c, m, nil, in, err.Error(), ""))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/lessons/%d/edit?flash=created", lessonID))
}

func (h *Handler) showEditLesson(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	lessonID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || lessonID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID pelajaran tidak valid.", "/dashboard"))
		return
	}

	l, err := h.svc.GetLesson(r.Context(), lessonID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Pelajaran Tidak Ditemukan", err.Error(), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, l.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola pelajaran ini.", "/dashboard"))
		return
	}

	c, _ := h.courseSvc.GetByID(r.Context(), l.CourseID)
	m, _ := h.moduleSvc.GetByID(r.Context(), l.ModuleID)

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "created":
		flash = "Pelajaran berhasil dibuat. Anda dapat mengunggah file lampiran di bawah."
	case "updated":
		flash = "Pelajaran berhasil diperbarui."
	case "uploaded":
		flash = "File materi berhasil diunggah."
	case "mat_deleted":
		flash = "File materi berhasil dihapus."
	}

	web.Render(w, r, http.StatusOK, LessonFormPage(c, m, &l, SaveLessonInput{
		Title:        l.Title,
		ContentType:  l.ContentType,
		BodyMarkdown: l.BodyMarkdown,
		VideoURL:     l.VideoURL,
		ExternalURL:  l.ExternalURL,
		SortOrder:    l.SortOrder,
		IsMandatory:  l.IsMandatory,
		IsPublished:  l.IsPublished,
	}, "", flash))
}

func (h *Handler) updateLesson(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	lessonID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || lessonID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID pelajaran tidak valid.", "/dashboard"))
		return
	}

	l, err := h.svc.GetLesson(r.Context(), lessonID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Pelajaran Tidak Ditemukan", err.Error(), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, l.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola pelajaran ini.", "/dashboard"))
		return
	}

	_ = r.ParseForm()
	in := readLessonInput(r)
	if err := h.svc.UpdateLesson(r.Context(), p.UserID, lessonID, in, web.ClientIP(r)); err != nil {
		c, _ := h.courseSvc.GetByID(r.Context(), l.CourseID)
		m, _ := h.moduleSvc.GetByID(r.Context(), l.ModuleID)
		web.Render(w, r, mapErrorStatus(err), LessonFormPage(c, m, &l, in, err.Error(), ""))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/lessons/%d/edit?flash=updated", lessonID))
}

func (h *Handler) deleteLesson(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	lessonID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || lessonID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID pelajaran tidak valid.", "/dashboard"))
		return
	}

	l, err := h.svc.GetLesson(r.Context(), lessonID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Pelajaran Tidak Ditemukan", err.Error(), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, l.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola pelajaran ini.", "/dashboard"))
		return
	}

	courseID, err := h.svc.DeleteLesson(r.Context(), p.UserID, lessonID, web.ClientIP(r))
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Menghapus Pelajaran", err.Error(), fmt.Sprintf("/manage/courses/%d/curriculum", l.CourseID)))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/courses/%d/curriculum?flash=lesson_deleted", courseID))
}

func (h *Handler) uploadMaterial(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	lessonID, err := strconv.ParseInt(chi.URLParam(r, "lessonID"), 10, 64)
	if err != nil || lessonID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID pelajaran tidak valid.", "/dashboard"))
		return
	}

	l, err := h.svc.GetLesson(r.Context(), lessonID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Pelajaran Tidak Ditemukan", err.Error(), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, l.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengunggah materi pada kursus ini.", "/dashboard"))
		return
	}

	maxBytes := h.svc.MaxUploadBytes(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		c, _ := h.courseSvc.GetByID(r.Context(), l.CourseID)
		m, _ := h.moduleSvc.GetByID(r.Context(), l.ModuleID)
		web.Render(w, r, http.StatusRequestEntityTooLarge, LessonFormPage(c, m, &l, lessonToInput(l), "Ukuran file melebihi batas unggahan maksimum.", ""))
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		c, _ := h.courseSvc.GetByID(r.Context(), l.CourseID)
		m, _ := h.moduleSvc.GetByID(r.Context(), l.ModuleID)
		web.Render(w, r, http.StatusBadRequest, LessonFormPage(c, m, &l, lessonToInput(l), "Pilih file materi terlebih dahulu.", ""))
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Gagal Membaca File", "File gagal dibaca.", fmt.Sprintf("/manage/lessons/%d/edit", lessonID)))
		return
	}
	if int64(len(data)) > maxBytes {
		c, _ := h.courseSvc.GetByID(r.Context(), l.CourseID)
		m, _ := h.moduleSvc.GetByID(r.Context(), l.ModuleID)
		web.Render(w, r, http.StatusRequestEntityTooLarge, LessonFormPage(c, m, &l, lessonToInput(l), ErrFileTooLarge.Error(), ""))
		return
	}

	if _, err := h.svc.UploadMaterial(r.Context(), p.UserID, lessonID, r.FormValue("title"), header.Filename, data, web.ClientIP(r)); err != nil {
		c, _ := h.courseSvc.GetByID(r.Context(), l.CourseID)
		m, _ := h.moduleSvc.GetByID(r.Context(), l.ModuleID)
		web.Render(w, r, mapErrorStatus(err), LessonFormPage(c, m, &l, lessonToInput(l), err.Error(), ""))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/lessons/%d/edit?flash=uploaded", lessonID))
}

func (h *Handler) deleteMaterial(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	matID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || matID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID materi tidak valid.", "/dashboard"))
		return
	}

	info, err := h.svc.GetMaterialForDownload(r.Context(), matID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Materi Tidak Ditemukan", err.Error(), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, info.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk menghapus materi ini.", "/dashboard"))
		return
	}

	lessonID, _, err := h.svc.DeleteMaterial(r.Context(), p.UserID, matID, web.ClientIP(r))
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Menghapus Materi", err.Error(), fmt.Sprintf("/manage/lessons/%d/edit", info.Material.LessonID)))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/lessons/%d/edit?flash=mat_deleted", lessonID))
}

func (h *Handler) downloadMaterial(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	matID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || matID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID materi tidak valid.", "/dashboard"))
		return
	}

	info, err := h.svc.GetMaterialForDownload(r.Context(), matID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Materi Tidak Ditemukan", err.Error(), "/dashboard"))
		return
	}

	canDownload := p.IsAdmin()
	if !canDownload && p.HasRole(web.RoleInstructor) {
		canDownload, _ = h.courseSvc.IsInstructorAssigned(r.Context(), info.CourseID, p.UserID)
	}
	if !canDownload && info.CourseStatus == "published" && info.ModulePublished && info.LessonPublished && p.CanAccessAudience(info.CourseAudience) && h.enrollChecker != nil {
		canDownload, _ = h.enrollChecker.IsEnrolled(r.Context(), p.UserID, info.CourseID)
	}
	if !canDownload {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda harus terdaftar pada kursus ini untuk mengunduh materi pembelajaran.", "/my-courses"))
		return
	}

	rc, err := h.svc.OpenMaterial(info.Material.StorageKey)
	if err != nil {
		slog.Error("open material file failed", "material_id", matID, "error", err)
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("404: Berkas Tidak Ditemukan", "Berkas materi tidak tersedia di penyimpanan.", "/my-courses"))
		return
	}
	defer rc.Close()

	safeName := sanitizeDownloadFilename(info.Material.OriginalFilename)
	w.Header().Set("Content-Type", info.Material.MimeType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = io.Copy(w, rc)
}

func readLessonInput(r *http.Request) SaveLessonInput {
	sortOrder, _ := strconv.Atoi(r.FormValue("sort_order"))
	if sortOrder <= 0 {
		sortOrder = 1
	}
	return SaveLessonInput{
		Title:        r.FormValue("title"),
		ContentType:  r.FormValue("content_type"),
		BodyMarkdown: r.FormValue("body_markdown"),
		VideoURL:     r.FormValue("video_url"),
		ExternalURL:  r.FormValue("external_url"),
		SortOrder:    sortOrder,
		IsMandatory:  r.FormValue("is_mandatory") == "on",
		IsPublished:  r.FormValue("is_published") == "on",
	}
}

func lessonToInput(l Lesson) SaveLessonInput {
	return SaveLessonInput{
		Title:        l.Title,
		ContentType:  l.ContentType,
		BodyMarkdown: l.BodyMarkdown,
		VideoURL:     l.VideoURL,
		ExternalURL:  l.ExternalURL,
		SortOrder:    l.SortOrder,
		IsMandatory:  l.IsMandatory,
		IsPublished:  l.IsPublished,
	}
}

func sanitizeDownloadFilename(name string) string {
	base := filepath.Base(strings.TrimSpace(name))
	base = strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r < 32 {
			return '_'
		}
		return r
	}, base)
	if base == "" || base == "." {
		return "materi"
	}
	return base
}

func mapErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrInUse):
		return http.StatusConflict
	case errors.Is(err, ErrFileTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, ErrValidation), errors.Is(err, ErrInvalidFile):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}
