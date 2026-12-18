package course

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

const maxThumbnailBytes = 2 << 20 // 2 MiB

// Handler serves public/internal course catalog and admin course management endpoints.
type Handler struct {
	svc        *Service
	store      *storage.LocalStore
	enrollStat EnrollmentStatusChecker
}

// NewHandler constructs a course Handler.
func NewHandler(svc *Service, store *storage.LocalStore, enrollStat EnrollmentStatusChecker) *Handler {
	return &Handler{
		svc:        svc,
		store:      store,
		enrollStat: enrollStat,
	}
}

// RegisterRoutes mounts course routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Get("/courses", h.catalog)
	r.Get("/courses/{slug}", h.detail)
	r.Get("/courses/{id}/thumbnail", h.serveThumbnail)

	r.Group(func(admin chi.Router) {
		admin.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin))
		admin.Get("/admin/courses", h.listAdmin)
		admin.Get("/admin/courses/new", h.showCreate)
		admin.Post("/admin/courses", h.create)
		admin.Get("/admin/courses/{id}/edit", h.showEdit)
		admin.Post("/admin/courses/{id}", h.update)
		admin.Post("/admin/courses/{id}/status", h.updateStatus)
		admin.Post("/admin/courses/{id}/instructors", h.assignInstructor)
		admin.Post("/admin/courses/{id}/instructors/{userID}/remove", h.removeInstructor)
	})
}

func (h *Handler) catalog(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	viewerCategory := ""
	if p != nil && (p.Category == "internal" || p.IsAdmin()) {
		viewerCategory = "internal"
	}

	q := r.URL.Query()
	search := strings.TrimSpace(q.Get("q"))
	topic := strings.TrimSpace(q.Get("topic"))
	audience := strings.ToLower(strings.TrimSpace(q.Get("audience")))
	if audience != "public" && (audience != "internal" || viewerCategory != "internal") {
		audience = ""
	}
	sortBy := strings.ToLower(strings.TrimSpace(q.Get("sort")))
	switch sortBy {
	case "lessons_desc", "seats_desc", "title_asc":
	default:
		sortBy = "recommended"
	}
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	const pageSize = 12

	filter := CatalogFilter{
		Search:   search,
		Topic:    topic,
		Audience: audience,
		Sort:     sortBy,
		Page:     page,
		PageSize: pageSize,
	}

	res, err := h.svc.ListCatalogCards(r.Context(), viewerCategory, filter)
	if err != nil {
		slog.Error("list catalog courses failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat katalog kursus.", "/"))
		return
	}

	vm := CatalogVM{
		Result:   res,
		Filter:   filter,
		Page:     page,
		PageSize: pageSize,
	}
	if web.IsHTMX(r) {
		web.Render(w, r, http.StatusOK, CatalogResultsPartial(vm))
		return
	}
	web.Render(w, r, http.StatusOK, CatalogPage(vm))
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	viewerCategory := ""
	if p != nil {
		viewerCategory = p.Category
	}

	slug := chi.URLParam(r, "slug")
	c, err := h.svc.GetPublishedBySlug(r.Context(), slug, viewerCategory)
	if err != nil {
		status := http.StatusInternalServerError
		heading := "500: Kesalahan Sistem"
		msg := "Gagal memuat detail kursus."
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
			heading = "404: Kursus Tidak Ditemukan"
			msg = "Kursus tidak tersedia atau belum dipublikasikan."
		} else if errors.Is(err, ErrForbidden) {
			status = http.StatusForbidden
			heading = "403: Khusus Pengguna Internal"
			msg = "Kursus ini hanya tersedia untuk pengguna internal PT Inpartner Optima Integra."
		}
		web.Render(w, r, status, web.ErrorPage(heading, msg, "/courses"))
		return
	}

	instructors, _ := h.svc.ListInstructors(r.Context(), c.ID)
	syllabus, _ := h.svc.GetPublicSyllabus(r.Context(), c.ID)
	schedules, _ := h.svc.ListOpenSchedulesPreview(r.Context(), c.ID)

	var enrolled bool
	var enrollStatus string
	if p != nil && h.enrollStat != nil {
		enrolled, enrollStatus, _ = h.enrollStat.GetStatus(r.Context(), p.UserID, c.ID)
	}

	web.Render(w, r, http.StatusOK, CatalogDetailPage(DetailVM{
		Course:       c,
		Instructors:  instructors,
		Syllabus:     syllabus,
		Schedules:    schedules,
		Enrolled:     enrolled,
		EnrollStatus: enrollStatus,
		ErrorMsg:     strings.TrimSpace(r.URL.Query().Get("err")),
	}))
}

