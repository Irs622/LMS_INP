package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/web"

	"github.com/a-h/templ"
	"github.com/jackc/pgx/v5"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"github.com/skip2/go-qrcode"
)

const (
	mfaIssuer            = "INPARTNER LMS"
	mfaChallengeTTL      = 5 * time.Minute
	mfaRecoveryCodeCount = 8
	mfaRecoveryAlphabet  = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	totpPeriodSeconds    = 30
	totpSkewSteps        = 1
)

var (
	ErrMFANotConfigured   = errors.New("autentikasi dua faktor (MFA) belum diaktifkan pada konfigurasi server")
	ErrMFAAlreadyEnabled  = errors.New("autentikasi dua faktor (MFA) sudah aktif pada akun Anda")
	ErrMFANotEnabled      = errors.New("autentikasi dua faktor (MFA) belum aktif pada akun Anda")
	ErrMFASetupMissing    = errors.New("silakan mulai pengaturan MFA terlebih dahulu untuk memindai kode QR")
	ErrInvalidMFACode     = errors.New("kode verifikasi MFA atau kode pemulihan tidak valid")
	ErrMFAChallengeFailed = errors.New("sesi verifikasi MFA tidak ditemukan atau sudah kedaluwarsa; silakan masuk kembali")
	ErrMFARequired        = errors.New("verifikasi dua faktor (MFA) diperlukan")
)

// MFAStatus describes a user's current TOTP MFA enrollment state.
type MFAStatus struct {
	Configured             bool
	Enabled                bool
	PendingSetup           bool
	ConfirmedAt            *time.Time
	RemainingRecoveryCodes int
}

// MFASetupData carries a newly generated TOTP enrollment secret and QR code.
type MFASetupData struct {
	Secret    string
	QRDataURI string
}

func safeQRDataURL(uri string) templ.SafeURL {
	if !strings.HasPrefix(uri, "data:image/png;base64,") {
		return ""
	}
	return templ.SafeURL(uri)
}

// LoginOutcome is returned by AuthenticateStep: either a completed session
// or a pending MFA challenge token requiring second-factor verification.
type LoginOutcome struct {
	SessionToken      string
	Principal         *web.Principal
	MFAChallengeToken string
}

// SetMFAKey configures the 32-byte AES-256-GCM key used to encrypt TOTP
// secrets at rest. Passing a nil or empty slice disables MFA enrollment.
func (s *Service) SetMFAKey(key []byte) {
	if len(key) != 32 {
		s.mfaKey = nil
		return
	}
	cp := make([]byte, 32)
	copy(cp, key)
	s.mfaKey = cp
}

// MFAConfigured reports whether TOTP secret encryption is configured.
func (s *Service) MFAConfigured() bool {
	return len(s.mfaKey) == 32
}

