package certificate

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/course"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// Handler serves public certificate verification, learner certificate download, and admin certificate management.
type Handler struct {
	svc       *Service
	courseSvc *course.Service
	// verifyLimiter caps public verification guesses per IP.
	verifyLimiter *web.RateLimiter
}

// NewHandler constructs a certificate Handler.
func NewHandler(svc *Service, courseSvc *course.Service) *Handler {
	return &Handler{
		svc:           svc,
		courseSvc:     courseSvc,
		verifyLimiter: web.NewRateLimiter(30, time.Minute),
	}
}

// RegisterRoutes mounts public, learner, instructor, and admin certificate routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Get("/verify", h.verifyForm)
	r.Post("/verify", h.verifySubmit)
	// Legacy token links (printed QRs) keep working via the stored hash.
	r.Get("/verify/{token}", h.verifyToken)

	r.Group(func(authGroup chi.Router) {
		authGroup.Use(web.RequireAuth)
		authGroup.Get("/my-certificates", h.myCertificates)
		authGroup.Get("/certificates/{id}/download", h.download)
		authGroup.Post("/certificates/{id}/regenerate-token", h.regenerateToken)
	})

	r.Group(func(mgr chi.Router) {
		mgr.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin, web.RoleInstructor))
		mgr.Get("/manage/courses/{courseID}/certificates", h.courseCertificates)
	})

	r.Group(func(admin chi.Router) {
		admin.Use(web.RequireRole(web.RoleSuperAdmin, web.RoleLearningAdmin))
		admin.Get("/admin/certificates", h.listAdmin)
		admin.Post("/admin/certificates/issue", h.issueManual)
		admin.Post("/admin/certificates/{id}/retry-pdf", h.retryPDF)
		admin.Post("/admin/certificates/{id}/revoke", h.revoke)
	})
}

func (h *Handler) verifyForm(w http.ResponseWriter, r *http.Request) {
	if !h.verifyLimiter.TryAcquire("verify:" + web.RateLimitIP(web.ClientIP(r))) {
		web.Render(w, r, http.StatusTooManyRequests, VerifyLookupPage("Terlalu banyak percobaan verifikasi. Silakan tunggu sebentar.", ""))
		return
	}
	if tok := normalizeVerifyInput(r.URL.Query().Get("token")); tok != "" {
		web.Redirect(w, r, verifyTarget(tok))
		return
	}
	web.Render(w, r, http.StatusOK, VerifyLookupPage("", strings.TrimSpace(r.URL.Query().Get("number"))))
}

// normalizeVerifyInput accepts what people really paste into the public
// form: a certificate number, a bare verification code, or the whole
// verification link.
func normalizeVerifyInput(raw string) string {
	in := strings.TrimSpace(raw)
	if i := strings.LastIndex(in, "/verify/"); i >= 0 {
		in = strings.TrimSpace(in[i+len("/verify/"):])
	}
	return in
}

// verifyTarget picks the lookup page for one input. Certificate numbers
// contain slashes (INP/CERT/2026/00001) and need the recipient name too,
// so they go to the prefilled form; verification codes never contain a
// slash and resolve directly.
func verifyTarget(in string) string {
	if strings.Contains(in, "/") {
		return "/verify?number=" + url.QueryEscape(in)
	}
	return "/verify/" + url.PathEscape(in)
}

func (h *Handler) verifySubmit(w http.ResponseWriter, r *http.Request) {
	if !h.verifyLimiter.TryAcquire("verify:" + web.RateLimitIP(web.ClientIP(r))) {
		web.Render(w, r, http.StatusTooManyRequests, VerifyLookupPage("Terlalu banyak percobaan verifikasi. Silakan tunggu sebentar.", ""))
		return
	}
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, VerifyLookupPage("Permintaan tidak valid.", ""))
		return
	}
	number := strings.TrimSpace(r.FormValue("number"))
	name := strings.TrimSpace(r.FormValue("recipient_name"))
	cert, err := h.svc.GetByNumberAndRecipient(r.Context(), number, name)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			web.Render(w, r, http.StatusNotFound, VerifyResultPage(nil, number))
			return
		}
		slog.Error("verify certificate by number failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memverifikasi sertifikat.", "/verify"))
		return
	}
	web.Render(w, r, http.StatusOK, VerifyResultPage(&cert, number))
}

