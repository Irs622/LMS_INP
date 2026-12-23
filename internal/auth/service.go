package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrInvalidCredentials = errors.New("email atau kata sandi tidak valid")
	ErrAccountInactive    = errors.New("akun Anda belum aktif atau masih menunggu persetujuan administrator")
	ErrAccountSuspended   = errors.New("akun Anda sedang ditangguhkan; silakan hubungi administrator")
	ErrWeakPassword       = errors.New("kata sandi baru harus 8 hingga 128 karakter")
	ErrSamePassword       = errors.New("kata sandi baru harus berbeda dengan kata sandi saat ini")
)

// AccountRejectedError indicates an inactive account whose latest registration request was rejected.
type AccountRejectedError struct {
	Reason string
}

func (e *AccountRejectedError) Error() string {
	if reason := strings.TrimSpace(e.Reason); reason != "" {
		return fmt.Sprintf("permohonan registrasi Anda ditolak oleh administrator (Alasan: %s). Anda dapat memperbaiki data dan mendaftar ulang melalui halaman registrasi.", reason)
	}
	return "permohonan registrasi Anda ditolak oleh administrator. Anda dapat mendaftar ulang melalui halaman registrasi."
}

// Service handles credential verification, PostgreSQL-backed sessions, and password changes.
type Service struct {
	pool        *pgxpool.Pool
	sessionTTL  time.Duration
	idleTimeout time.Duration

	loginFailAuditMu sync.Mutex
	loginFailAudit   map[string]time.Time
}

const (
	loginFailAuditWindow = time.Minute
	maxLoginFailAuditKey = 4096
)

// shouldAuditLoginFailure deduplicates repetitive auth.login_failed rows in
// audit_logs (keeping every event in structured slog) so credential stuffing
// does not bloat the append-only table or stall the hash chain lock.
func (s *Service) shouldAuditLoginFailure(key string, now time.Time) bool {
	s.loginFailAuditMu.Lock()
	defer s.loginFailAuditMu.Unlock()
	if s.loginFailAudit == nil {
		s.loginFailAudit = make(map[string]time.Time)
	}
	if last, ok := s.loginFailAudit[key]; ok && now.Sub(last) < loginFailAuditWindow {
		return false
	}
	if len(s.loginFailAudit) >= maxLoginFailAuditKey {
		for k, ts := range s.loginFailAudit {
			if now.Sub(ts) >= loginFailAuditWindow {
				delete(s.loginFailAudit, k)
			}
		}
		if len(s.loginFailAudit) >= maxLoginFailAuditKey {
			// Still full under distributed flood: drop one oldest entry.
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, ts := range s.loginFailAudit {
				if first || ts.Before(oldestTime) {
					oldestKey = k
					oldestTime = ts
					first = false
				}
			}
			if !first {
				delete(s.loginFailAudit, oldestKey)
			}
		}
	}
	s.loginFailAudit[key] = now
	return true
}

// dummyPasswordHash equalizes login timing for unknown emails: the same
// Argon2id verification runs whether or not the account exists.
var dummyPasswordHash string

func init() {
	h, err := HashPassword(context.Background(), "dummy-password-for-timing-equalization")
	if err == nil {
		dummyPasswordHash = h
	}
}

// NewService constructs an auth Service. idleTimeout defaults to 2 hours.
func NewService(pool *pgxpool.Pool, sessionTTL time.Duration, idleTimeout ...time.Duration) *Service {
	idle := 2 * time.Hour
	if len(idleTimeout) > 0 && idleTimeout[0] > 0 {
		idle = idleTimeout[0]
	}
	return &Service{
		pool:        pool,
		sessionTTL:  sessionTTL,
		idleTimeout: idle,
	}
}