// GetMFAStatus returns the user's current MFA enrollment status and remaining
// unused recovery codes.
func (s *Service) GetMFAStatus(ctx context.Context, userID int64) (MFAStatus, error) {
	st := MFAStatus{Configured: s.MFAConfigured()}
	var enabled bool
	var confirmedAt *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT enabled, confirmed_at
		FROM user_mfa
		WHERE user_id = $1
	`, userID).Scan(&enabled, &confirmedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return MFAStatus{}, fmt.Errorf("load mfa status: %w", err)
	}
	if err == nil {
		st.Enabled = enabled
		st.PendingSetup = !enabled
		st.ConfirmedAt = confirmedAt
	}
	if st.Enabled {
		if err := s.pool.QueryRow(ctx, `
			SELECT COUNT(*)::int
			FROM user_mfa_recovery_codes
			WHERE user_id = $1 AND used_at IS NULL
		`, userID).Scan(&st.RemainingRecoveryCodes); err != nil {
			return MFAStatus{}, fmt.Errorf("count recovery codes: %w", err)
		}
	}
	return st, nil
}

// BeginMFASetup generates a fresh TOTP secret, stores it encrypted as pending
// confirmation, and returns the Base32 secret plus a PNG QR data URI.
func (s *Service) BeginMFASetup(ctx context.Context, userID int64, email string) (MFASetupData, error) {
	if !s.MFAConfigured() {
		return MFASetupData{}, ErrMFANotConfigured
	}
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      mfaIssuer,
		AccountName: email,
		Period:      totpPeriodSeconds,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return MFASetupData{}, fmt.Errorf("generate totp secret: %w", err)
	}
	ciphertext, err := encryptMFASecret(s.mfaKey, key.Secret())
	if err != nil {
		return MFASetupData{}, fmt.Errorf("encrypt totp secret: %w", err)
	}
	pngBytes, err := qrcode.Encode(key.URL(), qrcode.Medium, 200)
	if err != nil {
		return MFASetupData{}, fmt.Errorf("encode mfa qr code: %w", err)
	}

	err = database.WithNonAuditTx(ctx, s.pool, func(tx pgx.Tx) error {
		var enabled bool
		err := tx.QueryRow(ctx, `SELECT enabled FROM user_mfa WHERE user_id = $1 FOR UPDATE`, userID).Scan(&enabled)
		if err == nil && enabled {
			return ErrMFAAlreadyEnabled
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lock user_mfa for setup: %w", err)
		}
		const upsertQ = `
			INSERT INTO user_mfa (user_id, secret_ciphertext, enabled, last_used_step, confirmed_at)
			VALUES ($1, $2, FALSE, 0, NULL)
			ON CONFLICT (user_id) DO UPDATE
			  SET secret_ciphertext = EXCLUDED.secret_ciphertext,
			      enabled = FALSE,
			      last_used_step = 0,
			      confirmed_at = NULL,
			      updated_at = NOW()
		`
		if _, err := tx.Exec(ctx, upsertQ, userID, ciphertext); err != nil {
			return fmt.Errorf("store pending mfa secret: %w", err)
		}
		return nil
	})
	if err != nil {
		return MFASetupData{}, err
	}

	return MFASetupData{
		Secret:    key.Secret(),
		QRDataURI: "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes),
	}, nil
}

// ConfirmMFASetup verifies the user's password and first TOTP code, enables MFA,
// revokes other active sessions, generates 8 recovery codes, and returns them
// once in plaintext.
func (s *Service) ConfirmMFASetup(ctx context.Context, userID, currentSessionID int64, currentPassword, code, ip string) ([]string, error) {
	if !s.MFAConfigured() {
		return nil, ErrMFANotConfigured
	}
	if err := s.verifyUserPassword(ctx, userID, currentPassword); err != nil {
		return nil, err
	}
	codes, hashes, err := generateRecoveryCodes(userID, mfaRecoveryCodeCount)
	if err != nil {
		return nil, err
	}

	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			ciphertext []byte
			enabled    bool
		)
		if err := tx.QueryRow(ctx, `
			SELECT secret_ciphertext, enabled
			FROM user_mfa
			WHERE user_id = $1
			FOR UPDATE
		`, userID).Scan(&ciphertext, &enabled); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrMFASetupMissing
			}
			return fmt.Errorf("load pending mfa secret: %w", err)
		}
		if enabled {
			return ErrMFAAlreadyEnabled
		}
		secret, err := decryptMFASecret(s.mfaKey, ciphertext)
		if err != nil {
			return fmt.Errorf("decrypt mfa secret: %w", err)
		}
		step, ok := validateTOTPCode(secret, code, time.Now(), 0)
		if !ok {
			return ErrInvalidMFACode
		}

		if _, err := tx.Exec(ctx, `
			UPDATE user_mfa
			SET enabled = TRUE,
			    last_used_step = $2,
			    confirmed_at = NOW(),
			    updated_at = NOW()
			WHERE user_id = $1
		`, userID, step); err != nil {
			return fmt.Errorf("enable user_mfa: %w", err)
		}
		if err := replaceRecoveryCodesTx(ctx, tx, userID, hashes); err != nil {
			return err
		}
		if currentSessionID > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE sessions
				SET revoked_at = NOW()
				WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL
			`, userID, currentSessionID); err != nil {
				return fmt.Errorf("revoke other sessions on mfa enable: %w", err)
			}
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "auth.mfa_enabled",
			EntityType:  "user",
			EntityID:    &userID,
			IPAddress:   ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

