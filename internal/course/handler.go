package course

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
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

// courseErrorMessage returns a user-safe message: domain errors keep their
// message, unexpected (500) errors are logged and shown generically so
// database details never reach the browser.
func courseErrorMessage(err error) string {
	if mapCourseErrorStatus(err) == http.StatusInternalServerError {
		slog.Error("course handler error", "error", err)
		return "Terjadi kesalahan sistem. Silakan coba lagi."
	}
	return err.Error()
}

func renderCourse500(w http.ResponseWriter, r *http.Request, msg, back string) {
	web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", msg, back))
}

// renderEditPage loads course + instructors + eligible instructors and
// renders the edit form. It returns false when it already wrote an error
// response, so callers never render a zero-value course.
func (h *Handler) renderEditPage(w http.ResponseWriter, r *http.Request, courseID int64, in *SaveInput, errMsg, flash string, status int) bool {
	c, err := h.svc.GetByID(r.Context(), courseID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			web.Render(w, r, http.StatusNotFound, web.ErrorPage("404: Kursus Tidak Ditemukan", "Kursus tidak ditemukan.", "/admin/courses"))
		} else {
			slog.Error("load course for edit failed", "course_id", courseID, "error", err)
			renderCourse500(w, r, "Gagal memuat kursus.", "/admin/courses")
		}
		return false
	}
	instructors, err := h.svc.ListInstructors(r.Context(), courseID)
	if err != nil {
		slog.Error("list course instructors failed", "course_id", courseID, "error", err)
		renderCourse500(w, r, "Gagal memuat instruktur kursus.", "/admin/courses")
		return false
	}
	eligible, err := h.svc.ListEligibleInstructors(r.Context())
	if err != nil {
		slog.Error("list eligible instructors failed", "course_id", courseID, "error", err)
		renderCourse500(w, r, "Gagal memuat daftar instruktur.", "/admin/courses")
		return false
	}
	warnings, err := h.svc.CompletionPolicyWarnings(r.Context(), c)
	if err != nil {
		slog.Warn("load course policy warnings failed", "course_id", courseID, "error", err)
	}
	input := courseToInput(c)
	if in != nil {
		input = *in
	}
	web.Render(w, r, status, EditCoursePage(c, input, instructors, eligible, warnings, errMsg, flash))
	return true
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

// catalogPageSize is the number of course cards per catalog page; the
// infinite-scroll sentinel appends one page at a time.
const catalogPageSize = 12

// maxCatalogPage bounds the page parameter so a crafted URL cannot push a
// huge OFFSET into the catalog query.
const maxCatalogPage = 1000

// parseCatalogRequest normalizes catalog query parameters. Audience is
// clamped to what the viewer may see, so an external visitor asking for
// audience=internal silently gets the unfiltered (public-safe) catalog.
// cardsOnly reports the infinite-scroll partial request (partial=cards),
// which returns just the next page of cards plus its sentinel.
func parseCatalogRequest(q interface{ Get(string) string }, viewerCategory string) (CatalogFilter, bool) {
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
	if page > maxCatalogPage {
		page = maxCatalogPage
	}
	cardsOnly := q.Get("partial") == "cards"
	filter := CatalogFilter{
		Search:    strings.TrimSpace(q.Get("q")),
		Topic:     strings.TrimSpace(q.Get("topic")),
		Audience:  audience,
		Sort:      sortBy,
		Page:      page,
		PageSize:  catalogPageSize,
		Cursor:    strings.TrimSpace(q.Get("after")),
		CardsOnly: cardsOnly,
	}
	return filter, cardsOnly
}

