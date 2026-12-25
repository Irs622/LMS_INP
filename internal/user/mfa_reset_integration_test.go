package user

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/role"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const mfaResetActorPassword = "SandiAdmin#2026"

func enableTestMFA(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID int64) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO user_mfa (user_id, secret_ciphertext, enabled, confirmed_at) VALUES ($1, '\x00', TRUE, NOW())`,
		`INSERT INTO user_mfa_recovery_codes (user_id, code_hash) VALUES ($1, repeat('a', 64))`,
		`INSERT INTO mfa_challenges (user_id, token_hash, expires_at) VALUES ($1, md5(random()::text) || md5(random()::text), NOW() + INTERVAL '5 minutes')`,
		`INSERT INTO sessions (user_id, token_hash, ip_address, user_agent, expires_at) VALUES ($1, md5(random()::text) || md5(random()::text), '', '', NOW() + INTERVAL '1 hour')`,
	} {
		if _, err := pool.Exec(ctx, q, userID); err != nil {
			t.Fatalf("enable test mfa: %v", err)
		}
	}
}

func countMFARows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID int64) (n int) {
	t.Helper()
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT COUNT(*) FROM user_mfa WHERE user_id = $1)
		     + (SELECT COUNT(*) FROM user_mfa_recovery_codes WHERE user_id = $1)
		     + (SELECT COUNT(*) FROM mfa_challenges WHERE user_id = $1)
		     + (SELECT COUNT(*) FROM sessions WHERE user_id = $1 AND revoked_at IS NULL)
	`, userID).Scan(&n); err != nil {
		t.Fatalf("count mfa rows: %v", err)
	}
	return n
}

func TestResetMFAByAdminIntegration(t *testing.T) {
	pool, ctx, actor, target := setupTwoSuperAdmins(t)
	hash, err := auth.HashPassword(ctx, mfaResetActorPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET password_hash = $1 WHERE id = $2`, hash, actor); err != nil {
		t.Fatal(err)
	}
	enableTestMFA(t, ctx, pool, actor)
	enableTestMFA(t, ctx, pool, target)
	svc := NewService(pool, role.NewService(pool))

	// Refusals leave everything in place.
	if err := svc.ResetMFAByAdmin(ctx, actor, true, target, "", "salah"); !errors.Is(err, ErrValidation) {
		t.Errorf("wrong admin password: err = %v, want ErrValidation", err)
	}
	if err := svc.ResetMFAByAdmin(ctx, actor, true, actor, "", mfaResetActorPassword); !errors.Is(err, ErrValidation) {
		t.Errorf("own account: err = %v, want ErrValidation", err)
	}
	if err := svc.ResetMFAByAdmin(ctx, actor, false, target, "", mfaResetActorPassword); !errors.Is(err, ErrForbiddenEscalation) {
		t.Errorf("super admin target by a non super admin: err = %v, want ErrForbiddenEscalation", err)
	}
	for _, id := range []int64{actor, target} {
		if n := countMFARows(t, ctx, pool, id); n != 4 {
			t.Fatalf("user %d has %d rows after refusals, want 4", id, n)
		}
	}

	// A password reset ends the target's pending login but keeps MFA on.
	if err := svc.ResetPasswordByAdmin(ctx, actor, true, target, "SandiSementara#1", "", mfaResetActorPassword); err != nil {
		t.Fatal(err)
	}
	if n := countMFARows(t, ctx, pool, target); n != 2 {
		t.Errorf("target has %d rows after a password reset, want MFA and its recovery code only", n)
	}

	// The real route, as the edit page posts it.
	h := NewHandler(svc, role.NewService(pool))
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(web.WithPrincipal(r.Context(), &web.Principal{UserID: actor, Status: "active", Roles: []string{web.RoleSuperAdmin}})))
		})
	})
	h.RegisterRoutes(r)
	path := "/admin/users/" + strconv.FormatInt(target, 10)
	page := httptest.NewRecorder()
	r.ServeHTTP(page, httptest.NewRequest(http.MethodGet, path+"/edit", nil))
	if !strings.Contains(page.Body.String(), `action="`+path+`/reset-mfa"`) {
		t.Error("edit page of a user with MFA has no reset form")
	}
	post := func() *httptest.ResponseRecorder {
		form := url.Values{"actor_password": {mfaResetActorPassword}}
		req := httptest.NewRequest(http.MethodPost, path+"/reset-mfa", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	if rec := post(); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/users?flash=mfa_reset" {
		t.Fatalf("reset = %d to %q, want 303 to the user list", rec.Code, rec.Header().Get("Location"))
	}
	if n := countMFARows(t, ctx, pool, target); n != 0 {
		t.Errorf("target still has %d MFA rows or live sessions", n)
	}
	if n := countMFARows(t, ctx, pool, actor); n != 4 {
		t.Errorf("actor has %d rows, want 4 untouched", n)
	}
	var logged int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit_logs WHERE action = 'user.mfa_reset_by_admin' AND entity_id = $1`, target).Scan(&logged); err != nil || logged != 1 {
		t.Errorf("audit entries = %d (err %v), want 1", logged, err)
	}

	if rec := post(); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("second reset = %d, want 422 because MFA is off", rec.Code)
	}
	page = httptest.NewRecorder()
	r.ServeHTTP(page, httptest.NewRequest(http.MethodGet, path+"/edit", nil))
	if strings.Contains(page.Body.String(), "/reset-mfa") {
		t.Error("edit page still offers the reset after MFA is off")
	}
}
