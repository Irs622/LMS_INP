package user

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/role"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Regression tests for the last-super-admin race: two concurrent transactions
// (deactivate vs deactivate, or role revocation vs deactivate) must not both
// commit and leave zero active super admins.
//
// They only run against an explicitly configured test database whose name
// ends in "_test" (TEST_DATABASE_URL); otherwise they skip.
func superAdminGuardTestPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	dbURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping super admin guard integration test")
	}
	parsed, err := url.Parse(dbURL)
	if err != nil || !strings.HasSuffix(strings.TrimPrefix(parsed.Path, "/"), "_test") {
		t.Skip("TEST_DATABASE_URL database name must end in _test; skipping")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool, ctx
}

func createActiveSuperAdmin(t *testing.T, ctx context.Context, pool *pgxpool.Pool, email string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1, 'test-hash', 'Super Admin Uji', 'internal', 'active', 'PT Uji')
		RETURNING id
	`, email).Scan(&id)
	if err != nil {
		t.Fatalf("insert super admin %s: %v", email, err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1, id FROM roles WHERE code = $2
	`, id, web.RoleSuperAdmin); err != nil {
		t.Fatalf("assign super admin role %s: %v", email, err)
	}
	return id
}

func setupTwoSuperAdmins(t *testing.T) (*pgxpool.Pool, context.Context, int64, int64) {
	t.Helper()
	pool, ctx := superAdminGuardTestPool(t)

	var existing int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM user_roles ur
		JOIN users u ON u.id = ur.user_id
		JOIN roles r ON r.id = ur.role_id
		WHERE r.code = $1 AND u.status = 'active'
	`, web.RoleSuperAdmin).Scan(&existing); err != nil {
		t.Fatalf("count existing super admins: %v", err)
	}
	if existing > 0 {
		t.Skipf("test database already has %d active super admins; race scenario needs isolation", existing)
	}

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	a := createActiveSuperAdmin(t, ctx, pool, "sa_guard_a_"+suffix+"@example.test")
	b := createActiveSuperAdmin(t, ctx, pool, "sa_guard_b_"+suffix+"@example.test")
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM audit_logs WHERE actor_user_id IN ($1, $2) OR (entity_type = 'user' AND entity_id IN ($1, $2))`, a, b)
		_, _ = pool.Exec(ctx, `DELETE FROM sessions WHERE user_id IN ($1, $2)`, a, b)
		_, _ = pool.Exec(ctx, `DELETE FROM user_roles WHERE user_id IN ($1, $2)`, a, b)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id IN ($1, $2)`, a, b)
	})
	return pool, ctx, a, b
}

func assertExactlyOneSurvives(t *testing.T, ctx context.Context, pool *pgxpool.Pool, a, b int64, errs [2]error) {
	t.Helper()
	succeeded := 0
	for _, err := range errs {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrLastSuperAdmin) && !errors.Is(err, role.ErrLastSuperAdmin) {
			t.Fatalf("unexpected error from concurrent removal: %v", err)
		}
	}
	if succeeded != 1 {
		t.Fatalf("expected exactly one concurrent removal to succeed, got %d (errs=%v)", succeeded, errs)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM user_roles ur
		JOIN users u ON u.id = ur.user_id
		JOIN roles r ON r.id = ur.role_id
		WHERE r.code = $1 AND u.status = 'active' AND u.id IN ($2, $3)
	`, web.RoleSuperAdmin, a, b).Scan(&remaining); err != nil {
		t.Fatalf("count remaining super admins: %v", err)
	}
	if remaining != 1 {
		t.Fatalf("expected exactly one active super admin to remain, got %d", remaining)
	}
}

func TestUpdateStatus_ConcurrentDeactivationKeepsOneSuperAdmin(t *testing.T) {
	pool, ctx, a, b := setupTwoSuperAdmins(t)
	svc := NewService(pool, role.NewService(pool))

	var wg sync.WaitGroup
	start := make(chan struct{})
	var errs [2]error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		errs[0] = svc.UpdateStatus(ctx, a, true, b, "inactive", "127.0.0.1")
	}()
	go func() {
		defer wg.Done()
		<-start
		errs[1] = svc.UpdateStatus(ctx, b, true, a, "inactive", "127.0.0.1")
	}()
	close(start)
	wg.Wait()

	assertExactlyOneSurvives(t, ctx, pool, a, b, errs)
}

func TestSuperAdminGuard_RoleRevocationVsDeactivationKeepsOne(t *testing.T) {
	pool, ctx, a, b := setupTwoSuperAdmins(t)
	roleSvc := role.NewService(pool)
	userSvc := NewService(pool, roleSvc)

	var wg sync.WaitGroup
	start := make(chan struct{})
	var errs [2]error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		errs[0] = database.WithTx(ctx, pool, func(tx pgx.Tx) error {
			return roleSvc.AssignRolesTx(ctx, tx, b, true, a, []string{web.RoleLearner}, "127.0.0.1")
		})
	}()
	go func() {
		defer wg.Done()
		<-start
		errs[1] = userSvc.UpdateStatus(ctx, a, true, b, "suspended", "127.0.0.1")
	}()
	close(start)
	wg.Wait()

	assertExactlyOneSurvives(t, ctx, pool, a, b, errs)
}