func (h *Handler) verifyToken(w http.ResponseWriter, r *http.Request) {
	if !h.verifyLimiter.TryAcquire("verify:" + web.RateLimitIP(web.ClientIP(r))) {
		web.Render(w, r, http.StatusTooManyRequests, VerifyLookupPage("Terlalu banyak percobaan verifikasi. Silakan tunggu sebentar.", ""))
		return
	}
	// chi matches on the raw path, so the parameter is still escaped.
	token := chi.URLParam(r, "token")
	if decoded, err := url.PathUnescape(token); err == nil {
		token = decoded
	}
	token = strings.TrimSpace(token)
	if strings.Contains(token, "/") {
		web.Redirect(w, r, verifyTarget(token))
		return
	}
	cert, err := h.svc.GetByVerificationToken(r.Context(), token)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			web.Render(w, r, http.StatusNotFound, VerifyResultPage(nil, token))
			return
		}
		slog.Error("verify certificate failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memverifikasi sertifikat.", "/verify"))
		return
	}
	web.Render(w, r, http.StatusOK, VerifyResultPage(&cert, token))
}

func (h *Handler) myCertificates(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	items, err := h.svc.ListLearnerCertificates(r.Context(), p.UserID)
	if err != nil {
		slog.Error("list learner certificates failed", "user_id", p.UserID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat daftar sertifikat Anda.", "/dashboard"))
		return
	}
	web.Render(w, r, http.StatusOK, MyCertificatesPage(items, ""))
}

// regenerateToken issues a fresh verification link for the owner's
// certificate and shows it exactly once (only the hash is stored).
func (h *Handler) regenerateToken(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	certID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || certID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID sertifikat tidak valid.", "/my-certificates"))
		return
	}
	token, err := h.svc.RegenerateVerificationToken(r.Context(), p.UserID, certID, web.ClientIP(r))
	if err != nil {
		status := mapErrorStatus(err)
		msg := err.Error()
		if status >= 500 {
			slog.Error("regenerate verification token failed", "cert_id", certID, "error", err)
			msg = "Gagal membuat tautan verifikasi baru."
		}
		web.Render(w, r, status, web.ErrorPage("Gagal Membuat Tautan Verifikasi", msg, "/my-certificates"))
		return
	}
	items, err := h.svc.ListLearnerCertificates(r.Context(), p.UserID)
	if err != nil {
		slog.Error("list learner certificates failed", "user_id", p.UserID, "error", err)
		items = nil
	}
	flash := "Tautan verifikasi baru (hanya ditampilkan sekali, simpan sekarang): /verify/" + token +
		". Tautan lama tidak berlaku lagi."
	web.Render(w, r, http.StatusOK, MyCertificatesPage(items, flash))
}

func (h *Handler) courseCertificates(w http.ResponseWriter, r *http.Request) {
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
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak ditugaskan untuk melihat sertifikat kursus ini.", "/dashboard"))
		return
	}

	items, err := h.svc.ListByCourse(r.Context(), courseID)
	if err != nil {
		slog.Error("list course certificates failed", "course_id", courseID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat sertifikat kursus.", "/dashboard"))
		return
	}
	web.Render(w, r, http.StatusOK, CourseCertificatesPage(c, items))
}

