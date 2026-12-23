package registration

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves public external registration and admin registration approval routes.
type Handler struct {
	svc         *Service
	rateLimiter *web.RateLimiter
}

// NewHandler constructs a registration Handler. A nil rateLimiter gets a
// fail-safe default so public registration is never left unbounded: every
// submission runs Argon2id (64 MiB) and creates an approval-queue entry.
func NewHandler(svc *Service, rateLimiter *web.RateLimiter) *Handler {
	if rateLimiter == nil {
		rateLimiter = web.NewRateLimiter(10, time.Hour)
	}
	return &Handler{svc: svc, rateLimiter: rateLimiter}
}

// RegisterRoutes mounts public and admin registration routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Get("/register", h.showRegister)
	r.Post("/register", h.submitRegister)

	r.Group(func(admin chi.Router) {
		admin.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin))
		admin.Get("/admin/registrations", h.listAdmin)
		admin.Post("/admin/registrations/{id}/approve", h.approve)
		admin.Post("/admin/registrations/{id}/reject", h.reject)
	})
}

func (h *Handler) showRegister(w http.ResponseWriter, r *http.Request) {
	if p := web.PrincipalFromContext(r.Context()); p != nil {
		web.Redirect(w, r, "/dashboard")
		return
	}
	web.Render(w, r, http.StatusOK, RegisterPage(RegisterInput{}, "", false))
}

func (h *Handler) submitRegister(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, RegisterPage(RegisterInput{}, "Permintaan tidak valid.", false))
		return
	}

	in := RegisterInput{
		FullName:         r.FormValue("full_name"),
		Email:            r.FormValue("email"),
		Phone:            r.FormValue("phone"),
		OrganizationName: r.FormValue("organization_name"),
		Password:         r.FormValue("password"),
		PasswordConfirm:  r.FormValue("password_confirm"),
		ApplicantNotes:   r.FormValue("applicant_notes"),
	}

	// Bound public registration attempts per IP and per IP+email before any
	// Argon2id hashing or database work. Never per email alone: that would
	// let an attacker lock a victim's email out of registration entirely.
	// TryAcquire reserves quota atomically for concurrent bursts.
	ip := web.ClientIP(r)
	ipKey := "register-ip:" + web.RateLimitIP(ip)
	emailForKey := strings.ToLower(strings.TrimSpace(in.Email))
	if len(emailForKey) > 254 {
		emailForKey = emailForKey[:254]
	}
	emailKey := "register-ipemail:" + web.RateLimitIP(ip) + ":" + emailForKey
	if !h.rateLimiter.TryAcquire(ipKey) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.rateLimiter.RetryAfter(ipKey).Seconds())+1))
		in.Password = ""
		in.PasswordConfirm = ""
		web.Render(w, r, http.StatusTooManyRequests, RegisterPage(in,
			"Terlalu banyak percobaan pendaftaran. Silakan tunggu beberapa saat sebelum mencoba lagi.", false))
		return
	}
	if emailForKey != "" && !h.rateLimiter.TryAcquire(emailKey) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.rateLimiter.RetryAfter(emailKey).Seconds())+1))
		in.Password = ""
		in.PasswordConfirm = ""
		web.Render(w, r, http.StatusTooManyRequests, RegisterPage(in,
			"Terlalu banyak percobaan pendaftaran. Silakan tunggu beberapa saat sebelum mencoba lagi.", false))
		return
	}
	_, err := h.svc.RegisterExternal(r.Context(), in, ip)
	if err != nil {
		// Do not reveal whether the email is already registered or has a
		// pending request: answer exactly like a fresh submission.
		if errors.Is(err, ErrEmailAlreadyRegistered) || errors.Is(err, ErrPendingRequestExists) {
			web.Render(w, r, http.StatusCreated, RegisterPage(RegisterInput{}, "", true))
			return
		}
		status := http.StatusUnprocessableEntity
		msg := err.Error()
		switch {
		case errors.Is(err, ErrValidation):
			status = http.StatusUnprocessableEntity
		default:
			slog.Error("register external failed", "error", err)
			status = http.StatusInternalServerError
			msg = "Terjadi kesalahan sistem saat memproses pendaftaran."
		}
		in.Password = ""
		in.PasswordConfirm = ""
		web.Render(w, r, status, RegisterPage(in, msg, false))
		return
	}

	web.Render(w, r, http.StatusCreated, RegisterPage(RegisterInput{}, "", true))
}

