package phase3test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/registration"
	"inpartner-lms/internal/role"
	"inpartner-lms/internal/testdb"
	"inpartner-lms/internal/user"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type testEnv struct {
	pool    *pgxpool.Pool
	server  *httptest.Server
	roleSvc *role.Service
	authSvc *auth.Service
	regSvc  *registration.Service
	userSvc *user.Service
	prefix  string
}

var csrfInputRe = regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)

func setupTestEnv(t *testing.T) *testEnv {
	t.Helper()

	// Integration tests only run against an explicit TEST_DATABASE_URL
	// whose database name ends in _test; testdb.URL skips otherwise and
	// never falls back to DATABASE_URL or .env.
	dbURL := testdb.URL(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect database: %v", err)
	}

	roleSvc := role.NewService(pool)
	authSvc := auth.NewService(pool, 24*time.Hour)
	regSvc := registration.NewService(pool)
	userSvc := user.NewService(pool, roleSvc)
	rateLimiter := web.NewLoginRateLimiter(5, 5*time.Minute)

	roleHandler := role.NewHandler(roleSvc)
	authHandler := auth.NewHandler(authSvc, rateLimiter, "inpartner_session", 24*time.Hour, false)
	regHandler := registration.NewHandler(regSvc, web.NewRateLimiter(10, time.Hour))
	userHandler := user.NewHandler(userSvc, roleSvc)

	router := web.NewRouter(web.Dependencies{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		IsProduction:      false,
		SessionCookieName: "inpartner_session",
		DB:                pool,
		SessionResolver:   authSvc,
		RegisterRoutes: func(r chi.Router) {
			authHandler.RegisterRoutes(r)
			regHandler.RegisterRoutes(r)
			userHandler.RegisterRoutes(r)
			roleHandler.RegisterRoutes(r)
		},
	})

	srv := httptest.NewServer(router)
	prefix := fmt.Sprintf("p3test_%d_", time.Now().UnixNano())

	env := &testEnv{
		pool:    pool,
		server:  srv,
		roleSvc: roleSvc,
		authSvc: authSvc,
		regSvc:  regSvc,
		userSvc: userSvc,
		prefix:  prefix,
	}

	t.Cleanup(func() {
		srv.Close()
		cleanupCtx, cCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cCancel()
		pattern := prefix + "%"
		// Clean test-created rows in strict FK reverse order without touching seeded admin/roles/settings.
		// audit_logs is append-only (migration 00010): rows stay; actor nullifies via FK on user delete.
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM sessions WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, pattern)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM registration_requests WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, pattern)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM user_roles WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, pattern)
		_, _ = pool.Exec(cleanupCtx, `DELETE FROM users WHERE email LIKE $1`, pattern)
		pool.Close()
	})

	return env
}