func (h *Handler) serveThumbnail(w http.ResponseWriter, r *http.Request) {
	courseID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || courseID <= 0 {
		http.NotFound(w, r)
		return
	}
	c, err := h.svc.GetByID(r.Context(), courseID)
	if err != nil || c.ThumbnailStorageKey == "" {
		http.NotFound(w, r)
		return
	}

	p := web.PrincipalFromContext(r.Context())
	if c.Status != "published" {
		allowed, _ := h.svc.CanManageCourse(r.Context(), p, c.ID)
		if !allowed {
			http.Error(w, "akses ditolak", http.StatusForbidden)
			return
		}
	} else if c.Audience == "internal_only" {
		if p == nil || (p.Category != "internal" && !p.IsAdmin()) {
			http.Error(w, "akses ditolak", http.StatusForbidden)
			return
		}
	}

	f, err := h.store.Open(c.ThumbnailStorageKey)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	contentType := "application/octet-stream"
	switch strings.ToLower(filepath.Ext(c.ThumbnailStorageKey)) {
	case ".png":
		contentType = "image/png"
	case ".jpg", ".jpeg":
		contentType = "image/jpeg"
	case ".webp":
		contentType = "image/webp"
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = io.Copy(w, f)
}

func (h *Handler) listAdmin(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	f := ListFilter{
		Search:   strings.TrimSpace(r.URL.Query().Get("q")),
		Status:   strings.TrimSpace(r.URL.Query().Get("status")),
		Audience: strings.TrimSpace(r.URL.Query().Get("audience")),
		Page:     page,
		PageSize: 20,
	}
	if f.Status == "" {
		f.Status = "all"
	}
	if f.Audience == "" {
		f.Audience = "any"
	}

	items, total, err := h.svc.ListAdmin(r.Context(), f)
	if err != nil {
		slog.Error("list admin courses failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat daftar kursus.", "/dashboard"))
		return
	}

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "created":
		flash = "Kursus berhasil dibuat."
	case "updated":
		flash = "Perubahan kursus berhasil disimpan."
	case "status":
		flash = "Status kursus berhasil diperbarui."
	}

	vm := AdminListVM{Items: items, Filter: f, Total: total, Flash: flash}
	if web.IsHTMX(r) {
		web.Render(w, r, http.StatusOK, AdminCoursesTablePartial(vm))
		return
	}
	web.Render(w, r, http.StatusOK, AdminCoursesPage(vm))
}

func (h *Handler) showCreate(w http.ResponseWriter, r *http.Request) {
	web.Render(w, r, http.StatusOK, CreateCoursePage(SaveInput{
		Status:                  "draft",
		Audience:                "all",
		EnrollmentMode:          "admin_only",
		RequireMandatoryLessons: true,
		RequireAssessments:      true,
		MinAssessmentScoreStr:   "75",
	}, ""))
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, CreateCoursePage(SaveInput{}, "Permintaan tidak valid."))
		return
	}
	in := readSaveInput(r)
	courseID, err := h.svc.Create(r.Context(), p.UserID, in, web.ClientIP(r))
	if err != nil {
		web.Render(w, r, mapCourseErrorStatus(err), CreateCoursePage(in, err.Error()))
		return
	}
	web.Redirect(w, r, fmt.Sprintf("/admin/courses/%d/edit?flash=created", courseID))
}

