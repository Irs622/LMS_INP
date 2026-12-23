package assessment

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/course"
	"inpartner-lms/internal/module"
	"inpartner-lms/internal/validate"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves assessment management (Admin/Instructor) and timed quiz taking (Learner).
type Handler struct {
	svc       *Service
	courseSvc *course.Service
	moduleSvc *module.Service
	// autosaveLimiter caps draft autosaves per user+attempt (normal client:
	// every 15s plus debounced changes, so 120/min is generous).
	autosaveLimiter *web.RateLimiter
	// autosaveUserLimiter caps autosaves per user across ALL attempts, so
	// rotating attempt IDs cannot bypass the per-attempt limiter.
	autosaveUserLimiter *web.RateLimiter
}

// NewHandler constructs an assessment Handler.
func NewHandler(svc *Service, courseSvc *course.Service, moduleSvc *module.Service) *Handler {
	return &Handler{
		svc:                 svc,
		courseSvc:           courseSvc,
		moduleSvc:           moduleSvc,
		autosaveLimiter:     web.NewRateLimiter(120, time.Minute),
		autosaveUserLimiter: web.NewRateLimiter(240, time.Minute),
	}
}

// RegisterRoutes mounts assessment management and learner quiz routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Group(func(mgr chi.Router) {
		mgr.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin, web.RoleInstructor))
		mgr.Get("/manage/courses/{courseID}/assessments", h.listManage)
		mgr.Get("/manage/courses/{courseID}/assessments/new", h.showCreate)
		mgr.Post("/manage/courses/{courseID}/assessments", h.create)
		mgr.Get("/manage/assessments/{id}/edit", h.showEdit)
		mgr.Post("/manage/assessments/{id}", h.update)
		mgr.Post("/manage/assessments/{id}/delete", h.deleteAssessment)
		mgr.Post("/manage/assessments/{id}/questions", h.addQuestion)
		mgr.Post("/manage/questions/{id}/delete", h.deleteQuestion)
		mgr.Get("/manage/assessments/{id}/results", h.resultsManage)
	})

	r.Group(func(lrn chi.Router) {
		lrn.Use(web.RequireAuth)
		lrn.Get("/learn/courses/{courseID}/assessments/{assessmentID}", h.learnerOverview)
		lrn.Post("/learn/courses/{courseID}/assessments/{assessmentID}/start", h.startAttempt)
		lrn.Get("/learn/attempts/{attemptID}", h.takeAttempt)
		lrn.Post("/learn/attempts/{attemptID}/submit", h.submitAttempt)
		lrn.Post("/learn/attempts/{attemptID}/autosave", h.autosaveAttempt)
		lrn.Get("/learn/attempts/{attemptID}/result", h.attemptResult)
	})
}

func (h *Handler) listManage(w http.ResponseWriter, r *http.Request) {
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
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola asesmen kursus ini.", "/dashboard"))
		return
	}

	items, err := h.svc.ListByCourse(r.Context(), courseID)
	if err != nil {
		slog.Error("list course assessments failed", "course_id", courseID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat daftar asesmen.", "/dashboard"))
		return
	}

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "deleted":
		flash = "Asesmen berhasil dihapus."
	}
	web.Render(w, r, http.StatusOK, ManageAssessmentsPage(c, items, flash))
}

func (h *Handler) showCreate(w http.ResponseWriter, r *http.Request) {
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
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola asesmen kursus ini.", "/dashboard"))
		return
	}

	modules, _ := h.moduleSvc.ListByCourse(r.Context(), courseID, false)
	web.Render(w, r, http.StatusOK, AssessmentFormPage(c, nil, SaveAssessmentInput{
		IsRequired:       true,
		TimeLimitMinutes: 30,
		MaxAttempts:      3,
		PassingScore:     70,
	}, modules, nil, "", ""))
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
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
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola asesmen kursus ini.", "/dashboard"))
		return
	}

	_ = r.ParseForm()
	in := readAssessmentInput(r)
	id, err := h.svc.Create(r.Context(), p.UserID, courseID, in, web.ClientIP(r))
	if err != nil {
		modules, _ := h.moduleSvc.ListByCourse(r.Context(), courseID, false)
		web.Render(w, r, mapErrorStatus(err), AssessmentFormPage(c, nil, in, modules, nil, web.SafeErrorMessage(mapErrorStatus(err), err), ""))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/assessments/%d/edit?flash=created", id))
}

