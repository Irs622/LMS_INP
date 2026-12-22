package lesson

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/course"
	"inpartner-lms/internal/module"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves curriculum (module/lesson/material) management and authorized material downloads.
type Handler struct {
	svc             *Service
	courseSvc       *course.Service
	moduleSvc       *module.Service
	enrollChecker   EnrollmentChecker
	downloadLimiter *web.RateLimiter
}

// NewHandler constructs a lesson Handler.
func NewHandler(svc *Service, courseSvc *course.Service, moduleSvc *module.Service, enrollChecker EnrollmentChecker) *Handler {
	return &Handler{
		svc:             svc,
		courseSvc:       courseSvc,
		moduleSvc:       moduleSvc,
		enrollChecker:   enrollChecker,
		downloadLimiter: web.NewRateLimiter(60, time.Minute),
	}
}

func (h *Handler) allowMaterialDownload(w http.ResponseWriter, r *http.Request, userID int64) bool {
	if h.downloadLimiter == nil {
		return true
	}
	key := "dl:u:" + strconv.FormatInt(userID, 10)
	if !h.downloadLimiter.TryAcquire(key) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.downloadLimiter.RetryAfter(key).Seconds())+1))
		web.Render(w, r, http.StatusTooManyRequests, web.ErrorPage(
			"429: Terlalu Banyak Unduhan",
			"Anda terlalu sering mengunduh atau membuka materi. Silakan tunggu sebentar lalu coba lagi.",
			"/my-courses"))
		return false
	}
	return true
}

// lessonErrorMessage returns a user-safe message; unexpected (500) errors
// are logged and shown generically.
func lessonErrorMessage(err error) string {
	if mapErrorStatus(err) == http.StatusInternalServerError {
		slog.Error("lesson handler error", "error", err)
		return "Terjadi kesalahan sistem. Silakan coba lagi."
	}
	return err.Error()
}

func renderLesson500(w http.ResponseWriter, r *http.Request, msg, back string) {
	web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", msg, back))
}

// renderDomainError maps a domain load error to 404 (only for ErrNotFound
// sentinels of the given kind) or a logged generic 500.
func renderLoadError(w http.ResponseWriter, r *http.Request, err error, notFoundHeading, back string, notFoundErrs ...error) {
	for _, nf := range notFoundErrs {
		if errors.Is(err, nf) {
			web.Render(w, r, http.StatusNotFound, web.ErrorPage(notFoundHeading, err.Error(), back))
			return
		}
	}
	slog.Error("load lesson resource failed", "path", r.URL.Path, "error", err)
	renderLesson500(w, r, "Gagal memuat data.", back)
}

// checkManage verifies course management rights: database errors are a
// logged 500, a plain "not assigned" is 403. False means response written.
func (h *Handler) checkManage(w http.ResponseWriter, r *http.Request, p *web.Principal, courseID int64, deniedMsg string) bool {
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, courseID)
	if err != nil {
		slog.Error("check course management access failed", "course_id", courseID, "error", err)
		renderLesson500(w, r, "Gagal memeriksa akses kursus.", "/dashboard")
		return false
	}
	if !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", deniedMsg, "/dashboard"))
		return false
	}
	return true
}