func newHTTPClient(t *testing.T) *http.Client {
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

func (e *testEnv) createDirectUser(t *testing.T, suffix, category, status string, mustChange bool, password string, roles ...string) int64 {
	t.Helper()
	ctx := context.Background()
	hash, err := auth.HashPassword(ctx, password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	email := e.prefix + suffix + "@test.inpartner.local"
	var userID int64
	err = e.pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status, organization_name, must_change_password)
		VALUES ($1, $2, $3, $4, $5, 'Test Org', $6)
		RETURNING id
	`, email, hash, "User "+suffix, category, status, mustChange).Scan(&userID)
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}

	if len(roles) > 0 {
		_, err = e.pool.Exec(ctx, `
			INSERT INTO user_roles (user_id, role_id)
			SELECT $1, id FROM roles WHERE code = ANY($2)
		`, userID, roles)
		if err != nil {
			t.Fatalf("assign roles to test user: %v", err)
		}
	}
	return userID
}

func fetchCSRFToken(t *testing.T, client *http.Client, targetURL string) (string, int, string) {
	t.Helper()
	resp, err := client.Get(targetURL)
	if err != nil {
		t.Fatalf("GET %s: %v", targetURL, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	body := string(b)
	m := csrfInputRe.FindStringSubmatch(body)
	token := ""
	if len(m) == 2 {
		token = m[1]
	}
	return token, resp.StatusCode, body
}

func postForm(t *testing.T, client *http.Client, targetURL string, vals url.Values) (int, string, string) {
	t.Helper()
	resp, err := client.PostForm(targetURL, vals)
	if err != nil {
		t.Fatalf("POST %s: %v", targetURL, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

func loginClient(t *testing.T, env *testEnv, email, password string) (*http.Client, int, string) {
	t.Helper()
	client := newHTTPClient(t)
	csrf, status, _ := fetchCSRFToken(t, client, env.server.URL+"/login")
	if status != http.StatusOK || csrf == "" {
		t.Fatalf("expected login page 200 with csrf token, got %d (csrf=%q)", status, csrf)
	}
	code, loc, body := postForm(t, client, env.server.URL+"/login", url.Values{
		"csrf_token": {csrf},
		"email":      {email},
		"password":   {password},
	})
	return client, code, loc + "|" + body
}

func TestPhase3_AuthenticationLifecycle(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	activeEmail := env.prefix + "active@test.inpartner.local"
	env.createDirectUser(t, "active", "internal", "active", false, "Pass12345!", web.RoleLearner)
	env.createDirectUser(t, "inactive", "external", "inactive", false, "Pass12345!", web.RoleLearner)
	env.createDirectUser(t, "suspended", "internal", "suspended", false, "Pass12345!", web.RoleLearner)

	// 1. Invalid login
	_, code, _ := loginClient(t, env, activeEmail, "WrongPassword!")
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad password, got %d", code)
	}

	// 2. Inactive account blocked
	_, code, _ = loginClient(t, env, env.prefix+"inactive@test.inpartner.local", "Pass12345!")
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 for inactive account, got %d", code)
	}

	// 3. Suspended account blocked
	_, code, _ = loginClient(t, env, env.prefix+"suspended@test.inpartner.local", "Pass12345!")
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 for suspended account, got %d", code)
	}

	// 4. Valid login -> cookie flags + /dashboard access
	client, code, meta := loginClient(t, env, activeEmail, "Pass12345!")
	if code != http.StatusSeeOther || !strings.HasPrefix(meta, "/dashboard|") {
		t.Fatalf("expected 303 -> /dashboard, got %d (%s)", code, meta)
	}
	u, _ := url.Parse(env.server.URL)
	var hasSessionCookie bool
	for _, c := range client.Jar.Cookies(u) {
		if c.Name == "inpartner_session" && c.Value != "" {
			hasSessionCookie = true
		}
	}
	if !hasSessionCookie {
		t.Fatal("expected inpartner_session cookie to be set")
	}

	csrf, dashCode, dashBody := fetchCSRFToken(t, client, env.server.URL+"/dashboard")
	if dashCode != http.StatusOK || !strings.Contains(dashBody, "User active") {
		t.Fatalf("expected /dashboard 200 with user name, got %d", dashCode)
	}

	// 5. CSRF missing/invalid token rejected with 403
	badCSRFCode, _, _ := postForm(t, client, env.server.URL+"/logout", url.Values{"csrf_token": {"tampered"}})
	if badCSRFCode != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid CSRF token, got %d", badCSRFCode)
	}

	// 6. Logout revokes session & blocks reuse
	oldCookies := client.Jar.Cookies(u)
	logoutCode, loc, _ := postForm(t, client, env.server.URL+"/logout", url.Values{"csrf_token": {csrf}})
	if logoutCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/login") {
		t.Fatalf("expected logout 303 -> /login, got %d (%s)", logoutCode, loc)
	}
	// Replay old cookie against /dashboard using a fresh client without updating jar
	replayClient := newHTTPClient(t)
	replayClient.Jar.SetCookies(u, oldCookies)
	_, replayCode, _ := fetchCSRFToken(t, replayClient, env.server.URL+"/dashboard")
	if replayCode != http.StatusSeeOther {
		t.Fatalf("expected revoked session to redirect to /login (303), got %d", replayCode)
	}

	// 7. Expired session rejected
	rawTok, _, err := env.authSvc.Authenticate(ctx, activeEmail, "Pass12345!", "127.0.0.1", "test")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE sessions SET created_at = NOW() - INTERVAL '2 hours', expires_at = NOW() - INTERVAL '1 minute' WHERE user_id = (SELECT id FROM users WHERE email = $1)`, activeEmail); err != nil {
		t.Fatalf("expire session: %v", err)
	}
	p, err := env.authSvc.ResolveSession(ctx, rawTok)
	if err != nil || p != nil {
		t.Fatalf("expected expired session to resolve to nil, got %+v err=%v", p, err)
	}

	// 8. Rate limiting (5 failures -> 6th blocked with 429)
	rlEmail := env.prefix + "ratelimit@test.inpartner.local"
	env.createDirectUser(t, "ratelimit", "internal", "active", false, "Pass12345!", web.RoleLearner)
	for i := 0; i < 5; i++ {
		_, rlCode, _ := loginClient(t, env, rlEmail, "Wrong!")
		if rlCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i+1, rlCode)
		}
	}
	_, blockedCode, _ := loginClient(t, env, rlEmail, "Pass12345!")
	if blockedCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 5 failed attempts, got %d", blockedCode)
	}
	// A colleague behind the same public IP must still be able to log in.
	env.createDirectUser(t, "samenat", "internal", "active", false, "Pass12345!", web.RoleLearner)
	if _, code, _ := loginClient(t, env, env.prefix+"samenat@test.inpartner.local", "Pass12345!"); code == http.StatusTooManyRequests || code >= 400 {
		t.Fatalf("other user on the same IP got %d, want a successful login", code)
	}
}