// Authenticate validates email/password, enforces active account status, creates a DB session, and returns the raw cookie token.
func (s *Service) Authenticate(ctx context.Context, email, password, ip, userAgent string) (string, *web.Principal, error) {
	normEmail := strings.ToLower(strings.TrimSpace(email))
	if normEmail == "" || password == "" {
		return "", nil, ErrInvalidCredentials
	}

	var (
		userID             int64
		passwordHash       string
		fullName           string
		category           string
		status             string
		mustChangePassword bool
	)
	const userQ = `
		SELECT id, password_hash, full_name, category, status, must_change_password
		FROM users
		WHERE email = $1
	`
	err := s.pool.QueryRow(ctx, userQ, normEmail).Scan(
		&userID, &passwordHash, &fullName, &category, &status, &mustChangePassword,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		// Timing equalization + PII-minimal audit (no email hash: an
		// unsalted hash of an email is dictionary-reversible).
		_, _ = VerifyPassword(ctx, password, dummyPasswordHash)
		slog.Warn("auth.login_failed", "reason", "unknown_email", "ip", ip)
		if s.shouldAuditLoginFailure("unknown_email:"+ip, time.Now()) {
			_ = audit.Write(ctx, s.pool, audit.Entry{
				Action:     "auth.login_failed",
				EntityType: "user",
				Metadata:   map[string]any{"failure_reason": "unknown_email"},
				IPAddress:  ip,
			})
		}
		return "", nil, ErrInvalidCredentials
	}
	if err != nil {
		return "", nil, fmt.Errorf("query user for login: %w", err)
	}

	ok, err := VerifyPassword(ctx, password, passwordHash)
	if err != nil {
		return "", nil, fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		slog.Warn("auth.login_failed", "reason", "bad_password", "user_id", userID, "ip", ip)
		if s.shouldAuditLoginFailure(fmt.Sprintf("bad_password:%s:%d", ip, userID), time.Now()) {
			_ = audit.Write(ctx, s.pool, audit.Entry{
				ActorUserID: &userID,
				Action:      "auth.login_failed",
				EntityType:  "user",
				EntityID:    &userID,
				Metadata:    map[string]any{"failure_reason": "bad_password"},
				IPAddress:   ip,
			})
		}
		return "", nil, ErrInvalidCredentials
	}

	switch status {
	case "inactive":
		var regStatus, reviewNotes string
		regErr := s.pool.QueryRow(ctx, `
			SELECT status, review_notes
			FROM registration_requests
			WHERE user_id = $1
			ORDER BY created_at DESC, id DESC
			LIMIT 1
		`, userID).Scan(&regStatus, &reviewNotes)
		meta := map[string]any{}
		if regErr == nil {
			meta["registration_status"] = regStatus
		}
		_ = audit.Write(ctx, s.pool, audit.Entry{
			ActorUserID: &userID,
			Action:      "auth.login_blocked_inactive",
			EntityType:  "user",
			EntityID:    &userID,
			Metadata:    meta,
			IPAddress:   ip,
		})
		if regErr == nil && regStatus == "rejected" {
			return "", nil, &AccountRejectedError{Reason: reviewNotes}
		}
		return "", nil, ErrAccountInactive
	case "suspended":
		_ = audit.Write(ctx, s.pool, audit.Entry{
			ActorUserID: &userID,
			Action:      "auth.login_blocked_suspended",
			EntityType:  "user",
			EntityID:    &userID,
			IPAddress:   ip,
		})
		return "", nil, ErrAccountSuspended
	case "active":
	default:
		return "", nil, ErrAccountInactive
	}

	roles, err := loadUserRoles(ctx, s.pool, userID)
	if err != nil {
		return "", nil, err
	}

	rawToken, tokenHash, err := generateSessionToken()
	if err != nil {
		return "", nil, err
	}
	csrfToken := deriveCSRFToken(rawToken)

	expiresAt := time.Now().Add(s.sessionTTL)
	var sessionID int64

	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		const insertSessionQ = `
			INSERT INTO sessions (user_id, token_hash, ip_address, user_agent, expires_at)
			VALUES ($1, $2, $3, $4, $5)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, insertSessionQ, userID, tokenHash, ip, truncateString(userAgent, 512), expiresAt).Scan(&sessionID); err != nil {
			return fmt.Errorf("create session: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "auth.login",
			EntityType:  "session",
			EntityID:    &sessionID,
			IPAddress:   ip,
		})
	})
	if err != nil {
		return "", nil, err
	}

	return rawToken, &web.Principal{
		UserID:             userID,
		Email:              normEmail,
		FullName:           fullName,
		Category:           category,
		Status:             status,
		MustChangePassword: mustChangePassword,
		Roles:              roles,
		SessionID:          sessionID,
		CSRFToken:          csrfToken,
	}, nil
}

// ResolveSession validates a raw cookie token against active, unexpired sessions and active users.
func (s *Service) ResolveSession(ctx context.Context, rawToken string) (*web.Principal, error) {
	if strings.TrimSpace(rawToken) == "" {
		return nil, nil
	}

	tokenHash := hashToken(rawToken)
	var p web.Principal
	var lastSeenAt time.Time
	const q = `
		SELECT s.id, u.id, u.email, u.full_name, u.category, u.status,
		       COALESCE(u.avatar_storage_key, ''), u.must_change_password, s.last_seen_at,
		       COALESCE(ARRAY_AGG(r.code ORDER BY r.id ASC) FILTER (WHERE r.code IS NOT NULL), '{}')
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		LEFT JOIN user_roles ur ON ur.user_id = u.id
		LEFT JOIN roles r ON r.id = ur.role_id
		WHERE s.token_hash = $1
		  AND s.revoked_at IS NULL
		  AND s.expires_at > NOW()
		  AND u.status = 'active'
		GROUP BY s.id, u.id
	`
	err := s.pool.QueryRow(ctx, q, tokenHash).Scan(
		&p.SessionID,
		&p.UserID,
		&p.Email,
		&p.FullName,
		&p.Category,
		&p.Status,
		&p.AvatarStorageKey,
		&p.MustChangePassword,
		&lastSeenAt,
		&p.Roles,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolve session: %w", err)
	}

	if s.idleTimeout > 0 && time.Since(lastSeenAt) > s.idleTimeout {
		return nil, nil
	}
	if time.Since(lastSeenAt) > 5*time.Minute {
		// Throttled activity touch for the idle timeout.
		_, _ = s.pool.Exec(ctx, `UPDATE sessions SET last_seen_at = NOW() WHERE id = $1 AND revoked_at IS NULL`, p.SessionID)
	}

	p.CSRFToken = deriveCSRFToken(rawToken)
	return &p, nil
}

// Logout revokes the specified session immediately and records an audit event.
func (s *Service) Logout(ctx context.Context, sessionID, userID int64, ip string) error {
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at = NOW() WHERE id = $1 AND revoked_at IS NULL`, sessionID); err != nil {
			return fmt.Errorf("revoke session: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "auth.logout",
			EntityType:  "session",
			EntityID:    &sessionID,
			IPAddress:   ip,
		})
	})
}