// loadCourseModule loads the course and module for a lesson form; false
// means an error response was already written (never a zero-value form).
func (h *Handler) loadCourseModule(w http.ResponseWriter, r *http.Request, courseID, moduleID int64) (course.Course, module.Module, bool) {
	c, err := h.courseSvc.GetByID(r.Context(), courseID)
	if err != nil {
		renderLoadError(w, r, err, "404: Kursus Tidak Ditemukan", "/dashboard", course.ErrNotFound)
		return course.Course{}, module.Module{}, false
	}
	m, err := h.moduleSvc.GetByID(r.Context(), moduleID)
	if err != nil {
		renderLoadError(w, r, err, "404: Modul Tidak Ditemukan", "/dashboard", module.ErrNotFound)
		return course.Course{}, module.Module{}, false
	}
	return c, m, true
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

	r.With(web.RequireAuth).Get("/materials/{id}/view", h.viewMaterial)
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
		renderLoadError(w, r, err, "404: Kursus Tidak Ditemukan", "/dashboard", course.ErrNotFound)
		return
	}
	if !h.checkManage(w, r, p, courseID, "Anda tidak ditugaskan untuk mengelola kursus ini.") {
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
		renderLoadError(w, r, err, "404: Modul Tidak Ditemukan", "/dashboard", module.ErrNotFound)
		return
	}
	if !h.checkManage(w, r, p, m.CourseID, "Anda tidak ditugaskan untuk mengelola modul ini.") {
		return
	}

	c, err := h.courseSvc.GetByID(r.Context(), m.CourseID)
	if err != nil {
		renderLoadError(w, r, err, "404: Kursus Tidak Ditemukan", "/dashboard", course.ErrNotFound)
		return
	}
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
		renderLoadError(w, r, err, "404: Modul Tidak Ditemukan", "/dashboard", module.ErrNotFound)
		return
	}
	if !h.checkManage(w, r, p, m.CourseID, "Anda tidak ditugaskan untuk mengelola modul ini.") {
		return
	}

	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Format formulir tidak valid.", "/dashboard"))
		return
	}
	in := readLessonInput(r)
	lessonID, err := h.svc.CreateLesson(r.Context(), p.UserID, moduleID, in, web.ClientIP(r))
	if err != nil {
		c, loadErr := h.courseSvc.GetByID(r.Context(), m.CourseID)
		if loadErr != nil {
			renderLoadError(w, r, loadErr, "404: Kursus Tidak Ditemukan", "/dashboard", course.ErrNotFound)
			return
		}
		web.Render(w, r, mapErrorStatus(err), LessonFormPage(c, m, nil, in, lessonErrorMessage(err), ""))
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
		renderLoadError(w, r, err, "404: Pelajaran Tidak Ditemukan", "/dashboard", ErrNotFound)
		return
	}
	if !h.checkManage(w, r, p, l.CourseID, "Anda tidak ditugaskan untuk mengelola pelajaran ini.") {
		return
	}

	c, m, ok := h.loadCourseModule(w, r, l.CourseID, l.ModuleID)
	if !ok {
		return
	}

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
		renderLoadError(w, r, err, "404: Pelajaran Tidak Ditemukan", "/dashboard", ErrNotFound)
		return
	}
	if !h.checkManage(w, r, p, l.CourseID, "Anda tidak ditugaskan untuk mengelola pelajaran ini.") {
		return
	}

	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Format formulir tidak valid.", "/dashboard"))
		return
	}
	in := readLessonInput(r)
	if err := h.svc.UpdateLesson(r.Context(), p.UserID, lessonID, in, web.ClientIP(r)); err != nil {
		c, m, ok := h.loadCourseModule(w, r, l.CourseID, l.ModuleID)
		if !ok {
			return
		}
		web.Render(w, r, mapErrorStatus(err), LessonFormPage(c, m, &l, in, lessonErrorMessage(err), ""))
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
		renderLoadError(w, r, err, "404: Pelajaran Tidak Ditemukan", "/dashboard", ErrNotFound)
		return
	}
	if !h.checkManage(w, r, p, l.CourseID, "Anda tidak ditugaskan untuk mengelola pelajaran ini.") {
		return
	}

	courseID, err := h.svc.DeleteLesson(r.Context(), p.UserID, lessonID, web.ClientIP(r))
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Menghapus Pelajaran", lessonErrorMessage(err), fmt.Sprintf("/manage/courses/%d/curriculum", l.CourseID)))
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
		renderLoadError(w, r, err, "404: Pelajaran Tidak Ditemukan", "/dashboard", ErrNotFound)
		return
	}
	if !h.checkManage(w, r, p, l.CourseID, "Anda tidak ditugaskan untuk mengunggah materi pada kursus ini.") {
		return
	}

	maxBytes := h.svc.MaxUploadBytes(r.Context())
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		c, m, ok := h.loadCourseModule(w, r, l.CourseID, l.ModuleID)
		if !ok {
			return
		}
		web.Render(w, r, http.StatusRequestEntityTooLarge, LessonFormPage(c, m, &l, lessonToInput(l), "Ukuran file melebihi batas unggahan maksimum.", ""))
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		c, m, ok := h.loadCourseModule(w, r, l.CourseID, l.ModuleID)
		if !ok {
			return
		}
		web.Render(w, r, http.StatusBadRequest, LessonFormPage(c, m, &l, lessonToInput(l), "Pilih file materi terlebih dahulu.", ""))
		return
	}
	defer file.Close()

	if header.Size > maxBytes {
		c, m, ok := h.loadCourseModule(w, r, l.CourseID, l.ModuleID)
		if !ok {
			return
		}
		web.Render(w, r, http.StatusRequestEntityTooLarge, LessonFormPage(c, m, &l, lessonToInput(l), ErrFileTooLarge.Error(), ""))
		return
	}

	// Stream: the multipart file (temp file beyond the parse memory cap)
	// is spooled/validated/copied by the service without ever loading the
	// whole material into RAM.
	if _, err := h.svc.UploadMaterialStream(r.Context(), p.UserID, lessonID, r.FormValue("title"), header.Filename, file, web.ClientIP(r)); err != nil {
		c, m, ok := h.loadCourseModule(w, r, l.CourseID, l.ModuleID)
		if !ok {
			return
		}
		web.Render(w, r, mapErrorStatus(err), LessonFormPage(c, m, &l, lessonToInput(l), lessonErrorMessage(err), ""))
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
		renderLoadError(w, r, err, "404: Materi Tidak Ditemukan", "/dashboard", ErrNotFound)
		return
	}
	if !h.checkManage(w, r, p, info.CourseID, "Anda tidak ditugaskan untuk menghapus materi ini.") {
		return
	}

	lessonID, _, err := h.svc.DeleteMaterial(r.Context(), p.UserID, matID, web.ClientIP(r))
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Menghapus Materi", lessonErrorMessage(err), fmt.Sprintf("/manage/lessons/%d/edit", info.Material.LessonID)))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/lessons/%d/edit?flash=mat_deleted", lessonID))
}