// RegenerateRecoveryCodes replaces all existing recovery codes after verifying
// the user's password and a fresh TOTP code.
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, userID int64, currentPassword, code, ip string) ([]string, error) {
	if !s.MFAConfigured() {
		return nil, ErrMFANotConfigured
	}
	if err := s.verifyUserPassword(ctx, userID, currentPassword); err != nil {
		return nil, err
	}
	codes, hashes, err := generateRecoveryCodes(userID, mfaRecoveryCodeCount)
	if err != nil {
		return nil, err
	}

	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			ciphertext   []byte
			enabled      bool
			lastUsedStep int64
		)
		if err := tx.QueryRow(ctx, `
			SELECT secret_ciphertext, enabled, last_used_step
			FROM user_mfa
			WHERE user_id = $1
			FOR UPDATE
		`, userID).Scan(&ciphertext, &enabled, &lastUsedStep); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrMFANotEnabled
			}
			return fmt.Errorf("load user_mfa for recovery regen: %w", err)
		}
		if !enabled {
			return ErrMFANotEnabled
		}
		secret, err := decryptMFASecret(s.mfaKey, ciphertext)
		if err != nil {
			return fmt.Errorf("decrypt mfa secret: %w", err)
		}
		step, ok := validateTOTPCode(secret, code, time.Now(), lastUsedStep)
		if !ok {
			return ErrInvalidMFACode
		}
		if _, err := tx.Exec(ctx, `UPDATE user_mfa SET last_used_step = $2, updated_at = NOW() WHERE user_id = $1`, userID, step); err != nil {
			return fmt.Errorf("update mfa last_used_step: %w", err)
		}
		if err := replaceRecoveryCodesTx(ctx, tx, userID, hashes); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "auth.mfa_recovery_regenerated",
			EntityType:  "user",
			EntityID:    &userID,
			IPAddress:   ip,
		})
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

// DisableMFA disables TOTP MFA after verifying both current password and a
// valid TOTP or recovery code, revoking other active sessions.
func (s *Service) DisableMFA(ctx context.Context, userID, currentSessionID int64, currentPassword, code, ip string) error {
	if !s.MFAConfigured() {
		return ErrMFANotConfigured
	}
	if err := s.verifyUserPassword(ctx, userID, currentPassword); err != nil {
		return err
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			ciphertext   []byte
			enabled      bool
			lastUsedStep int64
		)
		if err := tx.QueryRow(ctx, `
			SELECT secret_ciphertext, enabled, last_used_step
			FROM user_mfa
			WHERE user_id = $1
			FOR UPDATE
		`, userID).Scan(&ciphertext, &enabled, &lastUsedStep); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrMFANotEnabled
			}
			return fmt.Errorf("load user_mfa for disable: %w", err)
		}
		if !enabled {
			return ErrMFANotEnabled
		}
		secret, err := decryptMFASecret(s.mfaKey, ciphertext)
		if err != nil {
			return fmt.Errorf("decrypt mfa secret: %w", err)
		}
		_, method, err := verifyMFAFactorTx(ctx, tx, userID, secret, lastUsedStep, code)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM user_mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
			return fmt.Errorf("delete mfa recovery codes: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM user_mfa WHERE user_id = $1`, userID); err != nil {
			return fmt.Errorf("delete user_mfa: %w", err)
		}
		if currentSessionID > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE sessions
				SET revoked_at = NOW()
				WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL
			`, userID, currentSessionID); err != nil {
				return fmt.Errorf("revoke other sessions on mfa disable: %w", err)
			}
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "auth.mfa_disabled",
			EntityType:  "user",
			EntityID:    &userID,
			Metadata:    map[string]any{"verified_via": method},
			IPAddress:   ip,
		})
	})
}

// VerifyMFAChallenge validates the second-factor TOTP or recovery code for an
// active challenge cookie, consumes the challenge, creates the DB session, and
// returns the raw session token, Principal, and post-login nextPath.
func (s *Service) VerifyMFAChallenge(ctx context.Context, rawChallengeToken, code, ip, userAgent string) (string, *web.Principal, string, error) {
	if strings.TrimSpace(rawChallengeToken) == "" {
		return "", nil, "", ErrMFAChallengeFailed
	}
	if !s.MFAConfigured() {
		return "", nil, "", ErrMFANotConfigured
	}
	challengeHash := hashToken(rawChallengeToken)

	var (
		challengeID int64
		userID      int64
		email       string
		fullName    string
		category    string
		status      string
		mustChange  bool
		nextPath    string
		roles       []string
		sessionID   int64
		rawSession  string
		csrfToken   string
		invalidCode bool
	)

	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			expiresAt  time.Time
			consumedAt *time.Time
		)
		if err := tx.QueryRow(ctx, `
			SELECT id, user_id, next_path, expires_at, consumed_at
			FROM mfa_challenges
			WHERE token_hash = $1
			FOR UPDATE
		`, challengeHash).Scan(&challengeID, &userID, &nextPath, &expiresAt, &consumedAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrMFAChallengeFailed
			}
			return fmt.Errorf("lock mfa challenge: %w", err)
		}
		if consumedAt != nil || !expiresAt.After(time.Now()) {
			return ErrMFAChallengeFailed
		}

		if err := tx.QueryRow(ctx, `
			SELECT email, full_name, category, status, must_change_password
			FROM users
			WHERE id = $1
			FOR SHARE
		`, userID).Scan(&email, &fullName, &category, &status, &mustChange); err != nil {
			return fmt.Errorf("load mfa challenge user: %w", err)
		}
		if status != "active" {
			return ErrMFAChallengeFailed
		}

		var (
			ciphertext   []byte
			enabled      bool
			lastUsedStep int64
		)
		if err := tx.QueryRow(ctx, `
			SELECT secret_ciphertext, enabled, last_used_step
			FROM user_mfa
			WHERE user_id = $1
			FOR UPDATE
		`, userID).Scan(&ciphertext, &enabled, &lastUsedStep); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrMFAChallengeFailed
			}
			return fmt.Errorf("lock user_mfa for login: %w", err)
		}
		if !enabled {
			return ErrMFAChallengeFailed
		}

		secret, err := decryptMFASecret(s.mfaKey, ciphertext)
		if err != nil {
			return fmt.Errorf("decrypt mfa secret: %w", err)
		}
		step, method, err := verifyMFAFactorTx(ctx, tx, userID, secret, lastUsedStep, code)
		if err != nil {
			if errors.Is(err, ErrInvalidMFACode) {
				invalidCode = true
			}
			return err
		}
		if method == "totp" {
			if _, err := tx.Exec(ctx, `
				UPDATE user_mfa
				SET last_used_step = $2, updated_at = NOW()
				WHERE user_id = $1
			`, userID, step); err != nil {
				return fmt.Errorf("record totp step: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE mfa_challenges SET consumed_at = NOW() WHERE id = $1`, challengeID); err != nil {
			return fmt.Errorf("consume mfa challenge: %w", err)
		}

		var roleErr error
		roles, roleErr = loadUserRolesTx(ctx, tx, userID)
		if roleErr != nil {
			return roleErr
		}
		var tokHash string
		var genErr error
		rawSession, tokHash, genErr = generateSessionToken()
		if genErr != nil {
			return genErr
		}
		csrfToken = deriveCSRFToken(rawSession)
		expiresSession := time.Now().Add(s.sessionTTL)
		if err := tx.QueryRow(ctx, `
			INSERT INTO sessions (user_id, token_hash, ip_address, user_agent, expires_at)
			VALUES ($1, $2, $3, $4, $5)
			RETURNING id
		`, userID, tokHash, ip, truncateString(userAgent, 512), expiresSession).Scan(&sessionID); err != nil {
			return fmt.Errorf("create session after mfa: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "auth.login",
			EntityType:  "session",
			EntityID:    &sessionID,
			Metadata:    map[string]any{"mfa_method": method},
			IPAddress:   ip,
		})
	})
	if err != nil {
		if invalidCode && userID > 0 {
			_ = audit.Write(ctx, s.pool, audit.Entry{
				ActorUserID: &userID,
				Action:      "auth.mfa_failed",
				EntityType:  "user",
				EntityID:    &userID,
				IPAddress:   ip,
			})
		}
		return "", nil, "", err
	}

	return rawSession, &web.Principal{
		UserID:             userID,
		Email:              email,
		FullName:           fullName,
		Category:           category,
		Status:             status,
		MustChangePassword: mustChange,
		Roles:              roles,
		SessionID:          sessionID,
		CSRFToken:          csrfToken,
	}, nextPath, nil
}