func (h *Handler) catalog(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	viewerCategory := p.ViewerCategory()
	if p.IsInstructor() {
		// External instructors may use the internal filter; results stay
		// scoped to courses they are assigned to.
		viewerCategory = "internal"
	}

	filter, cardsOnly := parseCatalogRequest(r.URL.Query(), viewerCategory)
	page := filter.Page
	const pageSize = catalogPageSize

	res, err := h.svc.ListCatalogCards(r.Context(), p, filter)
	if err != nil {
		slog.Error("list catalog courses failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat katalog kursus.", "/"))
		return
	}

	if cardsOnly {
		// Display-only totals carried by the sentinel URL so the
		// end-of-list summary stays truthful without re-running the
		// aggregate counts query on every scroll step. Clamped;
		// tampering can only change that one summary line.
		if total, err := strconv.Atoi(r.URL.Query().Get("total")); err == nil && total >= 0 && total <= 1000000 {
			res.TotalFiltered = total
		}
		if seats, err := strconv.Atoi(r.URL.Query().Get("seats")); err == nil && seats >= 0 && seats <= 1000000 {
			res.TotalSeats = seats
		}
		res.HasAnySeatCap = r.URL.Query().Get("cap") == "1"
	}

	vm := CatalogVM{
		Result:   res,
		Filter:   filter,
		Page:     page,
		PageSize: pageSize,
	}
	if web.IsHTMX(r) {
		if cardsOnly {
			// Infinite scroll: append this page of cards (plus the next
			// sentinel, or the end-of-list marker) in place of the sentinel.
			web.Render(w, r, http.StatusOK, CatalogCardsPartial(vm))
			return
		}
		web.Render(w, r, http.StatusOK, CatalogResultsPartial(vm))
		return
	}
	web.Render(w, r, http.StatusOK, CatalogPage(vm))
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())

	slug := chi.URLParam(r, "slug")
	c, err := h.svc.GetPublishedBySlug(r.Context(), slug, p)
	if err != nil {
		status := http.StatusInternalServerError
		heading := "500: Kesalahan Sistem"
		msg := "Gagal memuat detail kursus."
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
			heading = "404: Kursus Tidak Ditemukan"
			msg = "Kursus tidak tersedia atau belum dipublikasikan."
		} else if errors.Is(err, ErrForbidden) {
			// Indistinguishable from a nonexistent slug: a distinct 403
			// would let anyone enumerate internal-only course slugs.
			status = http.StatusNotFound
			heading = "404: Kursus Tidak Ditemukan"
			msg = "Kursus tidak tersedia atau belum dipublikasikan."
		}
		if status == http.StatusInternalServerError {
			slog.Error("load course detail failed", "slug", slug, "error", err)
		}
		web.Render(w, r, status, web.ErrorPage(heading, msg, "/courses"))
		return
	}

	instructors, err := h.svc.ListInstructors(r.Context(), c.ID)
	if err != nil {
		slog.Error("load course detail instructors failed", "course_id", c.ID, "error", err)
		renderCourse500(w, r, "Gagal memuat detail kursus.", "/courses")
		return
	}
	syllabus, err := h.svc.GetPublicSyllabus(r.Context(), c.ID)
	if err != nil {
		slog.Error("load course detail syllabus failed", "course_id", c.ID, "error", err)
		renderCourse500(w, r, "Gagal memuat detail kursus.", "/courses")
		return
	}
	schedules, err := h.svc.ListOpenSchedulesPreview(r.Context(), c.ID)
	if err != nil {
		slog.Error("load course detail schedules failed", "course_id", c.ID, "error", err)
		renderCourse500(w, r, "Gagal memuat detail kursus.", "/courses")
		return
	}

	var enrolled bool
	var enrollStatus string
	if p != nil && h.enrollStat != nil {
		enrolled, enrollStatus, err = h.enrollStat.GetStatus(r.Context(), p.UserID, c.ID)
		if err != nil {
			slog.Error("load course detail enrollment status failed", "course_id", c.ID, "error", err)
			renderCourse500(w, r, "Gagal memuat detail kursus.", "/courses")
			return
		}
	}

	web.Render(w, r, http.StatusOK, CatalogDetailPage(DetailVM{
		Course:       c,
		Instructors:  instructors,
		Syllabus:     syllabus,
		Schedules:    schedules,
		Enrolled:     enrolled,
		EnrollStatus: enrollStatus,
		ErrorMsg:     web.AllowedErrorBanner(r.URL.Query().Get("err")),
	}))
}