func (h *Handler) authorizeMaterialAccess(w http.ResponseWriter, r *http.Request, p *web.Principal, matID int64) (MaterialAccessInfo, bool, bool) {
	info, err := h.svc.GetMaterialForDownload(r.Context(), matID)
	if err != nil {
		renderLoadError(w, r, err, "404: Materi Tidak Ditemukan", "/dashboard", ErrNotFound)
		return MaterialAccessInfo{}, false, false
	}

	isManager := p.IsAdmin()
	if !isManager && p.HasRole(web.RoleInstructor) {
		assigned, err := h.courseSvc.IsInstructorAssigned(r.Context(), info.CourseID, p.UserID)
		if err != nil {
			slog.Error("check instructor assignment for material failed", "material_id", matID, "course_id", info.CourseID, "error", err)
			renderLesson500(w, r, "Gagal memeriksa akses materi.", "/my-courses")
			return MaterialAccessInfo{}, false, false
		}
		isManager = assigned
	}
	if isManager {
		return info, true, true
	}

	canView := info.CourseStatus == "published" && info.ModulePublished && info.LessonPublished && p.CanAccessAudience(info.CourseAudience) && h.enrollChecker != nil
	if canView {
		enrolled, err := h.enrollChecker.IsEnrolled(r.Context(), p.UserID, info.CourseID)
		if err != nil {
			slog.Error("check enrollment for material failed", "material_id", matID, "course_id", info.CourseID, "error", err)
			renderLesson500(w, r, "Gagal memeriksa akses materi.", "/my-courses")
			return MaterialAccessInfo{}, false, false
		}
		canView = enrolled
	}
	if !canView {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda harus terdaftar pada kursus ini untuk mengakses materi pembelajaran.", "/my-courses"))
		return MaterialAccessInfo{}, false, false
	}
	return info, false, true
}