func (h *Handler) download(w http.ResponseWriter, r *http.Request) {
	if web.IsCrossSiteFetch(r) {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Permintaan Ditolak", "Unduhan sertifikat tidak dapat dipicu dari situs lain.", "/my-certificates"))
		return
	}
	p := web.PrincipalFromContext(r.Context())
	certID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || certID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID sertifikat tidak valid.", "/my-certificates"))
		return
	}

	cert, err := h.svc.GetByID(r.Context(), certID)
	if err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Sertifikat Tidak Ditemukan", web.SafeErrorMessage(mapErrorStatus(err), err), "/my-certificates"))
		return
	}

	allowed := cert.UserID == p.UserID || p.IsAdmin()
	if !allowed && p.HasRole(web.RoleInstructor) && h.courseSvc != nil {
		allowed, _ = h.courseSvc.IsInstructorAssigned(r.Context(), cert.CourseID, p.UserID)
	}
	if !allowed {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage("403: Akses Ditolak", "Anda tidak memiliki izin untuk mengunduh sertifikat ini.", "/my-certificates"))
		return
	}
	if cert.Status == "revoked" && !p.IsAdmin() {
		web.Render(w, r, http.StatusForbidden, web.ErrorPage(
			"403: Sertifikat Dicabut",
			"Sertifikat ini telah dicabut dan tidak dapat diunduh.",
			"/my-certificates",
		))
		return
	}

	if err := h.svc.AuditDownload(r.Context(), p.UserID, cert.ID, web.ClientIP(r)); err != nil {
		slog.Error("audit certificate download failed", "cert_id", cert.ID, "user_id", p.UserID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal mencatat audit unduhan sertifikat.", "/my-certificates"))
		return
	}

	// Synchronous render only when the PDF is pending/failed; RenderPDF's
	// claim decides whether it is actually due and whether another
	// renderer already owns it, so a download never double-renders.
	var renderErr error
	if cert.PDFStatus == "pending" || cert.PDFStatus == "failed" {
		renderErr = h.svc.RenderPDF(r.Context(), cert.ID)
		if reloaded, reloadErr := h.svc.GetByID(r.Context(), cert.ID); reloadErr == nil {
			cert = reloaded
		}
	}

	if cert.PDFStatus != "generated" || cert.PDFStorageKey == "" {
		msg := "Dokumen PDF sertifikat sedang diproses atau gagal dibuat. Silakan hubungi administrator untuk membuat ulang PDF."
		if errors.Is(renderErr, ErrPDFInProgress) {
			msg = "Dokumen PDF sertifikat sedang dibuat. Silakan coba unduh lagi sebentar lagi."
		}
		web.Render(w, r, http.StatusServiceUnavailable, web.ErrorPage(
			"PDF Sertifikat Belum Tersedia",
			msg,
			"/my-certificates",
		))
		return
	}

	rc, err := h.svc.OpenPDF(cert.PDFStorageKey)
	if err != nil {
		slog.Error("open certificate pdf failed", "certificate_id", certID, "error", err)
		web.Render(w, r, http.StatusNotFound, web.ErrorPage("404: Berkas PDF Tidak Ditemukan", "Berkas PDF sertifikat tidak ditemukan di penyimpanan.", "/my-certificates"))
		return
	}
	defer rc.Close()

	filename := sanitizeCertFilename(cert.CertificateNumber) + ".pdf"
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = io.Copy(w, rc)
}

func (h *Handler) listAdmin(w http.ResponseWriter, r *http.Request) {
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	if statusFilter == "" {
		statusFilter = "all"
	}
	pdfStatusFilter := strings.TrimSpace(r.URL.Query().Get("pdf_status"))
	if pdfStatusFilter == "" {
		pdfStatusFilter = "all"
	}
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	const pageSize = 20

	items, total, err := h.svc.ListAdmin(r.Context(), statusFilter, pdfStatusFilter, search, page, pageSize)
	if err != nil {
		slog.Error("list admin certificates failed", "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat daftar sertifikat.", "/dashboard"))
		return
	}

	eligible, _ := h.svc.ListCompletedWithoutCertificate(r.Context())

	flash := ""
	switch r.URL.Query().Get("flash") {
	case "issued":
		flash = "Sertifikat berhasil diterbitkan."
	case "issued_pdf_failed":
		flash = "Sertifikat berhasil diterbitkan, tetapi PDF-nya gagal dibuat dan akan dicoba lagi secara otomatis. Gunakan tombol Buat ulang PDF bila perlu."
	case "already_active":
		flash = "Sertifikat untuk pendaftaran ini sudah aktif sebelumnya, jadi tidak diterbitkan ulang."
	case "retried":
		flash = "Pembuatan PDF sertifikat berhasil dijalankan ulang."
	case "revoked":
		flash = "Sertifikat berhasil dicabut dan dicatat dalam audit log."
	}

	vm := AdminCertificatesVM{
		Items:           items,
		Eligible:        eligible,
		StatusFilter:    statusFilter,
		PDFStatusFilter: pdfStatusFilter,
		Search:          search,
		Page:            page,
		PageSize:        pageSize,
		Total:           total,
		Flash:           flash,
		ErrorMsg:        web.AllowedErrorBanner(r.URL.Query().Get("err")),
	}
	if web.IsHTMX(r) {
		web.Render(w, r, http.StatusOK, AdminCertificatesTablePartial(vm))
		return
	}
	web.Render(w, r, http.StatusOK, AdminCertificatesPage(vm))
}