func (h *Handler) showEdit(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	assessID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || assessID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID asesmen tidak valid.", "/dashboard"))
		return
	}

	a, questions, err := h.svc.GetForManage(r.Context(), assessID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Asesmen Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, a.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola asesmen ini.", "/dashboard"))
		return
	}

	c, _ := h.courseSvc.GetByID(r.Context(), a.CourseID)
	modules, _ := h.moduleSvc.ListByCourse(r.Context(), a.CourseID, false)

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "created":
		flash = "Asesmen berhasil dibuat. Tambahkan soal di bawah sebelum mempublikasikannya."
	case "updated":
		flash = "Pengaturan asesmen berhasil disimpan."
	case "question_added":
		flash = "Soal berhasil ditambahkan ke asesmen."
	case "question_deleted":
		flash = "Soal berhasil dihapus."
	}

	web.Render(w, r, http.StatusOK, AssessmentFormPage(c, &a, assessmentToInput(a), modules, questions, "", flash))
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	assessID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || assessID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID asesmen tidak valid.", "/dashboard"))
		return
	}

	a, questions, err := h.svc.GetForManage(r.Context(), assessID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Asesmen Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, a.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola asesmen ini.", "/dashboard"))
		return
	}

	_ = r.ParseForm()
	in := readAssessmentInput(r)
	if err := h.svc.Update(r.Context(), p.UserID, assessID, in, web.ClientIP(r)); err != nil {
		c, _ := h.courseSvc.GetByID(r.Context(), a.CourseID)
		modules, _ := h.moduleSvc.ListByCourse(r.Context(), a.CourseID, false)
		web.Render(w, r, mapErrorStatus(err), AssessmentFormPage(c, &a, in, modules, questions, web.SafeErrorMessage(mapErrorStatus(err), err), ""))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/assessments/%d/edit?flash=updated", assessID))
}

func (h *Handler) deleteAssessment(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	assessID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || assessID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID asesmen tidak valid.", "/dashboard"))
		return
	}

	a, _, err := h.svc.GetForManage(r.Context(), assessID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Asesmen Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, a.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk menghapus asesmen ini.", "/dashboard"))
		return
	}

	courseID, err := h.svc.Delete(r.Context(), p.UserID, assessID, web.ClientIP(r))
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Menghapus Asesmen", web.SafeErrorMessage(mapErrorStatus(err), err), fmt.Sprintf("/manage/courses/%d/assessments", a.CourseID)))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/courses/%d/assessments?flash=deleted", courseID))
}

func (h *Handler) addQuestion(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	assessID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || assessID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID asesmen tidak valid.", "/dashboard"))
		return
	}

	a, questions, err := h.svc.GetForManage(r.Context(), assessID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Asesmen Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, a.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk mengelola soal asesmen ini.", "/dashboard"))
		return
	}

	_ = r.ParseForm()
	qIn := readQuestionInput(r, len(questions)+1)
	if _, err := h.svc.AddQuestion(r.Context(), p.UserID, assessID, qIn, web.ClientIP(r)); err != nil {
		c, _ := h.courseSvc.GetByID(r.Context(), a.CourseID)
		modules, _ := h.moduleSvc.ListByCourse(r.Context(), a.CourseID, false)
		web.Render(w, r, mapErrorStatus(err), AssessmentFormPage(c, &a, assessmentToInput(a), modules, questions, web.SafeErrorMessage(mapErrorStatus(err), err), ""))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/assessments/%d/edit?flash=question_added", assessID))
}

