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

// Handler serves login, logout, MFA verification, and account security endpoints.
type Handler struct {
	svc         *Service
	rateLimiter *web.LoginRateLimiter
	// changeLimiter caps password-change and MFA management attempts per user+IP.
	changeLimiter *web.RateLimiter
	// mfaLimiter caps second-factor OTP/recovery guesses per user+IP.
	mfaLimiter *web.RateLimiter
	// mfaAccountLimiter caps wrong second-factor codes per user across all IPs.
	mfaAccountLimiter *web.RateLimiter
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

// mfaAccountAttempts bounds wrong second-factor codes per account in
// mfaAccountWindow, whatever IP they come from: rotating addresses must not
// buy extra guesses. Only someone who already knows the password reaches this
// step, so an outsider cannot use it to lock an account out.
const (
	mfaAccountAttempts = 10
	mfaAccountWindow   = time.Hour
)

// NewHandler constructs an auth Handler. rateLimiter bounds failed logins per
// IP+email.
func NewHandler(svc *Service, rateLimiter *web.LoginRateLimiter, cookieName string, sessionTTL time.Duration, isProd bool) *Handler {
	return &Handler{
		svc:               svc,
		rateLimiter:       rateLimiter,
		changeLimiter:     web.NewRateLimiter(5, 15*time.Minute),
		mfaLimiter:        web.NewRateLimiter(5, 5*time.Minute),
		mfaAccountLimiter: web.NewRateLimiter(mfaAccountAttempts, mfaAccountWindow),
		ipLimiter:         web.NewRateLimiter(loginIPAttempts, loginIPWindow),
		cookieName:        cookieName,
		sessionTTL:        sessionTTL,
		isProd:            isProd,
	}
}

// ChangeLimiter returns the password-change and MFA-management rate limiter for periodic cleanup.
func (h *Handler) ChangeLimiter() *web.RateLimiter {
	return h.changeLimiter
}

// MFALimiter returns the MFA login challenge rate limiter for periodic cleanup.
func (h *Handler) MFALimiter() *web.RateLimiter {
	return h.mfaLimiter
}

// MFAAccountLimiter returns the per-account MFA limiter for periodic cleanup.
func (h *Handler) MFAAccountLimiter() *web.RateLimiter {
	return h.mfaAccountLimiter
}

// IPLimiter returns the per-IP login limiter so the server can run periodic cleanup.
func (h *Handler) IPLimiter() *web.RateLimiter {
	return h.ipLimiter
}

// RegisterRoutes mounts auth routes onto r.
func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Get("/login", h.showLogin)
	r.Post("/login", h.submitLogin)
	r.Get("/login/mfa", h.showLoginMFA)
	r.Post("/login/mfa", h.submitLoginMFA)

	r.With(web.RequireAuth).Post("/logout", h.logout)
	r.With(web.RequireAuth).Get("/profile/change-password", h.showChangePassword)
	r.With(web.RequireAuth).Post("/profile/change-password", h.submitChangePassword)
	r.With(web.RequireAuth).Get("/profile/mfa", h.showMFASettings)
	r.With(web.RequireAuth).Post("/profile/mfa/setup", h.setupMFA)
	r.With(web.RequireAuth).Post("/profile/mfa/confirm", h.confirmMFA)
	r.With(web.RequireAuth).Post("/profile/mfa/recovery-codes", h.regenMFARecoveryCodes)
	r.With(web.RequireAuth).Post("/profile/mfa/disable", h.disableMFA)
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
	case "mfa_expired":
		notice = "Sesi verifikasi dua faktor telah kedaluwarsa atau tidak valid. Silakan masuk kembali."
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

	outcome, err := h.svc.AuthenticateStep(r.Context(), email, password, ip, r.UserAgent(), nextPath)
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
		case errors.Is(err, ErrMFANotConfigured):
			slog.Error("mfa login blocked: server encryption key missing", "email", email)
			status = http.StatusServiceUnavailable
			msg = "Autentikasi dua faktor (MFA) sedang tidak tersedia karena konfigurasi server belum lengkap."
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

	if outcome.MFAChallengeToken != "" {
		h.setMFACookie(w, outcome.MFAChallengeToken)
		web.Redirect(w, r, "/login/mfa")
		return
	}

	h.setSessionCookie(w, outcome.SessionToken)
	redirectAfterLogin(w, r, outcome.Principal, nextPath)
}