func (h *Handler) issueManual(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	_ = r.ParseForm()
	enrollmentID, err := strconv.ParseInt(r.FormValue("enrollment_id"), 10, 64)
	if err != nil || enrollmentID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: Pendaftaran Tidak Valid", "Pilih pendaftaran selesai yang valid.", "/admin/certificates"))
		return
	}
	result, err := h.svc.IssueManual(r.Context(), p.UserID, enrollmentID, web.ClientIP(r))
	if err != nil {
		// Includes ErrAlreadyRevoked -> 409: a revoked certificate is
		// not re-issued through this path.
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Menerbitkan Sertifikat", web.SafeErrorMessage(mapErrorStatus(err), err), "/admin/certificates"))
		return
	}
	if result.Outcome == IssueOutcomeAlreadyActive {
		web.Redirect(w, r, "/admin/certificates?flash=already_active")
		return
	}
	// Show the verification link exactly once (only its hash is stored);
	// never put the token in a redirect URL where it would land in logs.
	items, total, _ := h.svc.ListAdmin(r.Context(), "all", "all", "", 1, 20)
	eligible, _ := h.svc.ListCompletedWithoutCertificate(r.Context())
	flash := "Sertifikat berhasil diterbitkan. Tautan verifikasi (hanya ditampilkan sekali): /verify/" + result.VerificationToken
	if result.PDFError != nil {
		flash += " PDF-nya gagal dibuat dan akan dicoba lagi secara otomatis."
	}
	web.Render(w, r, http.StatusOK, AdminCertificatesPage(AdminCertificatesVM{
		Items: items, Eligible: eligible, StatusFilter: "all", PDFStatusFilter: "all",
		Page: 1, PageSize: 20, Total: total, Flash: flash,
	}))
}

func (h *Handler) retryPDF(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	certID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || certID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID sertifikat tidak valid.", "/admin/certificates"))
		return
	}
	if err := h.svc.RetryPDF(r.Context(), p.UserID, certID, web.ClientIP(r)); err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Membuat Ulang PDF", web.SafeErrorMessage(mapErrorStatus(err), err), "/admin/certificates"))
		return
	}
	web.Redirect(w, r, "/admin/certificates?flash=retried")
}

func (h *Handler) revoke(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	certID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || certID <= 0 {
		web.Render(w, r, http.StatusBadRequest, web.ErrorPage("400: ID Tidak Valid", "ID sertifikat tidak valid.", "/admin/certificates"))
		return
	}
	_ = r.ParseForm()
	if err := h.svc.Revoke(r.Context(), p.UserID, certID, r.FormValue("revocation_reason"), web.ClientIP(r), r.FormValue("actor_password")); err != nil {
		web.Render(w, r, mapErrorStatus(err), web.ErrorPage("Gagal Mencabut Sertifikat", web.SafeErrorMessage(mapErrorStatus(err), err), "/admin/certificates"))
		return
	}
	web.Redirect(w, r, "/admin/certificates?flash=revoked")
}

func sanitizeCertFilename(raw string) string {
	replaced := strings.ReplaceAll(strings.ReplaceAll(raw, "/", "-"), "\\", "-")
	var b strings.Builder
	for _, r := range replaced {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-._")
	if out == "" {
		return "sertifikat"
	}
	return out
}

func mapErrorStatus(err error) int {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrAlreadyRevoked), errors.Is(err, ErrPDFAlreadyGenerated), errors.Is(err, ErrPDFNotDue):
		return http.StatusConflict
	case errors.Is(err, ErrPDFInProgress):
		return http.StatusServiceUnavailable
	case errors.Is(err, ErrEnrollmentNotCompleted), errors.Is(err, ErrReasonRequired), errors.Is(err, ErrValidation):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}