// PeekMFAChallenge checks whether rawChallengeToken refers to an active,
// unconsumed challenge and returns the user ID (for per-user rate limiting)
// without consuming it.
func (s *Service) PeekMFAChallenge(ctx context.Context, rawChallengeToken string) (int64, bool) {
	if strings.TrimSpace(rawChallengeToken) == "" {
		return 0, false
	}
	var userID int64
	err := s.pool.QueryRow(ctx, `
		SELECT mc.user_id
		FROM mfa_challenges mc
		JOIN users u ON u.id = mc.user_id
		WHERE mc.token_hash = $1
		  AND mc.consumed_at IS NULL
		  AND mc.expires_at > NOW()
		  AND u.status = 'active'
	`, hashToken(rawChallengeToken)).Scan(&userID)
	if err != nil {
		return 0, false
	}
	return userID, true
}

func (s *Service) verifyUserPassword(ctx context.Context, userID int64, password string) error {
	var storedHash string
	if err := s.pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1 AND status = 'active'`, userID).Scan(&storedHash); err != nil {
		return ErrInvalidCredentials
	}
	ok, err := VerifyPassword(ctx, password, storedHash)
	if err != nil {
		return fmt.Errorf("verify password: %w", err)
	}
	if !ok {
		return ErrInvalidCredentials
	}
	return nil
}

func verifyMFAFactorTx(ctx context.Context, tx pgx.Tx, userID int64, secret string, lastUsedStep int64, rawCode string) (int64, string, error) {
	if step, ok := validateTOTPCode(secret, rawCode, time.Now(), lastUsedStep); ok {
		return step, "totp", nil
	}
	norm := normalizeRecoveryCode(rawCode)
	if len(norm) != 8 {
		return 0, "", ErrInvalidMFACode
	}
	wantHash := hashRecoveryCode(userID, norm)
	var codeID int64
	err := tx.QueryRow(ctx, `
		SELECT id
		FROM user_mfa_recovery_codes
		WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL
		FOR UPDATE
	`, userID, wantHash).Scan(&codeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", ErrInvalidMFACode
	}
	if err != nil {
		return 0, "", fmt.Errorf("check recovery code: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE user_mfa_recovery_codes SET used_at = NOW() WHERE id = $1`, codeID); err != nil {
		return 0, "", fmt.Errorf("consume recovery code: %w", err)
	}
	return 0, "recovery_code", nil
}