func (h *Handler) showLoginMFA(w http.ResponseWriter, r *http.Request) {
	if p := web.PrincipalFromContext(r.Context()); p != nil {
		web.Redirect(w, r, "/dashboard")
		return
	}
	cookie, err := r.Cookie(h.mfaCookieName())
	if err != nil {
		web.Redirect(w, r, "/login?notice=mfa_expired")
		return
	}
	if _, ok := h.svc.PeekMFAChallenge(r.Context(), cookie.Value); !ok {
		h.clearMFACookie(w)
		web.Redirect(w, r, "/login?notice=mfa_expired")
		return
	}
	web.Render(w, r, http.StatusOK, LoginMFAPage(""))
}

func (h *Handler) submitLoginMFA(w http.ResponseWriter, r *http.Request) {
	if p := web.PrincipalFromContext(r.Context()); p != nil {
		web.Redirect(w, r, "/dashboard")
		return
	}
	cookie, err := r.Cookie(h.mfaCookieName())
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		h.clearMFACookie(w)
		web.Redirect(w, r, "/login?notice=mfa_expired")
		return
	}
	userID, ok := h.svc.PeekMFAChallenge(r.Context(), cookie.Value)
	if !ok {
		h.clearMFACookie(w)
		web.Redirect(w, r, "/login?notice=mfa_expired")
		return
	}
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, LoginMFAPage("Permintaan tidak valid."))
		return
	}

	ip := web.ClientIP(r)
	limitKey := "mfa:" + web.RateLimitIP(ip) + ":" + strconv.FormatInt(userID, 10)
	if !h.mfaLimiter.TryAcquire(limitKey) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.mfaLimiter.RetryAfter(limitKey).Seconds())+1))
		web.Render(w, r, http.StatusTooManyRequests, LoginMFAPage("Terlalu banyak percobaan kode MFA yang salah. Silakan tunggu beberapa menit sebelum mencoba lagi."))
		return
	}

	accountKey := "mfa_account:" + strconv.FormatInt(userID, 10)
	if !h.mfaAccountLimiter.TryAcquire(accountKey) {
		// Nothing was guessed, so this must not use up the IP quota.
		h.mfaLimiter.Release(limitKey)
		w.Header().Set("Retry-After", strconv.Itoa(int(h.mfaAccountLimiter.RetryAfter(accountKey).Seconds())+1))
		web.Render(w, r, http.StatusTooManyRequests, LoginMFAPage("Terlalu banyak kode MFA yang salah untuk akun ini. Silakan coba lagi paling lama satu jam lagi."))
		return
	}

	rawToken, principal, nextPath, err := h.svc.VerifyMFAChallenge(r.Context(), cookie.Value, r.FormValue("code"), ip, r.UserAgent())
	if !errors.Is(err, ErrInvalidMFACode) {
		// Only wrong codes count against the account. Release, not Reset: the
		// owner logging in must not hand a guesser a fresh quota.
		h.mfaAccountLimiter.Release(accountKey)
	}
	if err != nil {
		switch {
		case errors.Is(err, ErrMFAChallengeFailed):
			h.clearMFACookie(w)
			web.Redirect(w, r, "/login?notice=mfa_expired")
		case errors.Is(err, ErrInvalidMFACode):
			web.Render(w, r, http.StatusUnauthorized, LoginMFAPage("Kode autentikator atau kode pemulihan tidak valid."))
		case errors.Is(err, ErrMFANotConfigured):
			web.Render(w, r, http.StatusServiceUnavailable, LoginMFAPage("Autentikasi MFA belum dikonfigurasi pada server."))
		default:
			slog.Error("verify mfa challenge failed", "user_id", userID, "error", err)
			web.Render(w, r, http.StatusInternalServerError, LoginMFAPage("Terjadi kesalahan sistem saat memverifikasi MFA."))
		}
		return
	}

	h.mfaLimiter.Reset(limitKey)
	h.clearMFACookie(w)
	h.setSessionCookie(w, rawToken)
	redirectAfterLogin(w, r, principal, sanitizeNextPath(nextPath))
}

func redirectAfterLogin(w http.ResponseWriter, r *http.Request, principal *web.Principal, nextPath string) {
	if principal != nil && principal.MustChangePassword {
		web.Redirect(w, r, "/profile/change-password")
		return
	}
	if nextPath != "" {
		web.Redirect(w, r, nextPath)
		return
	}
	web.Redirect(w, r, "/dashboard")
}