// ChangePassword verifies currentPassword, updates the hash, clears
// must_change_password, and revokes all other sessions.
func (s *Service) ChangePassword(ctx context.Context, userID, currentSessionID int64, currentPassword, newPassword, ip string) error {
	_, err := s.changePassword(ctx, userID, currentSessionID, currentPassword, newPassword, ip, "", false)
	return err
}

// ChangePasswordAndRotate is ChangePassword plus session rotation: every
// existing session (including the current one) is revoked and a fresh
// session token is issued, so a stolen cookie dies with the password change.
func (s *Service) ChangePasswordAndRotate(ctx context.Context, userID, currentSessionID int64, currentPassword, newPassword, ip, userAgent string) (string, error) {
	return s.changePassword(ctx, userID, currentSessionID, currentPassword, newPassword, ip, userAgent, true)
}

func (s *Service) changePassword(ctx context.Context, userID, currentSessionID int64, currentPassword, newPassword, ip, userAgent string, rotate bool) (string, error) {
	if len(newPassword) < 8 || len(newPassword) > 128 {
		return "", ErrWeakPassword
	}
	if currentPassword == newPassword {
		return "", ErrSamePassword
	}

	var storedHash string
	if err := s.pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1`, userID).Scan(&storedHash); err != nil {
		return "", fmt.Errorf("load user password hash: %w", err)
	}

	ok, err := VerifyPassword(ctx, currentPassword, storedHash)
	if err != nil {
		return "", fmt.Errorf("verify current password: %w", err)
	}
	if !ok {
		return "", ErrInvalidCredentials
	}

	newHash, err := HashPassword(ctx, newPassword)
	if err != nil {
		return "", fmt.Errorf("hash new password: %w", err)
	}

	rawToken := ""
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		const updateUserQ = `
			UPDATE users
			SET password_hash = $1, must_change_password = FALSE, updated_at = NOW()
			WHERE id = $2
		`
		if _, err := tx.Exec(ctx, updateUserQ, newHash, userID); err != nil {
			return fmt.Errorf("update password hash: %w", err)
		}

		revokeQ := `
			UPDATE sessions
			SET revoked_at = NOW()
			WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL
		`
		if rotate {
			revokeQ = `
				UPDATE sessions
				SET revoked_at = NOW()
				WHERE user_id = $1 AND revoked_at IS NULL
			`
		}
		revokeArgs := []any{userID, currentSessionID}
		if rotate {
			revokeArgs = []any{userID}
		}
		if _, err := tx.Exec(ctx, revokeQ, revokeArgs...); err != nil {
			return fmt.Errorf("revoke other sessions: %w", err)
		}

		if rotate {
			var tokenHash string
			var genErr error
			rawToken, tokenHash, genErr = generateSessionToken()
			if genErr != nil {
				return genErr
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO sessions (user_id, token_hash, ip_address, user_agent, expires_at)
				VALUES ($1, $2, $3, $4, $5)
			`, userID, tokenHash, ip, truncateString(userAgent, 512), time.Now().Add(s.sessionTTL)); err != nil {
				return fmt.Errorf("create rotated session: %w", err)
			}
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "auth.password_changed",
			EntityType:  "user",
			EntityID:    &userID,
			Metadata:    map[string]any{"session_rotated": rotate},
			IPAddress:   ip,
		})
	})
	return rawToken, err
}