func (h *Handler) listAdmin(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	if statusFilter == "" {
		statusFilter = "pending"
	}
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	const pageSize = 20

	if p := web.PrincipalFromContext(r.Context()); p != nil {
		auditStatus := "other"
		switch statusFilter {
		case "pending", "approved", "rejected", "all":
			auditStatus = statusFilter
		}
		if err := h.svc.AuditListView(r.Context(), p.UserID, auditStatus, web.ClientIP(r)); err != nil {
			slog.Error("audit registration list view failed", "user_id", p.UserID, "error", err)
			web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal mencatat audit akses daftar registrasi.", "/dashboard"))
			return
		}
	}
	items, total, err := h.svc.ListRequests(r.Context(), statusFilter, search, page, pageSize)
	if err != nil {
		slog.Error("list registration requests failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat daftar registrasi.", "/dashboard"))
		return
	}

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "approved":
		flash = "Permohonan registrasi telah disetujui dan akun peserta telah diaktifkan."
	case "rejected":
		flash = "Permohonan registrasi telah ditolak."
	}
	errBanner := web.AllowedErrorBanner(r.URL.Query().Get("err"))

	vm := AdminListVM{
		Items:        items,
		StatusFilter: statusFilter,
		Search:       search,
		Page:         page,
		PageSize:     pageSize,
		Total:        total,
		Flash:        flash,
		ErrorMsg:     errBanner,
	}

	if web.IsHTMX(r) {
		web.Render(w, r, http.StatusOK, RegistrationsTablePartial(vm))
		return
	}
	web.Render(w, r, http.StatusOK, AdminRegistrationsPage(vm))
}

func (h *Handler) approve(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	reqID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || reqID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID permohonan tidak valid.", "/admin/registrations"))
		return
	}

	_ = r.ParseForm()
	notes := r.FormValue("review_notes")

	if err := h.svc.Approve(r.Context(), reqID, p.UserID, notes, web.ClientIP(r)); err != nil {
		status := http.StatusUnprocessableEntity
		if errors.Is(err, ErrRequestNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, ErrRequestAlreadyProcessed) {
			status = http.StatusConflict
		} else {
			slog.Error("approve registration failed", "request_id", reqID, "error", err)
			status = http.StatusInternalServerError
		}
		if web.IsHTMX(r) {
			// Swap in the table partial carrying the alert, like reject:
			// plain-text http.Error is dropped by HTMX and only the
			// generic connection banner would show.
			h.renderTableErrorAfterAction(w, r, status, web.SafeErrorMessage(status, err))
			return
		}
		web.Render(w, r, status, web.ErrorPage("Gagal Menyetujui Registrasi", web.SafeErrorMessage(status, err), "/admin/registrations"))
		return
	}

	if web.IsHTMX(r) {
		h.renderTableAfterAction(w, r, "Permohonan disetujui dan akun diaktifkan.")
		return
	}
	web.Redirect(w, r, "/admin/registrations?flash=approved")
}

func (h *Handler) reject(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	reqID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || reqID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID permohonan tidak valid.", "/admin/registrations"))
		return
	}

	_ = r.ParseForm()
	notes := r.FormValue("review_notes")

	if err := h.svc.Reject(r.Context(), reqID, p.UserID, notes, web.ClientIP(r)); err != nil {
		status := http.StatusUnprocessableEntity
		if errors.Is(err, ErrRequestNotFound) {
			status = http.StatusNotFound
		} else if errors.Is(err, ErrRequestAlreadyProcessed) {
			status = http.StatusConflict
		} else if !errors.Is(err, ErrReviewNotesRequired) {
			slog.Error("reject registration failed", "request_id", reqID, "error", err)
			status = http.StatusInternalServerError
		}
		if web.IsHTMX(r) {
			h.renderTableErrorAfterAction(w, r, status, web.SafeErrorMessage(status, err))
			return
		}
		web.Render(w, r, status, web.ErrorPage("Gagal Menolak Registrasi", web.SafeErrorMessage(status, err), "/admin/registrations"))
		return
	}

	if web.IsHTMX(r) {
		h.renderTableAfterAction(w, r, "Permohonan ditolak.")
		return
	}
	web.Redirect(w, r, "/admin/registrations?flash=rejected")
}

func (h *Handler) renderTableAfterAction(w http.ResponseWriter, r *http.Request, flash string) {
	statusFilter := r.FormValue("current_status")
	if statusFilter == "" {
		statusFilter = "pending"
	}
	items, total, err := h.svc.ListRequests(r.Context(), statusFilter, r.FormValue("q"), 1, 20)
	if err != nil {
		http.Error(w, "gagal memuat ulang daftar", http.StatusInternalServerError)
		return
	}
	web.Render(w, r, http.StatusOK, RegistrationsTablePartial(AdminListVM{
		Items:        items,
		StatusFilter: statusFilter,
		Search:       r.FormValue("q"),
		Page:         1,
		PageSize:     20,
		Total:        total,
		Flash:        flash,
	}))
}

func (h *Handler) renderTableErrorAfterAction(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	statusFilter := r.FormValue("current_status")
	if statusFilter == "" {
		statusFilter = "pending"
	}
	items, total, err := h.svc.ListRequests(r.Context(), statusFilter, r.FormValue("q"), 1, 20)
	if err != nil {
		http.Error(w, errMsg, status)
		return
	}
	web.Render(w, r, status, RegistrationsTablePartial(AdminListVM{
		Items:        items,
		StatusFilter: statusFilter,
		Search:       r.FormValue("q"),
		Page:         1,
		PageSize:     20,
		Total:        total,
		ErrorMsg:     errMsg,
	}))
}