func TestPhase3_MustChangePasswordAndInstantSuspension(t *testing.T) {
	env := setupTestEnv(t)

	adminID := env.createDirectUser(t, "super_a", "internal", "active", false, "AdminPass123!", web.RoleSuperAdmin)
	_ = adminID

	adminClient, code, _ := loginClient(t, env, env.prefix+"super_a@test.inpartner.local", "AdminPass123!")
	if code != http.StatusSeeOther {
		t.Fatalf("admin login failed: %d", code)
	}

	// Create internal user via HTTP handler -> must_change_password = true
	csrf, _, _ := fetchCSRFToken(t, adminClient, env.server.URL+"/admin/users/new")
	internalEmail := env.prefix + "internal_new@test.inpartner.local"
	createCode, loc, _ := postForm(t, adminClient, env.server.URL+"/admin/users", url.Values{
		"csrf_token":        {csrf},
		"full_name":         {"Karyawan Baru"},
		"email":             {internalEmail},
		"organization_name": {"PT Inpartner Optima Integra"},
		"temp_password":     {"TempPass123!"},
		"roles":             {web.RoleLearner},
	})
	if createCode != http.StatusSeeOther || !strings.Contains(loc, "/admin/users") {
		t.Fatalf("expected 303 redirect after internal user create, got %d (%s)", createCode, loc)
	}

	// Internal user logs in -> redirected to /profile/change-password and blocked from /dashboard
	userClient, loginCode, loginMeta := loginClient(t, env, internalEmail, "TempPass123!")
	if loginCode != http.StatusSeeOther || !strings.HasPrefix(loginMeta, "/profile/change-password|") {
		t.Fatalf("expected redirect to /profile/change-password, got %d (%s)", loginCode, loginMeta)
	}
	req, _ := http.NewRequest(http.MethodGet, env.server.URL+"/dashboard", nil)
	resp, err := userClient.Do(req)
	if err != nil {
		t.Fatalf("GET /dashboard: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/profile/change-password" {
		t.Fatalf("expected /dashboard blocked until password changed, got %d -> %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Change password -> now /dashboard is allowed
	userCSRF, _, _ := fetchCSRFToken(t, userClient, env.server.URL+"/profile/change-password")
	cpCode, cpLoc, _ := postForm(t, userClient, env.server.URL+"/profile/change-password", url.Values{
		"csrf_token":       {userCSRF},
		"current_password": {"TempPass123!"},
		"new_password":     {"NewStrongPass123!"},
		"confirm_password": {"NewStrongPass123!"},
	})
	if cpCode != http.StatusSeeOther || cpLoc != "/dashboard" {
		t.Fatalf("expected 303 -> /dashboard after password change, got %d (%s)", cpCode, cpLoc)
	}
	_, dashStatus, _ := fetchCSRFToken(t, userClient, env.server.URL+"/dashboard")
	if dashStatus != http.StatusOK {
		t.Fatalf("expected /dashboard 200 after password change, got %d", dashStatus)
	}

	// Admin suspends user -> user's existing session is immediately invalidated!
	var targetID int64
	if err := env.pool.QueryRow(context.Background(), `SELECT id FROM users WHERE email = $1`, internalEmail).Scan(&targetID); err != nil {
		t.Fatalf("lookup created user id: %v", err)
	}
	adminCSRF, _, _ := fetchCSRFToken(t, adminClient, env.server.URL+"/admin/users")
	suspCode, _, _ := postForm(t, adminClient, fmt.Sprintf("%s/admin/users/%d/status", env.server.URL, targetID), url.Values{
		"csrf_token": {adminCSRF},
		"status":     {"suspended"},
	})
	if suspCode != http.StatusSeeOther {
		t.Fatalf("expected 303 after suspend, got %d", suspCode)
	}

	_, afterSuspStatus, _ := fetchCSRFToken(t, userClient, env.server.URL+"/dashboard")
	if afterSuspStatus != http.StatusSeeOther {
		t.Fatalf("expected suspended user session to be rejected (303 -> /login), got %d", afterSuspStatus)
	}
}

func TestPhase3_RegistrationWorkflowAndReapplication(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	env.createDirectUser(t, "ladmin", "internal", "active", false, "AdminPass123!", web.RoleLearningAdmin)
	env.createDirectUser(t, "just_learner", "external", "active", false, "LearnerPass123!", web.RoleLearner)

	extEmail := env.prefix + "applicant@partner.co.id"

	// 1. Public external registration
	anonClient := newHTTPClient(t)
	csrf, _, _ := fetchCSRFToken(t, anonClient, env.server.URL+"/register")
	regCode, _, regBody := postForm(t, anonClient, env.server.URL+"/register", url.Values{
		"csrf_token":        {csrf},
		"full_name":         {"Budi Santoso"},
		"email":             {extEmail},
		"organization_name": {"PT Mitra"},
		"phone":             {"08123456789"},
		"password":          {"BudiPass123!"},
		"password_confirm":  {"BudiPass123!"},
		"applicant_notes":   {"Mohon aktivasi pelatihan MEAL"},
	})
	if regCode != http.StatusCreated || !strings.Contains(regBody, "Permohonan Pendaftaran Terkirim") {
		t.Fatalf("expected 201 registration success, got %d", regCode)
	}

	// 2. Duplicate pending email gets the generic success response
	// (no enumeration of registered/pending emails)
	csrf2, _, _ := fetchCSRFToken(t, anonClient, env.server.URL+"/register")
	dupCode, _, _ := postForm(t, anonClient, env.server.URL+"/register", url.Values{
		"csrf_token":       {csrf2},
		"full_name":        {"Budi Santoso"},
		"email":            {extEmail},
		"password":         {"BudiPass123!"},
		"password_confirm": {"BudiPass123!"},
	})
	if dupCode != http.StatusCreated {
		t.Fatalf("expected generic 201 for duplicate pending email, got %d", dupCode)
	}

	// 3. Pending applicant cannot login
	_, pendingLoginCode, _ := loginClient(t, env, extEmail, "BudiPass123!")
	if pendingLoginCode != http.StatusForbidden {
		t.Fatalf("expected 403 for pending applicant login, got %d", pendingLoginCode)
	}

	var reqID1 int64
	if err := env.pool.QueryRow(ctx, `
		SELECT rr.id FROM registration_requests rr
		JOIN users u ON u.id = rr.user_id
		WHERE u.email = $1 AND rr.status = 'pending'
	`, extEmail).Scan(&reqID1); err != nil {
		t.Fatalf("find pending request 1: %v", err)
	}

	// 4. Unauthorized approval attempt by learner -> 403
	learnerClient, _, _ := loginClient(t, env, env.prefix+"just_learner@test.inpartner.local", "LearnerPass123!")
	learnerCSRF, _, _ := fetchCSRFToken(t, learnerClient, env.server.URL+"/dashboard")
	unauthApprove, _, _ := postForm(t, learnerClient, fmt.Sprintf("%s/admin/registrations/%d/approve", env.server.URL, reqID1), url.Values{
		"csrf_token": {learnerCSRF},
	})
	if unauthApprove != http.StatusForbidden {
		t.Fatalf("expected 403 when learner tries to approve registration, got %d", unauthApprove)
	}

	// 5. Learning Admin rejects first request -> user stays inactive, review_notes recorded
	lAdminClient, _, _ := loginClient(t, env, env.prefix+"ladmin@test.inpartner.local", "AdminPass123!")
	lAdminCSRF, _, _ := fetchCSRFToken(t, lAdminClient, env.server.URL+"/admin/registrations")
	rejCode, _, _ := postForm(t, lAdminClient, fmt.Sprintf("%s/admin/registrations/%d/reject", env.server.URL, reqID1), url.Values{
		"csrf_token":   {lAdminCSRF},
		"review_notes": {"Mohon lengkapi nama instansi lengkap"},
	})
	if rejCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on reject, got %d", rejCode)
	}

	var userStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM users WHERE email = $1`, extEmail).Scan(&userStatus); err != nil || userStatus != "inactive" {
		t.Fatalf("expected rejected user to remain inactive, got %q err=%v", userStatus, err)
	}

	// Rejected applicant attempting login with valid password sees rejection reason
	_, rejLoginCode, rejLoginBody := loginClient(t, env, extEmail, "BudiPass123!")
	if rejLoginCode != http.StatusForbidden || !strings.Contains(rejLoginBody, "Mohon lengkapi nama instansi lengkap") {
		t.Fatalf("expected 403 with rejection reason on login, got %d body_contains=%v", rejLoginCode, strings.Contains(rejLoginBody, "Mohon lengkapi nama instansi lengkap"))
	}

	// 6. Rejected user re-applies with same email -> creates NEW pending request while preserving rejected row
	csrf3, _, _ := fetchCSRFToken(t, anonClient, env.server.URL+"/register")
	reapplyCode, _, _ := postForm(t, anonClient, env.server.URL+"/register", url.Values{
		"csrf_token":        {csrf3},
		"full_name":         {"Budi Santoso"},
		"email":             {extEmail},
		"organization_name": {"PT Mitra Utama Nusantara"},
		"password":          {"BudiNewPass123!"},
		"password_confirm":  {"BudiNewPass123!"},
	})
	if reapplyCode != http.StatusCreated {
		t.Fatalf("expected 201 on rejected user reapplication, got %d", reapplyCode)
	}

	var reqCount int
	var reqID2 int64
	if err := env.pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM registration_requests rr
		JOIN users u ON u.id = rr.user_id WHERE u.email = $1
	`, extEmail).Scan(&reqCount); err != nil || reqCount != 2 {
		t.Fatalf("expected 2 registration_requests rows preserving history, got %d err=%v", reqCount, err)
	}
	if err := env.pool.QueryRow(ctx, `
		SELECT rr.id FROM registration_requests rr
		JOIN users u ON u.id = rr.user_id
		WHERE u.email = $1 AND rr.status = 'pending'
	`, extEmail).Scan(&reqID2); err != nil {
		t.Fatalf("find pending request 2: %v", err)
	}

	// 7. Learning Admin approves second request -> user becomes active + learner role + can login
	lAdminCSRF2, _, _ := fetchCSRFToken(t, lAdminClient, env.server.URL+"/admin/registrations")
	appCode, _, _ := postForm(t, lAdminClient, fmt.Sprintf("%s/admin/registrations/%d/approve", env.server.URL, reqID2), url.Values{
		"csrf_token":   {lAdminCSRF2},
		"review_notes": {"Disetujui setelah verifikasi instansi"},
	})
	if appCode != http.StatusSeeOther {
		t.Fatalf("expected 303 on approve, got %d", appCode)
	}

	_, okLogin, okMeta := loginClient(t, env, extEmail, "BudiNewPass123!")
	if okLogin != http.StatusSeeOther || !strings.HasPrefix(okMeta, "/dashboard|") {
		t.Fatalf("expected approved applicant to login -> /dashboard, got %d (%s)", okLogin, okMeta)
	}
}

func TestPhase3_RBACAuthorizationBoundaries(t *testing.T) {
	env := setupTestEnv(t)

	superID := env.createDirectUser(t, "rbac_super", "internal", "active", false, "AdminPass123!", web.RoleSuperAdmin)
	env.createDirectUser(t, "rbac_ladmin", "internal", "active", false, "AdminPass123!", web.RoleLearningAdmin)
	env.createDirectUser(t, "rbac_learner", "external", "active", false, "LearnerPass123!", web.RoleLearner)

	learnerClient, _, _ := loginClient(t, env, env.prefix+"rbac_learner@test.inpartner.local", "LearnerPass123!")
	lAdminClient, _, _ := loginClient(t, env, env.prefix+"rbac_ladmin@test.inpartner.local", "AdminPass123!")
	superClient, _, _ := loginClient(t, env, env.prefix+"rbac_super@test.inpartner.local", "AdminPass123!")

	// Learner blocked from all admin routes
	for _, p := range []string{"/admin/users", "/admin/registrations", "/admin/roles"} {
		_, st, _ := fetchCSRFToken(t, learnerClient, env.server.URL+p)
		if st != http.StatusForbidden {
			t.Fatalf("expected learner on %s -> 403, got %d", p, st)
		}
	}

	// Learning Admin allowed on /admin/users & /admin/registrations, blocked on /admin/roles
	for _, p := range []string{"/admin/users", "/admin/registrations"} {
		_, st, _ := fetchCSRFToken(t, lAdminClient, env.server.URL+p)
		if st != http.StatusOK {
			t.Fatalf("expected learning_admin on %s -> 200, got %d", p, st)
		}
	}
	_, lAdminRolesStatus, _ := fetchCSRFToken(t, lAdminClient, env.server.URL+"/admin/roles")
	if lAdminRolesStatus != http.StatusForbidden {
		t.Fatalf("expected learning_admin on /admin/roles -> 403, got %d", lAdminRolesStatus)
	}

	// Learning Admin cannot escalate a new user to super_admin
	lAdminCSRF, _, _ := fetchCSRFToken(t, lAdminClient, env.server.URL+"/admin/users/new")
	escCode, _, _ := postForm(t, lAdminClient, env.server.URL+"/admin/users", url.Values{
		"csrf_token":    {lAdminCSRF},
		"full_name":     {"Escalation Attempt"},
		"email":         {env.prefix + "esc@test.inpartner.local"},
		"temp_password": {"TempPass123!"},
		"roles":         {web.RoleSuperAdmin},
	})
	if escCode != http.StatusForbidden {
		t.Fatalf("expected 403 when learning_admin tries to assign super_admin, got %d", escCode)
	}

	// Learning Admin cannot open Super Admin edit page
	_, editSuperStatus, _ := fetchCSRFToken(t, lAdminClient, fmt.Sprintf("%s/admin/users/%d/edit", env.server.URL, superID))
	if editSuperStatus != http.StatusForbidden {
		t.Fatalf("expected 403 when learning_admin opens super_admin edit page, got %d", editSuperStatus)
	}

	// Learning Admin cannot suspend a super_admin
	suspSuperCode, _, _ := postForm(t, lAdminClient, fmt.Sprintf("%s/admin/users/%d/status", env.server.URL, superID), url.Values{
		"csrf_token": {lAdminCSRF},
		"status":     {"suspended"},
	})
	if suspSuperCode != http.StatusForbidden {
		t.Fatalf("expected 403 when learning_admin tries to suspend super_admin, got %d", suspSuperCode)
	}

	// Super Admin allowed on /admin/roles
	_, superRolesStatus, rolesBody := fetchCSRFToken(t, superClient, env.server.URL+"/admin/roles")
	if superRolesStatus != http.StatusOK || !strings.Contains(rolesBody, "Matriks Kewenangan Sistem") {
		t.Fatalf("expected super_admin on /admin/roles -> 200, got %d", superRolesStatus)
	}
}