func (h *Handler) mfaCookieName() string {
	return h.cookieName + "_mfa"
}

func (h *Handler) setSessionCookie(w http.ResponseWriter, rawToken string) {
	http.SetCookie(w, &http.Cookie{
		Name:     h.cookieName,
		Value:    rawToken,
		Path:     "/",
		Expires:  time.Now().Add(h.sessionTTL),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.isProd,
	})
}

func (h *Handler) setMFACookie(w http.ResponseWriter, rawChallenge string) {
	http.SetCookie(w, &http.Cookie{
		Name:     h.mfaCookieName(),
		Value:    rawChallenge,
		Path:     "/",
		MaxAge:   int(mfaChallengeTTL.Seconds()),
		Expires:  time.Now().Add(mfaChallengeTTL),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.isProd,
	})
}

func (h *Handler) clearMFACookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     h.mfaCookieName(),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.isProd,
	})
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
	case "/login", "/login/mfa", "/logout", "/register":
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
	h.clearMFACookie(w)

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
	h.setSessionCookie(w, rawToken)

	if p.MustChangePassword {
		web.Redirect(w, r, "/dashboard")
		return
	}
	web.Render(w, r, http.StatusOK, ChangePasswordPage(false, "", "Kata sandi berhasil diperbarui. Sesi lama pada semua perangkat telah dicabut dan sesi Anda diperbarui."))
}

func (h *Handler) renderMFASettings(w http.ResponseWriter, r *http.Request, status int, userID int64, setup *MFASetupData, recoveryCodes []string, errMsg, successMsg string) {
	st, err := h.svc.GetMFAStatus(r.Context(), userID)
	if err != nil {
		slog.Error("load mfa status failed", "user_id", userID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat status autentikasi dua faktor.", "/profile"))
		return
	}
	web.Render(w, r, status, MFASettingsPage(st, setup, recoveryCodes, errMsg, successMsg))
}

func (h *Handler) showMFASettings(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	h.renderMFASettings(w, r, http.StatusOK, p.UserID, nil, nil, "", "")
}

func (h *Handler) setupMFA(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	setup, err := h.svc.BeginMFASetup(r.Context(), p.UserID, p.Email)
	if err != nil {
		status := http.StatusUnprocessableEntity
		msg := err.Error()
		switch {
		case errors.Is(err, ErrMFANotConfigured):
			status = http.StatusServiceUnavailable
		case errors.Is(err, ErrMFAAlreadyEnabled):
			status = http.StatusConflict
		default:
			slog.Error("begin mfa setup failed", "user_id", p.UserID, "error", err)
			status = http.StatusInternalServerError
			msg = "Gagal menyiapkan kode QR MFA."
		}
		h.renderMFASettings(w, r, status, p.UserID, nil, nil, msg, "")
		return
	}
	h.renderMFASettings(w, r, http.StatusOK, p.UserID, &setup, nil, "", "Pindai kode QR di bawah dengan aplikasi autentikator Anda, lalu masukkan kata sandi dan kode 6 digit untuk mengaktifkan MFA.")
}

func (h *Handler) confirmMFA(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		h.renderMFASettings(w, r, http.StatusBadRequest, p.UserID, nil, nil, "Permintaan tidak valid.", "")
		return
	}
	ip := web.ClientIP(r)
	limitKey := "mfa_manage:" + web.RateLimitIP(ip) + ":" + strconv.FormatInt(p.UserID, 10)
	if !h.changeLimiter.TryAcquire(limitKey) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.changeLimiter.RetryAfter(limitKey).Seconds())+1))
		h.renderMFASettings(w, r, http.StatusTooManyRequests, p.UserID, nil, nil, "Terlalu banyak percobaan verifikasi keamanan. Silakan tunggu beberapa menit.", "")
		return
	}

	codes, err := h.svc.ConfirmMFASetup(r.Context(), p.UserID, p.SessionID, r.FormValue("current_password"), r.FormValue("code"), ip)
	if err != nil {
		status := http.StatusUnprocessableEntity
		msg := err.Error()
		switch {
		case errors.Is(err, ErrInvalidCredentials):
			msg = "Kata sandi saat ini tidak sesuai."
		case errors.Is(err, ErrInvalidMFACode), errors.Is(err, ErrMFASetupMissing):
		case errors.Is(err, ErrMFAAlreadyEnabled):
			status = http.StatusConflict
		case errors.Is(err, ErrMFANotConfigured):
			status = http.StatusServiceUnavailable
		default:
			slog.Error("confirm mfa failed", "user_id", p.UserID, "error", err)
			status = http.StatusInternalServerError
			msg = "Gagal mengaktifkan MFA."
		}
		h.renderMFASettings(w, r, status, p.UserID, nil, nil, msg, "")
		return
	}

	h.changeLimiter.Reset(limitKey)
	h.renderMFASettings(w, r, http.StatusOK, p.UserID, nil, codes, "", "Autentikasi dua faktor (MFA) berhasil diaktifkan dan sesi perangkat lain telah dicabut.")
}

