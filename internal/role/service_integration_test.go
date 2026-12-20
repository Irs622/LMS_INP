package role

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
	"inpartner-lms/internal/web"
)

// Integration: AssignRolesTx replaces a user's roles atomically, refuses
// Super Admin grants/revocations by non-Super-Admin actors, rejects empty
// and unknown role sets without touching existing assignments, and writes a
// role.assigned audit row. Everything runs in one transaction that is
// rolled back, so no test data survives. The last-super-admin race itself
// is covered by internal/user's super admin guard integration tests.
//
// Only runs against a TEST_DATABASE_URL ending in _test (see internal/testdb).
func TestAssignRolesTxIntegration(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	svc := NewService(pool)

	// The seeded role catalogue is the fixed 4-role RBAC matrix.
	all, err := svc.ListAll(ctx)
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	var codes []string
	for _, r := range all {
		codes = append(codes, r.Code)
	}
	for _, want := range []string{web.RoleSuperAdmin, web.RoleLearningAdmin, web.RoleInstructor, web.RoleLearner} {
		if !slices.Contains(codes, want) {
			t.Errorf("ListAll codes = %v, missing %q", codes, want)
		}
	}
	withCounts, err := svc.ListWithCounts(ctx)
	if err != nil {
		t.Fatalf("ListWithCounts: %v", err)
	}
	if len(withCounts) != len(all) {
		t.Errorf("ListWithCounts = %d roles, want %d", len(withCounts), len(all))
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	var targetID int64
	if err := tx.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1, 'test-hash', 'Pengguna Role Uji', 'internal', 'active', 'PT Uji')
		RETURNING id
	`, "role_"+suffix+"@example.test").Scan(&targetID); err != nil {
		t.Fatalf("insert target user: %v", err)
	}
	actorID := targetID // assigned_by/audit actor FKs just need a real user.

	currentRoles := func() []string {
		t.Helper()
		got, err := loadUserRolesTx(ctx, tx, targetID)
		if err != nil {
			t.Fatalf("loadUserRolesTx: %v", err)
		}
		return got
	}

	// Grant with duplicates collapses to one assignment per role.
	if err := svc.AssignRolesTx(ctx, tx, actorID, false, targetID,
		[]string{web.RoleLearner, web.RoleInstructor, web.RoleLearner}, "127.0.0.1"); err != nil {
		t.Fatalf("assign learner+instructor: %v", err)
	}
	if got := currentRoles(); len(got) != 2 || !slices.Contains(got, web.RoleLearner) || !slices.Contains(got, web.RoleInstructor) {
		t.Fatalf("roles after assign = %v, want learner+instructor", got)
	}

	// A non-Super-Admin actor cannot grant Super Admin, and the failed
	// attempt must leave existing assignments untouched.
	if err := svc.AssignRolesTx(ctx, tx, actorID, false, targetID,
		[]string{web.RoleSuperAdmin}, "127.0.0.1"); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("grant super admin as non-super-admin: err = %v, want ErrSuperAdminRequired", err)
	}
	if got := currentRoles(); len(got) != 2 {
		t.Errorf("roles after refused grant = %v, want unchanged learner+instructor", got)
	}

	// Empty and unknown role sets are refused before any write.
	if err := svc.AssignRolesTx(ctx, tx, actorID, true, targetID, nil, "127.0.0.1"); !errors.Is(err, ErrEmptyRoles) {
		t.Errorf("assign nil: err = %v, want ErrEmptyRoles", err)
	}
	if err := svc.AssignRolesTx(ctx, tx, actorID, true, targetID,
		[]string{"root"}, "127.0.0.1"); !errors.Is(err, ErrInvalidRole) {
		t.Errorf("assign root: err = %v, want ErrInvalidRole", err)
	}
	if got := currentRoles(); len(got) != 2 {
		t.Errorf("roles after invalid assigns = %v, want unchanged", got)
	}

	// A Super Admin actor can grant Super Admin...
	if err := svc.AssignRolesTx(ctx, tx, actorID, true, targetID,
		[]string{web.RoleSuperAdmin, web.RoleLearner}, "127.0.0.1"); err != nil {
		t.Fatalf("grant super admin as super admin: %v", err)
	}
	if got := currentRoles(); !slices.Contains(got, web.RoleSuperAdmin) {
		t.Fatalf("roles after super admin grant = %v", got)
	}

	// ...but a non-Super-Admin actor cannot revoke it either.
	if err := svc.AssignRolesTx(ctx, tx, actorID, false, targetID,
		[]string{web.RoleLearner}, "127.0.0.1"); !errors.Is(err, ErrSuperAdminRequired) {
		t.Fatalf("revoke super admin as non-super-admin: err = %v, want ErrSuperAdminRequired", err)
	}
	if got := currentRoles(); !slices.Contains(got, web.RoleSuperAdmin) {
		t.Errorf("roles after refused revoke = %v, want super admin kept", got)
	}

	// Exactly the two successful assignments were audited in this tx.
	var auditRows int
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM audit_logs
		WHERE action = 'role.assigned' AND entity_type = 'user' AND entity_id = $1
	`, targetID).Scan(&auditRows); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if auditRows != 2 {
		t.Errorf("role.assigned audit rows = %d, want 2 (successful assigns only)", auditRows)
	}
}