func (h *Handler) deleteQuestion(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	questionID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || questionID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID soal tidak valid.", "/dashboard"))
		return
	}

	// Look up owning assessment via question_id.
	var assessID int64
	if err := h.svc.pool.QueryRow(r.Context(), `SELECT assessment_id FROM questions WHERE id = $1`, questionID).Scan(&assessID); err != nil {
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("Soal Tidak Ditemukan", ErrNotFound.Error(), "/dashboard"))
		return
	}
	a, _, err := h.svc.GetForManage(r.Context(), assessID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Asesmen Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, a.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk menghapus soal ini.", "/dashboard"))
		return
	}

	if _, err := h.svc.DeleteQuestion(r.Context(), p.UserID, questionID, web.ClientIP(r)); err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Menghapus Soal", web.SafeErrorMessage(mapErrorStatus(err), err), fmt.Sprintf("/manage/assessments/%d/edit", assessID)))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/manage/assessments/%d/edit?flash=question_deleted", assessID))
}

func (h *Handler) resultsManage(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	assessID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || assessID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID asesmen tidak valid.", "/dashboard"))
		return
	}

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = web.ClampPage(page)
	a, rows, err := h.svc.ListResultsForManage(r.Context(), assessID, page)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Asesmen Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/dashboard"))
		return
	}
	allowed, err := h.courseSvc.CanManageCourse(r.Context(), p, a.CourseID)
	if err != nil || !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk melihat hasil asesmen ini.", "/dashboard"))
		return
	}

	c, _ := h.courseSvc.GetByID(r.Context(), a.CourseID)
	web.Render(w, r, http.StatusOK, AssessmentResultsPage(c, a, rows, page))
}

func (h *Handler) learnerOverview(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err1 := strconv.ParseInt(chi.URLParam(r, "courseID"), 10, 64)
	assessID, err2 := strconv.ParseInt(chi.URLParam(r, "assessmentID"), 10, 64)
	if err1 != nil || err2 != nil || courseID <= 0 || assessID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Parameter Tidak Valid", "ID kursus atau asesmen tidak valid.", "/my-courses"))
		return
	}

	ov, err := h.svc.GetOverviewForLearner(r.Context(), p.UserID, courseID, assessID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Asesmen Tidak Tersedia", web.SafeErrorMessage(mapErrorStatus(err), err), fmt.Sprintf("/learn/courses/%d", courseID)))
		return
	}

	web.Render(w, r, http.StatusOK, LearnerOverviewPage(ov, web.AllowedErrorBanner(r.URL.Query().Get("err"))))
}

func (h *Handler) startAttempt(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	courseID, err1 := strconv.ParseInt(chi.URLParam(r, "courseID"), 10, 64)
	assessID, err2 := strconv.ParseInt(chi.URLParam(r, "assessmentID"), 10, 64)
	if err1 != nil || err2 != nil || courseID <= 0 || assessID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Parameter Tidak Valid", "ID kursus atau asesmen tidak valid.", "/my-courses"))
		return
	}

	attemptID, err := h.svc.StartAttempt(r.Context(), p.UserID, courseID, assessID, web.ClientIP(r))
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Tidak Dapat Memulai Asesmen", web.SafeErrorMessage(mapErrorStatus(err), err), fmt.Sprintf("/learn/courses/%d/assessments/%d", courseID, assessID)))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/learn/attempts/%d", attemptID))
}

func (h *Handler) takeAttempt(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	attemptID, err := strconv.ParseInt(chi.URLParam(r, "attemptID"), 10, 64)
	if err != nil || attemptID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID percobaan tidak valid.", "/my-courses"))
		return
	}

	view, err := h.svc.GetAttemptForTaking(r.Context(), p.UserID, attemptID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Percobaan Tidak Dapat Diakses", web.SafeErrorMessage(mapErrorStatus(err), err), "/my-courses"))
		return
	}

	web.Render(w, r, http.StatusOK, TakeAttemptPage(view, ""))
}