func (h *Handler) regenMFARecoveryCodes(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		h.renderMFASettings(w, r, http.StatusBadRequest, p.UserID, nil, nil, "Permintaan tidak valid.", "")
		return
	}
	ip := web.ClientIP(r)
	limitKey := "mfa_manage:" + web.RateLimitIP(ip) + ":" + strconv.FormatInt(p.UserID, 10)
	if !h.changeLimiter.TryAcquire(limitKey) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.changeLimiter.RetryAfter(limitKey).Seconds())+1))
		h.renderMFASettings(w, r, http.StatusTooManyRequests, p.UserID, nil, nil, "Terlalu banyak percobaan verifikasi keamanan. Silakan tunggu beberapa menit.", "")
		return
	}

	codes, err := h.svc.RegenerateRecoveryCodes(r.Context(), p.UserID, r.FormValue("current_password"), r.FormValue("code"), ip)
	if err != nil {
		status := http.StatusUnprocessableEntity
		msg := err.Error()
		switch {
		case errors.Is(err, ErrInvalidCredentials):
			msg = "Kata sandi saat ini tidak sesuai."
		case errors.Is(err, ErrInvalidMFACode), errors.Is(err, ErrMFANotEnabled):
		case errors.Is(err, ErrMFANotConfigured):
			status = http.StatusServiceUnavailable
		default:
			slog.Error("regenerate mfa recovery codes failed", "user_id", p.UserID, "error", err)
			status = http.StatusInternalServerError
			msg = "Gagal membuat ulang kode pemulihan."
		}
		h.renderMFASettings(w, r, status, p.UserID, nil, nil, msg, "")
		return
	}

	h.changeLimiter.Reset(limitKey)
	h.renderMFASettings(w, r, http.StatusOK, p.UserID, nil, codes, "", "Kode pemulihan baru berhasil dibuat. Seluruh kode pemulihan lama tidak lagi berlaku.")
}

func (h *Handler) disableMFA(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		h.renderMFASettings(w, r, http.StatusBadRequest, p.UserID, nil, nil, "Permintaan tidak valid.", "")
		return
	}
	ip := web.ClientIP(r)
	limitKey := "mfa_manage:" + web.RateLimitIP(ip) + ":" + strconv.FormatInt(p.UserID, 10)
	if !h.changeLimiter.TryAcquire(limitKey) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.changeLimiter.RetryAfter(limitKey).Seconds())+1))
		h.renderMFASettings(w, r, http.StatusTooManyRequests, p.UserID, nil, nil, "Terlalu banyak percobaan verifikasi keamanan. Silakan tunggu beberapa menit.", "")
		return
	}

	if err := h.svc.DisableMFA(r.Context(), p.UserID, p.SessionID, r.FormValue("current_password"), r.FormValue("code"), ip); err != nil {
		status := http.StatusUnprocessableEntity
		msg := err.Error()
		switch {
		case errors.Is(err, ErrInvalidCredentials):
			msg = "Kata sandi saat ini tidak sesuai."
		case errors.Is(err, ErrInvalidMFACode), errors.Is(err, ErrMFANotEnabled):
		case errors.Is(err, ErrMFANotConfigured):
			status = http.StatusServiceUnavailable
		default:
			slog.Error("disable mfa failed", "user_id", p.UserID, "error", err)
			status = http.StatusInternalServerError
			msg = "Gagal menonaktifkan MFA."
		}
		h.renderMFASettings(w, r, status, p.UserID, nil, nil, msg, "")
		return
	}

	h.changeLimiter.Reset(limitKey)
	h.renderMFASettings(w, r, http.StatusOK, p.UserID, nil, nil, "", "Autentikasi dua faktor (MFA) telah dinonaktifkan pada akun Anda dan sesi perangkat lain telah dicabut.")
}