// viewMaterial streams a PDF inline for enrolled learners during active study.
// By design this is NOT gated on completing all course materials (unlike
// downloadMaterial): learners must be able to read PDFs in order to finish
// the course before offline downloads unlock.
func (h *Handler) viewMaterial(w http.ResponseWriter, r *http.Request) {
	if web.IsCrossSiteFetch(r) {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Permintaan Ditolak", "Pratinjau materi tidak dapat dipicu dari situs lain.", "/my-courses"))
		return
	}
	p := web.PrincipalFromContext(r.Context())
	matID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || matID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID materi tidak valid.", "/dashboard"))
		return
	}

	info, _, ok := h.authorizeMaterialAccess(w, r, p, matID)
	if !ok {
		return
	}
	if !h.allowMaterialDownload(w, r, p.UserID) {
		return
	}
	if !strings.EqualFold(info.Material.MimeType, "application/pdf") && !strings.HasSuffix(strings.ToLower(info.Material.OriginalFilename), ".pdf") {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Pratinjau Tidak Didukung", "Pratinjau langsung di browser hanya tersedia untuk berkas PDF.", "/my-courses"))
		return
	}

	rc, err := h.svc.OpenMaterial(info.Material.StorageKey)
	if err != nil {
		slog.Error("open material file for view failed", "material_id", matID, "error", err)
		if errors.Is(err, fs.ErrNotExist) {
			web.Render(w, r, http.StatusNotFound, web.ErrorPage("404: Berkas Tidak Ditemukan", "Berkas materi tidak tersedia di penyimpanan.", "/my-courses"))
		} else {
			renderLesson500(w, r, "Berkas materi gagal dibuka.", "/my-courses")
		}
		return
	}
	defer rc.Close()

	safeName := sanitizeDownloadFilename(info.Material.OriginalFilename)
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, safeName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'self'")
	w.Header().Set("Cache-Control", "private, no-store")
	if _, err := io.Copy(w, rc); err != nil {
		slog.Error("stream material view failed", "material_id", matID, "error", err)
	}
}

// downloadMaterial serves a material as an attachment. For learners, offline
// download stays locked until all mandatory course materials are completed.
func (h *Handler) downloadMaterial(w http.ResponseWriter, r *http.Request) {
	if web.IsCrossSiteFetch(r) {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Permintaan Ditolak", "Unduhan materi tidak dapat dipicu dari situs lain.", "/my-courses"))
		return
	}
	p := web.PrincipalFromContext(r.Context())
	matID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || matID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID materi tidak valid.", "/dashboard"))
		return
	}

	info, isManager, ok := h.authorizeMaterialAccess(w, r, p, matID)
	if !ok {
		return
	}
	if !h.allowMaterialDownload(w, r, p.UserID) {
		return
	}
	if !isManager {
		unlocked, err := h.svc.HasCompletedAllCourseMaterials(r.Context(), p.UserID, info.CourseID)
		if err != nil {
			slog.Error("check course completion for download failed", "material_id", matID, "course_id", info.CourseID, "error", err)
			renderLesson500(w, r, "Gagal memeriksa progres kelengkapan materi.", "/my-courses")
			return
		}
		if !unlocked {
			web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Unduhan Terkunci", "Seluruh materi pada kursus ini harus diselesaikan terlebih dahulu sebelum berkas dapat diunduh.", fmt.Sprintf("/learn/courses/%d/lessons/%d", info.CourseID, info.Material.LessonID)))
			return
		}
	}

	rc, err := h.svc.OpenMaterial(info.Material.StorageKey)
	if err != nil {
		slog.Error("open material file failed", "material_id", matID, "error", err)
		if errors.Is(err, fs.ErrNotExist) {
			web.Render(w, r, http.StatusNotFound, web.ErrorPage("404: Berkas Tidak Ditemukan", "Berkas materi tidak tersedia di penyimpanan.", "/my-courses"))
		} else {
			renderLesson500(w, r, "Berkas materi gagal dibuka.", "/my-courses")
		}
		return
	}
	defer rc.Close()

	safeName := sanitizeDownloadFilename(info.Material.OriginalFilename)
	w.Header().Set("Content-Type", info.Material.MimeType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	if _, err := io.Copy(w, rc); err != nil {
		slog.Error("stream material download failed", "material_id", matID, "error", err)
	}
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
