package auth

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

// Handler serves login, logout, and password change endpoints.
type Handler struct {
	svc         *Service
	rateLimiter *web.LoginRateLimiter
	// changeLimiter caps password-change attempts per user+IP.
	changeLimiter *web.RateLimiter
	// ipLimiter caps failed logins per IP across all accounts.
	ipLimiter  *web.RateLimiter
	cookieName string
	sessionTTL time.Duration
	isProd     bool
}

// loginIPAttempts bounds failed (and in-flight) logins per IP in
// loginIPWindow. It is deliberately much looser than the per-account limit:
// one office or class shares a public IP, and a few typos there must not lock
// everybody out. Guessing one account stays capped by the IP+email limiter.
const (
	loginIPAttempts = 120
	loginIPWindow   = 5 * time.Minute
)

// NewHandler constructs an auth Handler. rateLimiter bounds failed logins per
// IP+email.
func NewHandler(svc *Service, rateLimiter *web.LoginRateLimiter, cookieName string, sessionTTL time.Duration, isProd bool) *Handler {
	return &Handler{
		svc:           svc,
		rateLimiter:   rateLimiter,
		changeLimiter: web.NewRateLimiter(5, 15*time.Minute),
		ipLimiter:     web.NewRateLimiter(loginIPAttempts, loginIPWindow),
		cookieName:    cookieName,
		sessionTTL:    sessionTTL,
		isProd:        isProd,
	}
}

// ChangeLimiter returns the password-change rate limiter so the server can run periodic cleanup.
func (h *Handler) ChangeLimiter() *web.RateLimiter {
	return h.changeLimiter
}

// IPLimiter returns the per-IP login limiter so the server can run periodic cleanup.
func (h *Handler) IPLimiter() *web.RateLimiter {
	return h.ipLimiter
}

// RegisterRoutes mounts auth routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Get("/login", h.showLogin)
	r.Post("/login", h.submitLogin)

	r.With(web.RequireAuth).Post("/logout", h.logout)
	r.With(web.RequireAuth).Get("/profile/change-password", h.showChangePassword)
	r.With(web.RequireAuth).Post("/profile/change-password", h.submitChangePassword)
}

func (h *Handler) showLogin(w http.ResponseWriter, r *http.Request) {
	if p := web.PrincipalFromContext(r.Context()); p != nil {
		web.Redirect(w, r, "/dashboard")
		return
	}

	errMsg := ""
	notice := ""
	switch r.URL.Query().Get("notice") {
	case "logout":
		notice = "Anda telah berhasil keluar."
	case "logout_partial":
		errMsg = "Cookie lokal telah dihapus, tetapi sesi di server gagal dicabut. Tutup browser atau hubungi administrator jika Anda menggunakan perangkat bersama."
	case "registered":
		notice = "Pendaftaran berhasil dikirim. Akun Anda akan aktif setelah disetujui oleh administrator."
	case "session_expired":
		notice = "Sesi Anda telah berakhir. Silakan masuk kembali untuk melanjutkan."
	}

	nextPath := sanitizeNextPath(r.URL.Query().Get("next"))
	web.Render(w, r, http.StatusOK, LoginPage("", nextPath, errMsg, notice))
}

func (h *Handler) submitLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, LoginPage("", "", "Permintaan tidak valid.", ""))
		return
	}

	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	password := r.FormValue("password")
	nextPath := sanitizeNextPath(r.FormValue("next"))
	ip := web.ClientIP(r)
	limitIP := web.RateLimitIP(ip)
	ipKey := "ip:" + limitIP
	emailForKey := email
	if len(emailForKey) > 254 {
		emailForKey = emailForKey[:254]
	}
	// IP+email, never email alone: an attacker must not lock the victim
	// out from everywhere by failing logins with the victim's email.
	emailKey := "ipemail:" + limitIP + ":" + emailForKey

	if !h.ipLimiter.TryAcquire(ipKey) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.ipLimiter.RetryAfter(ipKey).Seconds())+1))
		web.Render(w, r, http.StatusTooManyRequests, LoginPage(
			email,
			nextPath,
			"Terlalu banyak percobaan masuk yang gagal. Silakan tunggu beberapa menit sebelum mencoba lagi.",
			"",
		))
		return
	}
	if emailForKey != "" && !h.rateLimiter.TryAcquire(emailKey) {
		// Nothing was guessed, so this must not use up the shared IP quota:
		// one person retrying a locked account would lock out the whole office.
		h.ipLimiter.Release(ipKey)
		w.Header().Set("Retry-After", strconv.Itoa(int(h.rateLimiter.RetryAfter(emailKey).Seconds())+1))
		web.Render(w, r, http.StatusTooManyRequests, LoginPage(
			email,
			nextPath,
			"Terlalu banyak percobaan masuk yang gagal. Silakan tunggu beberapa menit sebelum mencoba lagi.",
			"",
		))
		return
	}

	rawToken, principal, err := h.svc.Authenticate(r.Context(), email, password, ip, r.UserAgent())
	if err != nil {

		status := http.StatusUnauthorized
		msg := "Email atau kata sandi tidak valid."
		var rejectedErr *AccountRejectedError
		switch {
		case errors.As(err, &rejectedErr):
			status = http.StatusForbidden
			msg = rejectedErr.Error()
		case errors.Is(err, ErrAccountInactive):
			status = http.StatusForbidden
			msg = err.Error()
		case errors.Is(err, ErrAccountSuspended):
			status = http.StatusForbidden
			msg = err.Error()
		case !errors.Is(err, ErrInvalidCredentials):
			slog.Error("authenticate failed", "error", err)
			status = http.StatusInternalServerError
			msg = "Terjadi kesalahan sistem saat memproses login."
		}

		web.Render(w, r, status, LoginPage(email, nextPath, msg, ""))
		return
	}

	// Give back only this attempt: a full reset would let anyone with one
	// valid account keep clearing the IP counter while guessing others.
	h.ipLimiter.Release(ipKey)
	h.rateLimiter.Reset(emailKey)

	http.SetCookie(w, &http.Cookie{
		Name:     h.cookieName,
		Value:    rawToken,
		Path:     "/",
		Expires:  time.Now().Add(h.sessionTTL),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.isProd,
	})

	if principal.MustChangePassword {
		web.Redirect(w, r, "/profile/change-password")
		return
	}
	if nextPath != "" {
		web.Redirect(w, r, nextPath)
		return
	}
	web.Redirect(w, r, "/dashboard")
}