func (h *Handler) showEdit(w http.ResponseWriter, r *http.Request) {
	courseID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || courseID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID kursus tidak valid.", "/admin/courses"))
		return
	}

	c, err := h.svc.GetByID(r.Context(), courseID)
	if err != nil {
		web.Render(w, r, mapCourseErrorStatus(err), web.ErrorPage("Kursus Tidak Ditemukan", err.Error(), "/admin/courses"))
		return
	}

	instructors, _ := h.svc.ListInstructors(r.Context(), courseID)
	eligible, _ := h.svc.ListEligibleInstructors(r.Context())

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "created":
		flash = "Kursus berhasil dibuat. Anda dapat menugaskan instruktur serta menyusun modul dan materi."
	case "updated":
		flash = "Kursus berhasil diperbarui."
	case "instructor":
		flash = "Penugasan instruktur berhasil diperbarui."
	}

	web.Render(w, r, http.StatusOK, EditCoursePage(c, courseToInput(c), instructors, eligible, "", flash))
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || courseID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID kursus tidak valid.", "/admin/courses"))
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxThumbnailBytes+(1<<20))
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		if err := r.ParseMultipartForm(maxThumbnailBytes); err != nil {
			c, _ := h.svc.GetByID(r.Context(), courseID)
			instructors, _ := h.svc.ListInstructors(r.Context(), courseID)
			eligible, _ := h.svc.ListEligibleInstructors(r.Context())
			web.Render(w, r, http.StatusBadRequest, EditCoursePage(c, courseToInput(c), instructors, eligible, "Ukuran file thumbnail melebihi batas 2 MB.", ""))
			return
		}
	} else if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Format formulir tidak valid.", "/admin/courses"))
		return
	}

	in := readSaveInput(r)
	if err := h.svc.Update(r.Context(), p.UserID, courseID, in, web.ClientIP(r)); err != nil {
		c, getErr := h.svc.GetByID(r.Context(), courseID)
		if getErr != nil {
			web.Render(w, r, mapCourseErrorStatus(getErr), web.ErrorPage("Kursus Tidak Ditemukan", getErr.Error(), "/admin/courses"))
			return
		}
		instructors, _ := h.svc.ListInstructors(r.Context(), courseID)
		eligible, _ := h.svc.ListEligibleInstructors(r.Context())
		web.Render(w, r, mapCourseErrorStatus(err), EditCoursePage(c, in, instructors, eligible, err.Error(), ""))
		return
	}

	if r.MultipartForm != nil {
		if file, header, fileErr := r.FormFile("thumbnail"); fileErr == nil {
			defer file.Close()
			data, readErr := io.ReadAll(io.LimitReader(file, maxThumbnailBytes+1))
			if readErr != nil || int64(len(data)) > maxThumbnailBytes {
				c, _ := h.svc.GetByID(r.Context(), courseID)
				instructors, _ := h.svc.ListInstructors(r.Context(), courseID)
				eligible, _ := h.svc.ListEligibleInstructors(r.Context())
				web.Render(w, r, http.StatusUnprocessableEntity, EditCoursePage(c, in, instructors, eligible, "Ukuran thumbnail maksimal 2 MB.", ""))
				return
			}
			if thumbErr := h.svc.SaveThumbnail(r.Context(), p.UserID, courseID, header.Filename, data, web.ClientIP(r)); thumbErr != nil {
				c, _ := h.svc.GetByID(r.Context(), courseID)
				instructors, _ := h.svc.ListInstructors(r.Context(), courseID)
				eligible, _ := h.svc.ListEligibleInstructors(r.Context())
				web.Render(w, r, mapCourseErrorStatus(thumbErr), EditCoursePage(c, in, instructors, eligible, thumbErr.Error(), ""))
				return
			}
		}
	}

	web.Redirect(w, r, fmt.Sprintf("/admin/courses/%d/edit?flash=updated", courseID))
}