func (h *Handler) submitAttempt(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	attemptID, err := strconv.ParseInt(chi.URLParam(r, "attemptID"), 10, 64)
	if err != nil || attemptID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID percobaan tidak valid.", "/my-courses"))
		return
	}

	selected, parseErr := parseSelectedAnswers(r)
	if parseErr != nil {
		web.Render(w, r, http.StatusUnprocessableEntity, web.ErrorPage("Gagal Mengirim Jawaban", ErrInvalidAnswer.Error(), "/my-courses"))
		return
	}

	courseID, err := h.svc.SubmitAttempt(r.Context(), p.UserID, attemptID, selected, web.ClientIP(r))
	if err != nil {
		backURL := "/my-courses"
		if courseID > 0 {
			backURL = fmt.Sprintf("/learn/courses/%d", courseID)
		}
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Mengirim Jawaban", web.SafeErrorMessage(mapErrorStatus(err), err), backURL))
		return
	}

	web.Redirect(w, r, fmt.Sprintf("/learn/attempts/%d/result", attemptID))
}

// parseSelectedAnswers reads q_<questionID>=<optionID> form fields. It is
// shared by submit and autosave so both accept exactly the same shape.
func parseSelectedAnswers(r *http.Request) (map[int64]int64, error) {
	_ = r.ParseForm()
	selected := make(map[int64]int64)
	answerFields := 0
	for key, vals := range r.PostForm {
		if strings.HasPrefix(key, "q_") {
			answerFields++
			if answerFields > 200 {
				return nil, ErrInvalidAnswer
			}
		}
		if !strings.HasPrefix(key, "q_") || len(vals) == 0 {
			continue
		}
		if len(vals) > 1 {
			return nil, ErrInvalidAnswer
		}
		rawOpt := strings.TrimSpace(vals[0])
		if rawOpt == "" {
			continue
		}
		qID, err1 := strconv.ParseInt(strings.TrimPrefix(key, "q_"), 10, 64)
		optID, err2 := strconv.ParseInt(rawOpt, 10, 64)
		if err1 != nil || err2 != nil || qID <= 0 || optID <= 0 {
			return nil, ErrInvalidAnswer
		}
		selected[qID] = optID
	}
	return selected, nil
}

// autosaveAttempt stores the learner's current answers as ungraded drafts.
// CSRF is enforced by the global middleware (the fetch sends the form's
// csrf_token field); the service enforces ownership, audience, and deadline.
func (h *Handler) autosaveAttempt(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	attemptID, err := strconv.ParseInt(chi.URLParam(r, "attemptID"), 10, 64)
	if err != nil || attemptID <= 0 {
		http.Error(w, "ID percobaan tidak valid.", http.StatusBadRequest)
		return
	}
	key := fmt.Sprintf("autosave:%d:%d", p.UserID, attemptID)
	userKey := fmt.Sprintf("autosave-user:%d", p.UserID)
	if !h.autosaveUserLimiter.TryAcquire(userKey) || !h.autosaveLimiter.TryAcquire(key) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.autosaveLimiter.RetryAfter(key).Seconds())+1))
		http.Error(w, "Terlalu banyak autosave; coba lagi sebentar lagi.", http.StatusTooManyRequests)
		return
	}
	selected, parseErr := parseSelectedAnswers(r)
	if parseErr != nil {
		http.Error(w, ErrInvalidAnswer.Error(), http.StatusUnprocessableEntity)
		return
	}
	if err := h.svc.SaveDraftAnswers(r.Context(), p.UserID, attemptID, selected); err != nil {
		status := mapErrorStatus(err)
		msg := err.Error()
		if status >= 500 {
			slog.Error("autosave failed", "user_id", p.UserID, "attempt_id", attemptID, "error", err)
			msg = "Gagal menyimpan jawaban. Silakan coba lagi."
		}
		http.Error(w, msg, status)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("tersimpan"))
}

func (h *Handler) attemptResult(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	attemptID, err := strconv.ParseInt(chi.URLParam(r, "attemptID"), 10, 64)
	if err != nil || attemptID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID percobaan tidak valid.", "/my-courses"))
		return
	}

	res, err := h.svc.GetAttemptResult(r.Context(), p.UserID, attemptID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Hasil Tidak Tersedia", web.SafeErrorMessage(mapErrorStatus(err), err), "/my-courses"))
		return
	}

	web.Render(w, r, http.StatusOK, AttemptResultPage(res))
}

