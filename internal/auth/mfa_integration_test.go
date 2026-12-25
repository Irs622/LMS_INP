package auth

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pquerna/otp/totp"
)

var mfaCSRFInputRe = regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)

type mfaTestEnv struct {
	pool    *pgxpool.Pool
	svc     *Service
	handler *Handler
	server  *httptest.Server
	prefix  string
}

func setupMFATestEnv(t *testing.T, withMFAKey bool) *mfaTestEnv {
	t.Helper()
	dbURL := testdb.URL(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}

	svc := NewService(pool, 24*time.Hour, 2*time.Hour)
	if withMFAKey {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			t.Fatalf("rand mfa key: %v", err)
		}
		svc.SetMFAKey(key)
	}

	rateLimiter := web.NewLoginRateLimiter(5, 5*time.Minute)
	handler := NewHandler(svc, rateLimiter, "inpartner_session", 24*time.Hour, false)

	router := web.NewRouter(web.Dependencies{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		IsProduction:      false,
		SessionCookieName: "inpartner_session",
		DB:                pool,
		SessionResolver:   svc,
		TrustedProxies:    []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		RegisterRoutes: func(r chi.Router) {
			handler.RegisterRoutes(r)
		},
	})
	srv := httptest.NewServer(router)
	prefix := fmt.Sprintf("mfatest_%d_", time.Now().UnixNano())

	env := &mfaTestEnv{
		pool:    pool,
		svc:     svc,
		handler: handler,
		server:  srv,
		prefix:  prefix,
	}

	t.Cleanup(func() {
		srv.Close()
		cleanupCtx, cCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cCancel()
		pattern := prefix + "%"
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM mfa_challenges WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, pattern)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM user_mfa_recovery_codes WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, pattern)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM user_mfa WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, pattern)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM sessions WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, pattern)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM user_roles WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, pattern)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM users WHERE email LIKE $1`, pattern)
		pool.Close()
	})

	return env
}

func (e *mfaTestEnv) createUser(t *testing.T, suffix, password string) (int64, string) {
	t.Helper()
	ctx := context.Background()
	hash, err := HashPassword(ctx, password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	email := e.prefix + suffix + "@test.inpartner.local"
	var userID int64
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status, organization_name, must_change_password)
		VALUES ($1, $2, $3, 'external', 'active', 'MFA Test Org', FALSE)
		RETURNING id
	`, email, hash, "MFA User "+suffix).Scan(&userID); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1, id FROM roles WHERE code = 'learner'
	`, userID); err != nil {
		t.Fatalf("assign learner role: %v", err)
	}
	return userID, email
}

func newMFAClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	return &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func extractCSRF(t *testing.T, body string) string {
	t.Helper()
	m := mfaCSRFInputRe.FindStringSubmatch(body)
	if len(m) < 2 {
		t.Fatalf("missing csrf_token in HTML body (len=%d)", len(body))
	}
	return m[1]
}

func doGET(t *testing.T, client *http.Client, targetURL string) (*http.Response, string) {
	t.Helper()
	resp, err := client.Get(targetURL)
	if err != nil {
		t.Fatalf("GET %s: %v", targetURL, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read GET %s body: %v", targetURL, err)
	}
	return resp, string(raw)
}

func doPOST(t *testing.T, client *http.Client, targetURL string, form url.Values) (*http.Response, string) {
	t.Helper()
	resp, err := client.PostForm(targetURL, form)
	if err != nil {
		t.Fatalf("POST %s: %v", targetURL, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read POST %s body: %v", targetURL, err)
	}
	return resp, string(raw)
}

func TestMFALoginChallengeTOTPAndReplayIntegration(t *testing.T) {
	env := setupMFATestEnv(t, true)
	ctx := context.Background()
	password := "StrongPass#2026"
	userID, email := env.createUser(t, "totp", password)

	// User starts with 2 sessions; enabling MFA on session 1 must revoke session 2.
	sess1, p1, err := env.svc.Authenticate(ctx, email, password, "127.0.0.1", "test-agent-1")
	if err != nil {
		t.Fatalf("initial auth 1: %v", err)
	}
	sess2, _, err := env.svc.Authenticate(ctx, email, password, "127.0.0.1", "test-agent-2")
	if err != nil {
		t.Fatalf("initial auth 2: %v", err)
	}

	setup, err := env.svc.BeginMFASetup(ctx, userID, email)
	if err != nil {
		t.Fatalf("BeginMFASetup: %v", err)
	}
	if setup.Secret == "" || !strings.HasPrefix(setup.QRDataURI, "data:image/png;base64,") {
		t.Fatalf("unexpected setup payload: secret=%q qr_len=%d", setup.Secret, len(setup.QRDataURI))
	}

	t0 := time.Now()
	code0, err := totp.GenerateCode(setup.Secret, t0)
	if err != nil {
		t.Fatalf("totp.GenerateCode: %v", err)
	}
	recoveryCodes, err := env.svc.ConfirmMFASetup(ctx, userID, p1.SessionID, password, code0, "127.0.0.1")
	if err != nil {
		t.Fatalf("ConfirmMFASetup: %v", err)
	}
	if len(recoveryCodes) != mfaRecoveryCodeCount {
		t.Fatalf("recovery code count = %d, want %d", len(recoveryCodes), mfaRecoveryCodeCount)
	}

	// Session 1 stays valid; session 2 must be revoked.
	if resolved1, err := env.svc.ResolveSession(ctx, sess1); err != nil || resolved1 == nil {
		t.Fatalf("expected current session to stay valid, got (%v, %v)", resolved1, err)
	}
	if resolved2, err := env.svc.ResolveSession(ctx, sess2); err != nil || resolved2 != nil {
		t.Fatalf("expected other session to be revoked on MFA enable, got (%v, %v)", resolved2, err)
	}

	// Programmatic non-interactive Authenticate refuses bypass when MFA is active.
	if _, _, err := env.svc.Authenticate(ctx, email, password, "127.0.0.1", "test-agent"); err != ErrMFARequired {
		t.Fatalf("Authenticate with active MFA err = %v, want ErrMFARequired", err)
	}

	// Full HTTP login flow: password -> /login/mfa -> TOTP replay rejection -> next-step success -> /dashboard.
	client := newMFAClient(t)
	_, loginHTML := doGET(t, client, env.server.URL+"/login")
	loginCSRF := extractCSRF(t, loginHTML)

	loginResp, _ := doPOST(t, client, env.server.URL+"/login", url.Values{
		"csrf_token": {loginCSRF},
		"email":      {email},
		"password":   {password},
	})
	if loginResp.StatusCode != http.StatusSeeOther || loginResp.Header.Get("Location") != "/login/mfa" {
		t.Fatalf("POST /login = (%d, %q), want (303, /login/mfa)", loginResp.StatusCode, loginResp.Header.Get("Location"))
	}

	// Must NOT have full session before completing /login/mfa.
	dashBeforeResp, _ := doGET(t, client, env.server.URL+"/dashboard")
	if dashBeforeResp.StatusCode != http.StatusSeeOther || dashBeforeResp.Header.Get("Location") != "/login" {
		t.Fatalf("/dashboard before MFA completed must redirect to /login, got (%d, %q)", dashBeforeResp.StatusCode, dashBeforeResp.Header.Get("Location"))
	}

	mfaGetResp, mfaHTML := doGET(t, client, env.server.URL+"/login/mfa")
	if mfaGetResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login/mfa status = %d, want 200", mfaGetResp.StatusCode)
	}
	mfaCSRF := extractCSRF(t, mfaHTML)

	// Replaying code0 from setup step must be rejected with 401.
	replayResp, replayBody := doPOST(t, client, env.server.URL+"/login/mfa", url.Values{
		"csrf_token": {mfaCSRF},
		"code":       {code0},
	})
	if replayResp.StatusCode != http.StatusUnauthorized || !strings.Contains(replayBody, "tidak valid") {
		t.Fatalf("replayed TOTP got (%d), want 401 invalid", replayResp.StatusCode)
	}

	// Next step (+30s) succeeds and establishes authenticated session on /dashboard.
	codeNext, err := totp.GenerateCode(setup.Secret, t0.Add(30*time.Second))
	if err != nil {
		t.Fatalf("totp next step: %v", err)
	}
	mfaOKResp, _ := doPOST(t, client, env.server.URL+"/login/mfa", url.Values{
		"csrf_token": {mfaCSRF},
		"code":       {codeNext},
	})
	if mfaOKResp.StatusCode != http.StatusSeeOther || mfaOKResp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("valid POST /login/mfa = (%d, %q), want (303, /dashboard)", mfaOKResp.StatusCode, mfaOKResp.Header.Get("Location"))
	}

	dashAfterResp, _ := doGET(t, client, env.server.URL+"/dashboard")
	if dashAfterResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /dashboard after MFA = %d, want 200", dashAfterResp.StatusCode)
	}

	// Verify audit chain stays completely intact.
	report, err := audit.VerifyChain(ctx, env.pool)
	if err != nil {
		t.Fatalf("audit.VerifyChain: %v", err)
	}
	if report.BrokenID != 0 || report.Legacy != 0 {
		t.Fatalf("audit chain broken after MFA flow: %+v", report)
	}
}

func TestMFARecoveryRegenerateRateLimitAndDisableIntegration(t *testing.T) {
	env := setupMFATestEnv(t, true)
	ctx := context.Background()
	password := "RecoveryPass#2026"
	userID, email := env.createUser(t, "recovery", password)

	setup, err := env.svc.BeginMFASetup(ctx, userID, email)
	if err != nil {
		t.Fatalf("BeginMFASetup: %v", err)
	}
	t0 := time.Now()
	code0, err := totp.GenerateCode(setup.Secret, t0)
	if err != nil {
		t.Fatalf("totp code0: %v", err)
	}
	recoveryCodes, err := env.svc.ConfirmMFASetup(ctx, userID, 0, password, code0, "127.0.0.1")
	if err != nil {
		t.Fatalf("ConfirmMFASetup: %v", err)
	}

	// Log in with recovery code[0] (single-use).
	outcome1, err := env.svc.AuthenticateStep(ctx, email, password, "127.0.0.1", "ua", "/profile/mfa")
	if err != nil || outcome1.MFAChallengeToken == "" {
		t.Fatalf("AuthenticateStep: outcome=%+v err=%v", outcome1, err)
	}
	sessTok, principal, nextPath, err := env.svc.VerifyMFAChallenge(ctx, outcome1.MFAChallengeToken, strings.ToLower(recoveryCodes[0]), "127.0.0.1", "ua")
	if err != nil || sessTok == "" || principal == nil || nextPath != "/profile/mfa" {
		t.Fatalf("VerifyMFAChallenge recovery code failed: tok=%q p=%v next=%q err=%v", sessTok, principal, nextPath, err)
	}

	// Reusing recoveryCodes[0] on a new challenge must fail.
	outcome2, err := env.svc.AuthenticateStep(ctx, email, password, "127.0.0.1", "ua", "")
	if err != nil {
		t.Fatalf("AuthenticateStep 2: %v", err)
	}
	if _, _, _, err := env.svc.VerifyMFAChallenge(ctx, outcome2.MFAChallengeToken, recoveryCodes[0], "127.0.0.1", "ua"); err != ErrInvalidMFACode {
		t.Fatalf("reused recovery code err = %v, want ErrInvalidMFACode", err)
	}

	// Consuming recoveryCodes[0] leaves 7 unused codes.
	st, err := env.svc.GetMFAStatus(ctx, userID)
	if err != nil || !st.Enabled || st.RemainingRecoveryCodes != mfaRecoveryCodeCount-1 {
		t.Fatalf("MFAStatus after 1 recovery = %+v, err=%v", st, err)
	}

	// Rate limit HTTP /login/mfa after 5 bad guesses using an active cookie challenge.
	client := newMFAClient(t)
	_, loginHTML := doGET(t, client, env.server.URL+"/login")
	loginResp, _ := doPOST(t, client, env.server.URL+"/login", url.Values{
		"csrf_token": {extractCSRF(t, loginHTML)},
		"email":      {email},
		"password":   {password},
	})
	if loginResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login for rate-limit test = %d", loginResp.StatusCode)
	}
	_, mfaHTML := doGET(t, client, env.server.URL+"/login/mfa")
	mfaCSRF := extractCSRF(t, mfaHTML)
	for i := 0; i < 5; i++ {
		r, _ := doPOST(t, client, env.server.URL+"/login/mfa", url.Values{
			"csrf_token": {mfaCSRF},
			"code":       {"000000"},
		})
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d got status %d, want 401", i+1, r.StatusCode)
		}
	}
	r429, _ := doPOST(t, client, env.server.URL+"/login/mfa", url.Values{
		"csrf_token": {mfaCSRF},
		"code":       {"000000"},
	})
	if r429.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("6th attempt got status %d, want 429", r429.StatusCode)
	}

	// Regenerate recovery codes using next TOTP step (+30s).
	codeNext, err := totp.GenerateCode(setup.Secret, t0.Add(30*time.Second))
	if err != nil {
		t.Fatalf("totp codeNext: %v", err)
	}
	newCodes, err := env.svc.RegenerateRecoveryCodes(ctx, userID, password, codeNext, "127.0.0.1")
	if err != nil {
		t.Fatalf("RegenerateRecoveryCodes: %v", err)
	}
	if len(newCodes) != mfaRecoveryCodeCount {
		t.Fatalf("regen recovery code count = %d, want %d", len(newCodes), mfaRecoveryCodeCount)
	}

	// Disable MFA using one of the newly generated recovery codes.
	if err := env.svc.DisableMFA(ctx, userID, principal.SessionID, password, newCodes[0], "127.0.0.1"); err != nil {
		t.Fatalf("DisableMFA with new recovery code: %v", err)
	}
	stAfter, err := env.svc.GetMFAStatus(ctx, userID)
	if err != nil || stAfter.Enabled {
		t.Fatalf("expected MFA disabled after DisableMFA, got %+v (err=%v)", stAfter, err)
	}

	// Password-only login works again once MFA is disabled.
	outcomeAfter, err := env.svc.AuthenticateStep(ctx, email, password, "127.0.0.1", "ua", "")
	if err != nil || outcomeAfter.SessionToken == "" || outcomeAfter.MFAChallengeToken != "" {
		t.Fatalf("login after DisableMFA failed: %+v err=%v", outcomeAfter, err)
	}

	report, err := audit.VerifyChain(ctx, env.pool)
	if err != nil || report.BrokenID != 0 || report.Legacy != 0 {
		t.Fatalf("audit chain verification failed: %+v (err=%v)", report, err)
	}
}

func TestMFASettingsHTTPEnrollmentFlowIntegration(t *testing.T) {
	env := setupMFATestEnv(t, true)
	password := "SettingsFlow#2026"
	_, email := env.createUser(t, "httpflow", password)

	client := newMFAClient(t)
	_, loginHTML := doGET(t, client, env.server.URL+"/login")
	loginResp, _ := doPOST(t, client, env.server.URL+"/login", url.Values{
		"csrf_token": {extractCSRF(t, loginHTML)},
		"email":      {email},
		"password":   {password},
	})
	if loginResp.StatusCode != http.StatusSeeOther || loginResp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("initial HTTP login = (%d, %q), want (303, /dashboard)", loginResp.StatusCode, loginResp.Header.Get("Location"))
	}

	settingsResp, settingsHTML := doGET(t, client, env.server.URL+"/profile/mfa")
	if settingsResp.StatusCode != http.StatusOK || !strings.Contains(settingsHTML, `action="/profile/mfa/setup"`) {
		t.Fatalf("GET /profile/mfa unexpected status=%d", settingsResp.StatusCode)
	}
	setupCSRF := extractCSRF(t, settingsHTML)

	setupResp, setupHTML := doPOST(t, client, env.server.URL+"/profile/mfa/setup", url.Values{
		"csrf_token": {setupCSRF},
	})
	if setupResp.StatusCode != http.StatusOK || !strings.Contains(setupHTML, "data:image/png;base64,") {
		t.Fatalf("POST /profile/mfa/setup failed: status=%d", setupResp.StatusCode)
	}

	secretRe := regexp.MustCompile(`class="[^"]*select-all[^"]*">\s*([A-Z2-7]{16,64})\s*</p>`)
	m := secretRe.FindStringSubmatch(setupHTML)
	if len(m) < 2 {
		t.Fatalf("could not extract Base32 MFA secret from setup HTML")
	}
	code, err := totp.GenerateCode(m[1], time.Now())
	if err != nil {
		t.Fatalf("totp.GenerateCode: %v", err)
	}

	confirmResp, confirmHTML := doPOST(t, client, env.server.URL+"/profile/mfa/confirm", url.Values{
		"csrf_token":       {extractCSRF(t, setupHTML)},
		"current_password": {password},
		"code":             {code},
	})
	if confirmResp.StatusCode != http.StatusOK || !strings.Contains(confirmHTML, "MFA Aktif") || !strings.Contains(confirmHTML, "Kode Pemulihan Sekali Pakai") {
		t.Fatalf("POST /profile/mfa/confirm unexpected status=%d", confirmResp.StatusCode)
	}
}

// fromIP makes every request of a test client arrive from one visitor address.
type fromIP string

func (ip fromIP) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Real-IP", string(ip))
	return http.DefaultTransport.RoundTrip(r)
}

// Changing IP must not buy extra guesses: wrong codes are also counted per
// account, and the right code is refused once that quota is used up.
func TestMFAWrongCodesCappedPerAccountAcrossIPsIntegration(t *testing.T) {
	env := setupMFATestEnv(t, true)
	ctx := context.Background()
	password := "AccountCap#2026"

	enroll := func(suffix string) (string, string) {
		userID, email := env.createUser(t, suffix, password)
		setup, err := env.svc.BeginMFASetup(ctx, userID, email)
		if err != nil {
			t.Fatalf("BeginMFASetup: %v", err)
		}
		// Enroll with the previous step so the current code is still unused.
		code, err := totp.GenerateCode(setup.Secret, time.Now().Add(-30*time.Second))
		if err != nil {
			t.Fatalf("totp code: %v", err)
		}
		if _, err := env.svc.ConfirmMFASetup(ctx, userID, 0, password, code, "127.0.0.1"); err != nil {
			t.Fatalf("ConfirmMFASetup: %v", err)
		}
		return email, setup.Secret
	}
	try := func(ip, email, code string) int {
		client := newMFAClient(t)
		client.Transport = fromIP(ip)
		_, loginHTML := doGET(t, client, env.server.URL+"/login")
		doPOST(t, client, env.server.URL+"/login", url.Values{
			"csrf_token": {extractCSRF(t, loginHTML)}, "email": {email}, "password": {password},
		})
		_, mfaHTML := doGET(t, client, env.server.URL+"/login/mfa")
		resp, _ := doPOST(t, client, env.server.URL+"/login/mfa", url.Values{
			"csrf_token": {extractCSRF(t, mfaHTML)}, "code": {code},
		})
		return resp.StatusCode
	}
	current := func(secret string) string {
		code, err := totp.GenerateCode(secret, time.Now())
		if err != nil {
			t.Fatalf("totp code: %v", err)
		}
		return code
	}

	email, secret := enroll("cap")
	otherEmail, otherSecret := enroll("cap_other")
	for i := range mfaAccountAttempts {
		if got := try(fmt.Sprintf("203.0.113.%d", i+1), email, "bukan-kode"); got != http.StatusUnauthorized {
			t.Fatalf("wrong code %d = %d, want 401", i+1, got)
		}
	}
	if got := try("198.51.100.7", email, current(secret)); got != http.StatusTooManyRequests {
		t.Fatalf("right code after the account quota = %d, want 429", got)
	}
	if got := try("198.51.100.7", otherEmail, current(otherSecret)); got != http.StatusSeeOther {
		t.Fatalf("another account from the same IP = %d, want 303", got)
	}
}

// A login waiting for its MFA code must not outlive the password it used.
func TestMFAChallengeEndsWithPasswordChangeIntegration(t *testing.T) {
	env := setupMFATestEnv(t, true)
	ctx := context.Background()
	oldPassword, newPassword := "SandiLama#2026", "SandiBaru#2026"
	userID, email := env.createUser(t, "pwchange", oldPassword)
	setup, err := env.svc.BeginMFASetup(ctx, userID, email)
	if err != nil {
		t.Fatalf("BeginMFASetup: %v", err)
	}
	code, err := totp.GenerateCode(setup.Secret, time.Now().Add(-30*time.Second))
	if err != nil {
		t.Fatalf("totp code: %v", err)
	}
	if _, err := env.svc.ConfirmMFASetup(ctx, userID, 0, oldPassword, code, "127.0.0.1"); err != nil {
		t.Fatalf("ConfirmMFASetup: %v", err)
	}
	pending, err := env.svc.AuthenticateStep(ctx, email, oldPassword, "127.0.0.1", "ua", "")
	if err != nil || pending.MFAChallengeToken == "" {
		t.Fatalf("AuthenticateStep: %+v err=%v", pending, err)
	}
	if _, err := env.svc.changePassword(ctx, userID, 0, oldPassword, newPassword, "127.0.0.1", "ua", true); err != nil {
		t.Fatalf("change password: %v", err)
	}
	code, err = totp.GenerateCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatalf("totp code: %v", err)
	}
	if _, _, _, err := env.svc.VerifyMFAChallenge(ctx, pending.MFAChallengeToken, code, "127.0.0.1", "ua"); err != ErrMFAChallengeFailed {
		t.Fatalf("old login after password change: err = %v, want ErrMFAChallengeFailed", err)
	}
}