func (h *Handler) updateStatus(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || courseID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID kursus tidak valid.", "/admin/courses"))
		return
	}
	_ = r.ParseForm()
	if err := h.svc.UpdateStatus(r.Context(), p.UserID, courseID, r.FormValue("status"), web.ClientIP(r)); err != nil {
		web.Render(w, r, mapCourseErrorStatus(err), web.ErrorPage("Gagal Mengubah Status Kursus", err.Error(), "/admin/courses"))
		return
	}
	web.Redirect(w, r, "/admin/courses?flash=status")
}

func (h *Handler) assignInstructor(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || courseID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID kursus tidak valid.", "/admin/courses"))
		return
	}
	_ = r.ParseForm()
	userID, err := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	if err != nil || userID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Instruktur Tidak Valid", "Pilih instruktur yang valid.", fmt.Sprintf("/admin/courses/%d/edit", courseID)))
		return
	}

	if err := h.svc.AssignInstructor(r.Context(), p.UserID, courseID, userID, web.ClientIP(r)); err != nil {
		web.Render(w, r, mapCourseErrorStatus(err), web.ErrorPage("Gagal Menugaskan Instruktur", err.Error(), fmt.Sprintf("/admin/courses/%d/edit", courseID)))
		return
	}
	web.Redirect(w, r, fmt.Sprintf("/admin/courses/%d/edit?flash=instructor", courseID))
}

func (h *Handler) removeInstructor(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	userID, err2 := strconv.ParseInt(chi.URLParam(r, "userID"), 10, 64)
	if err != nil || err2 != nil || courseID <= 0 || userID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Parameter Tidak Valid", "Parameter tidak valid.", "/admin/courses"))
		return
	}
	if err := h.svc.RemoveInstructor(r.Context(), p.UserID, courseID, userID, web.ClientIP(r)); err != nil {
		web.Render(w, r, mapCourseErrorStatus(err), web.ErrorPage("Gagal Menghapus Instruktur", err.Error(), fmt.Sprintf("/admin/courses/%d/edit", courseID)))
		return
	}
	web.Redirect(w, r, fmt.Sprintf("/admin/courses/%d/edit?flash=instructor", courseID))
}

func readSaveInput(r *http.Request) SaveInput {
	return SaveInput{
		Code:                    r.FormValue("code"),
		Slug:                    r.FormValue("slug"),
		Title:                   r.FormValue("title"),
		Summary:                 r.FormValue("summary"),
		Description:             r.FormValue("description"),
		Status:                  r.FormValue("status"),
		Audience:                r.FormValue("audience"),
		EnrollmentMode:          r.FormValue("enrollment_mode"),
		RequireMandatoryLessons: r.FormValue("require_mandatory_lessons") == "on",
		RequireAssessments:      r.FormValue("require_assessments") == "on",
		MinAssessmentScoreStr:   r.FormValue("min_assessment_score"),
		RequireAttendance:       r.FormValue("require_attendance") == "on",
	}
}

func courseToInput(c Course) SaveInput {
	scoreStr := ""
	if c.MinAssessmentScore != nil {
		scoreStr = strconv.FormatFloat(*c.MinAssessmentScore, 'f', -1, 64)
	}
	return SaveInput{
		Code:                    c.Code,
		Slug:                    c.Slug,
		Title:                   c.Title,
		Summary:                 c.Summary,
		Description:             c.Description,
		Status:                  c.Status,
		Audience:                c.Audience,
		EnrollmentMode:          c.EnrollmentMode,
		RequireMandatoryLessons: c.RequireMandatoryLessons,
		RequireAssessments:      c.RequireAssessments,
		MinAssessmentScoreStr:   scoreStr,
		RequireAttendance:       c.RequireAttendance,
	}
}

func mapCourseErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrDuplicateCodeOrSlug):
		return http.StatusConflict
	case errors.Is(err, ErrValidation), errors.Is(err, ErrInvalidThumbnail):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}