func readAssessmentInput(r *http.Request) SaveAssessmentInput {
	// Invalid module_id becomes a sentinel the service rejects, instead of
	// silently meaning "no module selected".
	modID, err := validate.OptionalID(r.FormValue("module_id"))
	if err != nil {
		invalid := int64(-1)
		modID = &invalid
	}
	timeLimit, _ := strconv.Atoi(r.FormValue("time_limit_minutes"))
	maxAttempts, _ := strconv.Atoi(r.FormValue("max_attempts"))
	passingScore := -1.0
	if rawScore := strings.TrimSpace(r.FormValue("passing_score")); rawScore != "" {
		parsed, err := strconv.ParseFloat(rawScore, 64)
		if err == nil && !math.IsNaN(parsed) && !math.IsInf(parsed, 0) {
			passingScore = parsed
		}
	}

	return SaveAssessmentInput{
		ModuleID:         modID,
		Title:            r.FormValue("title"),
		Description:      r.FormValue("description"),
		IsRequired:       r.FormValue("is_required") == "on",
		TimeLimitMinutes: timeLimit,
		MaxAttempts:      maxAttempts,
		PassingScore:     passingScore,
		IsPublished:      r.FormValue("is_published") == "on",
	}
}

func assessmentToInput(a Assessment) SaveAssessmentInput {
	return SaveAssessmentInput{
		ModuleID:         a.ModuleID,
		Title:            a.Title,
		Description:      a.Description,
		IsRequired:       a.IsRequired,
		TimeLimitMinutes: a.TimeLimitMinutes,
		MaxAttempts:      a.MaxAttempts,
		PassingScore:     a.PassingScore,
		IsPublished:      a.IsPublished,
	}
}

func readQuestionInput(r *http.Request, defaultSort int) SaveQuestionInput {
	qType := strings.TrimSpace(r.FormValue("question_type"))
	points := 1.0
	if rawPoints := strings.TrimSpace(r.FormValue("points")); rawPoints != "" {
		parsed, err := strconv.ParseFloat(rawPoints, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed <= 0 {
			points = -1
		} else {
			points = parsed
		}
	}
	sortOrder, _ := strconv.Atoi(r.FormValue("sort_order"))
	if sortOrder <= 0 {
		sortOrder = defaultSort
	}

	if qType == "true_false" {
		tfCorrect := r.FormValue("tf_correct")
		return SaveQuestionInput{
			QuestionType: "true_false",
			Prompt:       r.FormValue("prompt"),
			Points:       points,
			SortOrder:    sortOrder,
			Options: []OptionInput{
				{Text: "Benar", IsCorrect: tfCorrect == "true"},
				{Text: "Salah", IsCorrect: tfCorrect == "false"},
			},
		}
	}

	correctIdx, _ := strconv.Atoi(r.FormValue("correct_option"))
	var opts []OptionInput
	for i := 1; i <= 6; i++ {
		txt := strings.TrimSpace(r.FormValue(fmt.Sprintf("option_%d", i)))
		if txt == "" {
			continue
		}
		opts = append(opts, OptionInput{
			Text:      txt,
			IsCorrect: i == correctIdx,
		})
	}
	return SaveQuestionInput{
		QuestionType: qType,
		Prompt:       r.FormValue("prompt"),
		Points:       points,
		SortOrder:    sortOrder,
		Options:      opts,
	}
}

func mapErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrInUse), errors.Is(err, ErrAssessmentFrozen), errors.Is(err, ErrMaxAttemptsReached), errors.Is(err, ErrPrerequisitesNotMet), errors.Is(err, ErrAttemptClosed), errors.Is(err, ErrAttemptNotSubmitted):
		return http.StatusConflict
	case errors.Is(err, ErrAttemptExpired):
		return http.StatusGone
	case errors.Is(err, ErrValidation), errors.Is(err, ErrAssessmentNotReady), errors.Is(err, ErrLastQuestionPublished), errors.Is(err, ErrInvalidAnswer):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}