// sanitizeNextPath allows only same-origin relative paths after login,
// blocking open redirects (absolute URLs, protocol-relative //, backslashes,
// control chars, and auth loop targets).
func sanitizeNextPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 512 || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") {
		return ""
	}
	if strings.ContainsAny(s, "\\\r\n\t") {
		return ""
	}
	pathOnly, _, _ := strings.Cut(s, "?")
	switch pathOnly {
	case "/login", "/logout", "/register":
		return ""
	}
	if strings.HasPrefix(pathOnly, "/api/") ||
		strings.HasSuffix(pathOnly, "/download") ||
		strings.HasSuffix(pathOnly, "/view") ||
		strings.HasSuffix(pathOnly, "/export") {
		return ""
	}
	return s
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	revokeFailed := false
	if p != nil {
		if err := h.svc.Logout(r.Context(), p.SessionID, p.UserID, web.ClientIP(r)); err != nil {
			slog.Error("logout error", "user_id", p.UserID, "error", err)
			revokeFailed = true
		}
	}

	http.SetCookie(w, &http.Cookie{
		Name:     h.cookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.isProd,
	})

	if revokeFailed {
		web.Redirect(w, r, "/login?notice=logout_partial")
		return
	}
	web.Redirect(w, r, "/login?notice=logout")
}

func (h *Handler) showChangePassword(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	web.Render(w, r, http.StatusOK, ChangePasswordPage(p.MustChangePassword, "", ""))
}

func (h *Handler) submitChangePassword(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, ChangePasswordPage(p.MustChangePassword, "Permintaan tidak valid.", ""))
		return
	}

	currentPassword := r.FormValue("current_password")
	newPassword := r.FormValue("new_password")
	confirmPassword := r.FormValue("confirm_password")

	if newPassword != confirmPassword {
		web.Render(w, r, http.StatusUnprocessableEntity, ChangePasswordPage(p.MustChangePassword, "Konfirmasi kata sandi baru tidak cocok.", ""))
		return
	}

	ip := web.ClientIP(r)
	limitKey := "changepw:" + web.RateLimitIP(ip) + ":" + strconv.FormatInt(p.UserID, 10)
	if !h.changeLimiter.TryAcquire(limitKey) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.changeLimiter.RetryAfter(limitKey).Seconds())+1))
		web.Render(w, r, http.StatusTooManyRequests, ChangePasswordPage(p.MustChangePassword, "Terlalu banyak percobaan mengganti kata sandi. Silakan tunggu beberapa menit.", ""))
		return
	}

	rawToken, err := h.svc.ChangePasswordAndRotate(r.Context(), p.UserID, p.SessionID, currentPassword, newPassword, ip, r.UserAgent())
	if err != nil {
		status := http.StatusUnprocessableEntity
		msg := err.Error()
		if errors.Is(err, ErrInvalidCredentials) {
			msg = "Kata sandi saat ini tidak sesuai."
		} else if !errors.Is(err, ErrWeakPassword) && !errors.Is(err, ErrSamePassword) {
			slog.Error("change password error", "user_id", p.UserID, "error", err)
			status = http.StatusInternalServerError
			msg = "Gagal memperbarui kata sandi."
		}
		web.Render(w, r, status, ChangePasswordPage(p.MustChangePassword, msg, ""))
		return
	}

	h.changeLimiter.Reset(limitKey)
	// Session rotated: replace the cookie with the fresh token.
	http.SetCookie(w, &http.Cookie{
		Name:     h.cookieName,
		Value:    rawToken,
		Path:     "/",
		Expires:  time.Now().Add(h.sessionTTL),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.isProd,
	})

	if p.MustChangePassword {
		web.Redirect(w, r, "/dashboard")
		return
	}
	web.Render(w, r, http.StatusOK, ChangePasswordPage(false, "", "Kata sandi berhasil diperbarui. Sesi lama pada semua perangkat telah dicabut dan sesi Anda diperbarui."))
}