// CleanupExpiredSessions deletes sessions that expired or were revoked more than 7 days ago.
func (s *Service) CleanupExpiredSessions(ctx context.Context) (int64, error) {
	const q = `
		DELETE FROM sessions
		WHERE (expires_at < NOW() - INTERVAL '7 days')
		   OR (revoked_at IS NOT NULL AND revoked_at < NOW() - INTERVAL '7 days')
		   OR (last_seen_at < NOW() - INTERVAL '8 days')
	`
	tag, err := s.pool.Exec(ctx, q)
	if err != nil {
		return 0, fmt.Errorf("cleanup expired sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

func loadUserRoles(ctx context.Context, pool *pgxpool.Pool, userID int64) ([]string, error) {
	const q = `
		SELECT r.code
		FROM user_roles ur
		JOIN roles r ON r.id = ur.role_id
		WHERE ur.user_id = $1
		ORDER BY r.id ASC
	`
	rows, err := pool.Query(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("query user roles: %w", err)
	}
	defer rows.Close()

	var roles []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, fmt.Errorf("scan user role: %w", err)
		}
		roles = append(roles, code)
	}
	return roles, rows.Err()
}

func generateSessionToken() (rawToken, tokenHash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("generate session token: %w", err)
	}
	rawToken = base64.RawURLEncoding.EncodeToString(buf)
	return rawToken, hashToken(rawToken), nil
}

// deriveCSRFToken derives the per-session CSRF synchronizer token from the
// raw session token, which only the browser cookie and this process ever
// see. Nothing CSRF-related is stored in the database, so a database leak
// yields neither a usable session (token_hash) nor a CSRF token.
func deriveCSRFToken(rawSessionToken string) string {
	sum := sha256.Sum256([]byte("inpartner-csrf-v1:" + rawSessionToken))
	return hex.EncodeToString(sum[:])
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

// reauthLimiter caps re-authentication guesses per actor+IP across every
// sensitive action. Without it, a hijacked admin session could brute-force
// the actor password through revoke/reset/settings forms at full speed
// (each guess also burning an argon2 verification).
var reauthLimiter = web.NewRateLimiter(5, 15*time.Minute)

// ErrReauthRateLimited is returned when re-authentication attempts for an
// actor are exhausted; callers surface it as a validation-style error.
var ErrReauthRateLimited = errors.New("terlalu banyak percobaan konfirmasi kata sandi; silakan tunggu beberapa menit")

// ReauthFailureMessage picks the text shown when VerifyActorPassword fails.
// An exhausted quota must say so: reporting it as a wrong password sends the
// admin into retrying a password that is in fact correct.
func ReauthFailureMessage(err error, wrongPassword string) string {
	if errors.Is(err, ErrReauthRateLimited) {
		return ErrReauthRateLimited.Error()
	}
	return wrongPassword
}

// VerifyActorPassword re-authenticates an actor for sensitive actions
// (settings change, admin password reset, certificate revoke, creating or
// promoting admins) so a hijacked session alone is not enough. Attempts
// are rate-limited per actor+IP; a successful verification resets the
// counter. ip may be empty for internal callers (actor-only key).
func VerifyActorPassword(ctx context.Context, pool *pgxpool.Pool, actorID int64, password, ip string) error {
	key := fmt.Sprintf("reauth:%d:%s", actorID, web.RateLimitIP(ip))
	if !reauthLimiter.TryAcquire(key) {
		return ErrReauthRateLimited
	}
	if strings.TrimSpace(password) == "" {
		return ErrInvalidCredentials
	}
	var hash string
	if err := pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1 AND status = 'active'`, actorID).Scan(&hash); err != nil {
		return ErrInvalidCredentials
	}
	ok, err := VerifyPassword(ctx, password, hash)
	if err != nil || !ok {
		return ErrInvalidCredentials
	}
	reauthLimiter.Reset(key)
	return nil
}
