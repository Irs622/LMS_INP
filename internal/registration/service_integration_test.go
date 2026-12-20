package registration

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/database"
)

// TestRegisterExternal_ReapplicationDoesNotOverwriteAccount is a regression test
// for the account-takeover hole where re-registering a rejected external email
// overwrote the stored password/profile before administrator approval.
//
// It only runs against an explicitly configured test database whose name ends
// in "_test" (TEST_DATABASE_URL); otherwise it skips. It must never run against
// a development or production database.
func TestRegisterExternal_ReapplicationDoesNotOverwriteAccount(t *testing.T) {
	dbURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping registration integration test")
	}
	parsed, err := url.Parse(dbURL)
	if err != nil || !strings.HasSuffix(strings.TrimPrefix(parsed.Path, "/"), "_test") {
		t.Skip("TEST_DATABASE_URL database name must end in _test; skipping")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	svc := NewService(pool)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	email := "reapply_" + suffix + "@example.test"

	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM audit_logs WHERE entity_type = 'registration_request' AND entity_id IN (SELECT id FROM registration_requests WHERE user_id IN (SELECT id FROM users WHERE email = $1))`, email)
		_, _ = pool.Exec(ctx, `DELETE FROM registration_requests WHERE user_id IN (SELECT id FROM users WHERE email = $1)`, email)
		_, _ = pool.Exec(ctx, `DELETE FROM user_roles WHERE user_id IN (SELECT id FROM users WHERE email = $1)`, email)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE email = $1`, email)
	}
	cleanup()
	defer cleanup()

	// Initial registration, then rejection by an administrator.
	reqID, err := svc.RegisterExternal(ctx, RegisterInput{
		FullName:         "Pemilik Asli",
		Email:            email,
		Phone:            "0811000000",
		OrganizationName: "PT Asli",
		Password:         "PasswordAsli123!",
		PasswordConfirm:  "PasswordAsli123!",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("initial RegisterExternal: %v", err)
	}

	var reviewerID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE status = 'active' ORDER BY id LIMIT 1`).Scan(&reviewerID); err != nil {
		t.Skipf("no active reviewer user in test database: %v", err)
	}
	if err := svc.Reject(ctx, reqID, reviewerID, "belum memenuhi syarat", "127.0.0.1"); err != nil {
		t.Fatalf("Reject: %v", err)
	}

	var origHash, origName, origOrg, origPhone string
	if err := pool.QueryRow(ctx,
		`SELECT password_hash, full_name, organization_name, phone FROM users WHERE email = $1`, email,
	).Scan(&origHash, &origName, &origOrg, &origPhone); err != nil {
		t.Fatalf("load original user: %v", err)
	}

	// Attacker (or the owner) reapplies with different data and password.
	reapplyID, err := svc.RegisterExternal(ctx, RegisterInput{
		FullName:         "Nama Baru",
		Email:            email,
		Phone:            "0822000000",
		OrganizationName: "PT Baru",
		Password:         "PasswordBaru123!",
		PasswordConfirm:  "PasswordBaru123!",
	}, "127.0.0.2")
	if err != nil {
		t.Fatalf("reapplication RegisterExternal: %v", err)
	}

	// The account row must be byte-identical until approval.
	var hash, name, org, phone, status string
	if err := pool.QueryRow(ctx,
		`SELECT password_hash, full_name, organization_name, phone, status FROM users WHERE email = $1`, email,
	).Scan(&hash, &name, &org, &phone, &status); err != nil {
		t.Fatalf("load user after reapplication: %v", err)
	}
	if hash != origHash || name != origName || org != origOrg || phone != origPhone || status != "inactive" {
		t.Fatalf("reapplication overwrote account before approval: name=%q org=%q phone=%q status=%q hashChanged=%v",
			name, org, phone, status, hash != origHash)
	}
	if ok, err := auth.VerifyPassword(ctx, "PasswordAsli123!", hash); err != nil || !ok {
		t.Fatalf("original password must still verify before approval: ok=%v err=%v", ok, err)
	}

	// The pending request must be flagged as a reapplication for the admin.
	items, _, err := svc.ListRequests(ctx, "pending", email, 1, 10)
	if err != nil {
		t.Fatalf("ListRequests: %v", err)
	}
	found := false
	for _, item := range items {
		if item.ID == reapplyID {
			found = true
			if !item.IsReapplication {
				t.Fatal("reapplication request is not flagged IsReapplication")
			}
			if item.FullName != "Nama Baru" || item.PreviousFullName != "Pemilik Asli" {
				t.Fatalf("admin view must show new vs previous name, got new=%q previous=%q", item.FullName, item.PreviousFullName)
			}
		}
	}
	if !found {
		t.Fatal("reapplication request not found in pending list")
	}

	// Approval applies the staged values and activates the account.
	if err := svc.Approve(ctx, reapplyID, reviewerID, "terverifikasi", "127.0.0.1"); err != nil {
		t.Fatalf("Approve reapplication: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`SELECT password_hash, full_name, organization_name, phone, status FROM users WHERE email = $1`, email,
	).Scan(&hash, &name, &org, &phone, &status); err != nil {
		t.Fatalf("load user after approval: %v", err)
	}
	if name != "Nama Baru" || org != "PT Baru" || phone != "0822000000" || status != "active" {
		t.Fatalf("approval did not apply staged values: name=%q org=%q phone=%q status=%q", name, org, phone, status)
	}
	if ok, err := auth.VerifyPassword(ctx, "PasswordBaru123!", hash); err != nil || !ok {
		t.Fatalf("new password must verify after approval: ok=%v err=%v", ok, err)
	}
}