func validateTOTPCode(secret, rawCode string, now time.Time, lastUsedStep int64) (int64, bool) {
	clean := strings.TrimSpace(strings.ReplaceAll(rawCode, " ", ""))
	if len(clean) != 6 {
		return 0, false
	}
	for _, r := range clean {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	// Check exact allowed offsets (-1, 0, +1) so we know the exact step that
	// matched and prevent replaying the same code within the 30s window.
	currentStep := now.Unix() / totpPeriodSeconds
	for _, offset := range []int64{0, -1, 1} {
		step := currentStep + offset
		if step <= lastUsedStep {
			continue
		}
		candidateTime := time.Unix(step*totpPeriodSeconds, 0).UTC()
		valid, err := totp.ValidateCustom(clean, secret, candidateTime, totp.ValidateOpts{
			Period:    totpPeriodSeconds,
			Skew:      0,
			Digits:    otp.DigitsSix,
			Algorithm: otp.AlgorithmSHA1,
		})
		if err == nil && valid {
			return step, true
		}
	}
	return 0, false
}

func encryptMFASecret(key []byte, secret string) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, []byte(secret), nil), nil
}

func decryptMFASecret(key, data []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonceSize := gcm.NonceSize()
	if len(data) <= nonceSize {
		return "", errors.New("malformed mfa secret ciphertext")
	}
	plain, err := gcm.Open(nil, data[:nonceSize], data[nonceSize:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func generateRecoveryCodes(userID int64, count int) (plaintext []string, hashes []string, err error) {
	plaintext = make([]string, 0, count)
	hashes = make([]string, 0, count)
	buf := make([]byte, 8)
	for i := 0; i < count; i++ {
		if _, err := rand.Read(buf); err != nil {
			return nil, nil, fmt.Errorf("generate recovery code: %w", err)
		}
		var raw [8]byte
		for j := 0; j < 8; j++ {
			raw[j] = mfaRecoveryAlphabet[int(buf[j])%len(mfaRecoveryAlphabet)]
		}
		norm := string(raw[:])
		display := norm[:4] + "-" + norm[4:]
		plaintext = append(plaintext, display)
		hashes = append(hashes, hashRecoveryCode(userID, norm))
	}
	return plaintext, hashes, nil
}

func normalizeRecoveryCode(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	return s
}

func hashRecoveryCode(userID int64, normalized string) string {
	sum := sha256.Sum256([]byte("inpartner-mfa-recovery-v1:" + strconv.FormatInt(userID, 10) + ":" + normalized))
	return hex.EncodeToString(sum[:])
}

func replaceRecoveryCodesTx(ctx context.Context, tx pgx.Tx, userID int64, hashes []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM user_mfa_recovery_codes WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("clear old recovery codes: %w", err)
	}
	for _, h := range hashes {
		if _, err := tx.Exec(ctx, `
			INSERT INTO user_mfa_recovery_codes (user_id, code_hash)
			VALUES ($1, $2)
		`, userID, h); err != nil {
			return fmt.Errorf("insert recovery code: %w", err)
		}
	}
	return nil
}

func loadUserRolesTx(ctx context.Context, tx pgx.Tx, userID int64) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT r.code
		FROM user_roles ur
		JOIN roles r ON r.id = ur.role_id
		WHERE ur.user_id = $1
		ORDER BY r.id ASC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("query user roles in tx: %w", err)
	}
	defer rows.Close()
	var roles []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, fmt.Errorf("scan user role in tx: %w", err)
		}
		roles = append(roles, code)
	}
	return roles, rows.Err()
}