// serveThumbnail serves the course thumbnail (or a resized variant via
// ?w=, one of thumbnailWidths) after the same audience/manager authorization as
// before. Versioned URLs (?v=<key hash>, what templates emit) are
// immutable for a year, so repeat card views never re-hit the server;
// unversioned URLs revalidate against a strong ETag and answer 304.
// Legacy thumbnails without variants are backfilled on first request.
func (h *Handler) serveThumbnail(w http.ResponseWriter, r *http.Request) {
	courseID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || courseID <= 0 {
		http.NotFound(w, r)
		return
	}
	width := 0
	if raw := r.URL.Query().Get("w"); raw != "" {
		width, err = strconv.Atoi(raw)
		if err != nil || !slices.Contains(thumbnailWidths, width) {
			http.Error(w, "lebar thumbnail tidak valid", http.StatusBadRequest)
			return
		}
	}
	meta, err := h.svc.GetThumbnailMeta(r.Context(), courseID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			http.NotFound(w, r)
		} else {
			slog.Error("load course thumbnail failed", "course_id", courseID, "error", err)
			http.Error(w, "kesalahan sistem", http.StatusInternalServerError)
		}
		return
	}
	if meta.StorageKey == "" {
		http.NotFound(w, r)
		return
	}

	p := web.PrincipalFromContext(r.Context())
	if meta.Status != "published" {
		allowed, err := h.svc.CanManageCourse(r.Context(), p, courseID)
		if err != nil {
			slog.Error("check course thumbnail access failed", "course_id", courseID, "error", err)
			http.Error(w, "kesalahan sistem", http.StatusInternalServerError)
			return
		}
		if !allowed {
			http.Error(w, "akses ditolak", http.StatusForbidden)
			return
		}
	} else if meta.Audience == web.AudienceInternalOnly {
		allowed := p.CanAccessAudience(meta.Audience)
		if !allowed && p != nil {
			allowed, _ = h.svc.CanManageCourse(r.Context(), p, courseID)
		}
		if !allowed {
			http.Error(w, "akses ditolak", http.StatusForbidden)
			return
		}
	}

	etag := `"` + thumbnailVersion(meta.StorageKey) + "-" + strconv.Itoa(width) + `"`
	hdr := w.Header()
	hdr.Set("ETag", etag)
	hdr.Set("X-Content-Type-Options", "nosniff")
	if r.URL.Query().Get("v") == thumbnailVersion(meta.StorageKey) {
		hdr.Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		hdr.Set("Cache-Control", "private, max-age=3600, must-revalidate")
	}
	if match := r.Header.Get("If-None-Match"); match == etag || match == "*" {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	serveKey, err := ensureThumbnailVariant(h.store, meta.StorageKey, width)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			http.NotFound(w, r)
		} else {
			slog.Error("prepare course thumbnail variant failed", "course_id", courseID, "error", err)
			http.Error(w, "kesalahan sistem", http.StatusInternalServerError)
		}
		return
	}
	f, err := h.store.Open(serveKey)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			http.NotFound(w, r)
		} else {
			slog.Error("open course thumbnail failed", "course_id", courseID, "error", err)
			http.Error(w, "kesalahan sistem", http.StatusInternalServerError)
		}
		return
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil {
		hdr.Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
		hdr.Set("Last-Modified", fi.ModTime().UTC().Format(http.TimeFormat))
	}

	contentType := "application/octet-stream"
	switch strings.ToLower(filepath.Ext(serveKey)) {
	case ".png":
		contentType = "image/png"
	case ".jpg", ".jpeg":
		contentType = "image/jpeg"
	case ".webp":
		contentType = "image/webp"
	}
	hdr.Set("Content-Type", contentType)
	if _, err := io.Copy(w, f); err != nil {
		slog.Error("stream course thumbnail failed", "course_id", courseID, "error", err)
	}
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
		web.Render(w, r, mapCourseErrorStatus(err), CreateCoursePage(in, courseErrorMessage(err)))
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

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "created":
		flash = "Kursus berhasil dibuat. Anda dapat menugaskan instruktur serta menyusun modul dan materi."
	case "updated":
		flash = "Kursus berhasil diperbarui."
	case "instructor":
		flash = "Penugasan instruktur berhasil diperbarui."
	}

	h.renderEditPage(w, r, courseID, nil, "", flash, http.StatusOK)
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
			h.renderEditPage(w, r, courseID, nil, "Ukuran file thumbnail melebihi batas 2 MB.", "", http.StatusBadRequest)
			return
		}
	} else if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Format formulir tidak valid.", "/admin/courses"))
		return
	}

	in := readSaveInput(r)

	// Read and size-check the thumbnail before any database write, so a
	// rejected file cannot leave metadata half-updated.
	var thumb *ThumbnailUpload
	if r.MultipartForm != nil {
		file, header, fileErr := r.FormFile("thumbnail")
		switch {
		case fileErr == nil:
			defer file.Close()
			data, readErr := io.ReadAll(io.LimitReader(file, maxThumbnailBytes+1))
			if readErr != nil {
				slog.Error("read uploaded thumbnail failed", "course_id", courseID, "error", readErr)
				h.renderEditPage(w, r, courseID, &in, "File thumbnail gagal dibaca.", "", http.StatusBadRequest)
				return
			}
			if int64(len(data)) > maxThumbnailBytes {
				h.renderEditPage(w, r, courseID, &in, "Ukuran thumbnail maksimal 2 MB.", "", http.StatusUnprocessableEntity)
				return
			}
			thumb = &ThumbnailUpload{Filename: header.Filename, Data: data}
		case errors.Is(fileErr, http.ErrMissingFile):
			// No thumbnail chosen: metadata-only update.
		default:
			slog.Error("read uploaded thumbnail form failed", "course_id", courseID, "error", fileErr)
			h.renderEditPage(w, r, courseID, &in, "File thumbnail gagal dibaca.", "", http.StatusBadRequest)
			return
		}
	}

	if err := h.svc.UpdateWithThumbnail(r.Context(), p.UserID, courseID, in, thumb, web.ClientIP(r)); err != nil {
		h.renderEditPage(w, r, courseID, &in, courseErrorMessage(err), "", mapCourseErrorStatus(err))
		return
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
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Format formulir tidak valid.", "/admin/courses"))
		return
	}
	if err := h.svc.UpdateStatus(r.Context(), p.UserID, courseID, r.FormValue("status"), web.ClientIP(r)); err != nil {
		web.Render(w, r, mapCourseErrorStatus(err), web.ErrorPage("Gagal Mengubah Status Kursus", courseErrorMessage(err), "/admin/courses"))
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
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Permintaan Tidak Valid", "Format formulir tidak valid.", "/admin/courses"))
		return
	}
	userID, err := strconv.ParseInt(r.FormValue("user_id"), 10, 64)
	if err != nil || userID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Instruktur Tidak Valid", "Pilih instruktur yang valid.", fmt.Sprintf("/admin/courses/%d/edit", courseID)))
		return
	}

	if err := h.svc.AssignInstructor(r.Context(), p.UserID, courseID, userID, web.ClientIP(r), r.FormValue("actor_password")); err != nil {
		web.Render(w, r, mapCourseErrorStatus(err), web.ErrorPage("Gagal Menugaskan Instruktur", courseErrorMessage(err), fmt.Sprintf("/admin/courses/%d/edit", courseID)))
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
		web.Render(w, r, mapCourseErrorStatus(err), web.ErrorPage("Gagal Menghapus Instruktur", courseErrorMessage(err), fmt.Sprintf("/admin/courses/%d/edit", courseID)))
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
