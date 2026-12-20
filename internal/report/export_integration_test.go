package report

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Integration tests for the Batch 4 report triage fixes. They only run
// against a TEST_DATABASE_URL ending in _test (guarded by testdb.URL) and
// clean up every row they seed.

func reportTestPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	pool, err := database.Connect(ctx, testdb.URL(t))
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool, ctx
}

func reportTestSuffix() string {
	return fmt.Sprintf("%d", time.Now().UnixNano())
}

const reportTestPassword = "ReportTest123!"

func insertReportTestUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, email string) int64 {
	t.Helper()
	hash, err := auth.HashPassword(ctx, reportTestPassword)
	if err != nil {
		t.Fatalf("hash report test password: %v", err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1, $2, 'Pengguna Uji Report', 'internal', 'active', 'PT Uji')
		RETURNING id
	`, email, hash).Scan(&id); err != nil {
		t.Fatalf("insert user %s: %v", email, err)
	}
	return id
}

// Export must stream every filtered row, not silently truncate at the old
// single-page cap of 5000: seed more enrollments than that (and far more
// than one export chunk) and require all of them, header exactly once.
func TestExportEnrollmentsCSVExportsAllRows(t *testing.T) {
	pool, ctx := reportTestPool(t)
	svc := NewService(pool, nil)
	suffix := reportTestSuffix()

	actorID := insertReportTestUser(t, ctx, pool, "rep_exp_actor_"+suffix+"@example.test")
	var courseID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO courses (code, slug, title, status, audience, created_by)
		VALUES ($1, $2, 'Kursus Ekspor Uji', 'published', 'all', $3)
		RETURNING id
	`, "REPEXP"+suffix, "rep-exp-"+suffix, actorID).Scan(&courseID); err != nil {
		t.Fatalf("insert course: %v", err)
	}
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, q := range []struct {
			sql string
			arg any
		}{
			{`DELETE FROM enrollments WHERE course_id = $1`, courseID},
			{`DELETE FROM courses WHERE id = $1`, courseID},
			{`DELETE FROM users WHERE email LIKE $1`, "%" + suffix + "%@example.test"},
		} {
			if _, err := pool.Exec(cctx, q.sql, q.arg); err != nil {
				t.Errorf("cleanup %q: %v", q.sql, err)
			}
		}
	})

	const wantRows = 5005 // > old 5000 cap and > exportChunkSize (1000)
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		SELECT 'rep_exp_' || $1 || '_' || g || '@example.test',
		       'test-hash', 'Peserta Ekspor ' || g, 'external', 'active', 'PT Uji'
		FROM generate_series(1, $2) AS g
	`, suffix, wantRows); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO enrollments (user_id, course_id, status, enrolled_by)
		SELECT u.id, $1, 'active', $2
		FROM users u
		WHERE u.email LIKE 'rep_exp_' || $3 || '_%@example.test'
	`, courseID, actorID, suffix); err != nil {
		t.Fatalf("seed enrollments: %v", err)
	}

	var buf bytes.Buffer
	if _, err := svc.ExportEnrollmentsCSV(ctx, actorID, ReportFilter{CourseID: courseID}, &buf, "127.0.0.1"); err != nil {
		t.Fatalf("ExportEnrollmentsCSV: %v", err)
	}
	records, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("parse exported CSV: %v", err)
	}
	if len(records) != wantRows+1 {
		t.Fatalf("exported %d records (incl. header), want %d", len(records), wantRows+1)
	}
	if records[0][0] != "ID Enrollment" {
		t.Fatalf("first record is not the header: %v", records[0])
	}
	seen := make(map[string]bool, wantRows)
	for i, rec := range records[1:] {
		if rec[0] == "ID Enrollment" {
			t.Fatalf("header duplicated at record %d", i+1)
		}
		if seen[rec[0]] {
			t.Fatalf("enrollment %s exported twice", rec[0])
		}
		seen[rec[0]] = true
	}
	if len(seen) != wantRows {
		t.Fatalf("exported %d distinct enrollments, want %d", len(seen), wantRows)
	}

	// The filter still applies across chunks: no completed enrollments seeded.
	buf.Reset()
	if _, err := svc.ExportEnrollmentsCSV(ctx, actorID, ReportFilter{CourseID: courseID, Status: "completed"}, &buf, "127.0.0.1"); err != nil {
		t.Fatalf("ExportEnrollmentsCSV completed: %v", err)
	}
	if n := strings.Count(strings.TrimSpace(buf.String()), "\n"); n != 0 {
		t.Fatalf("completed-only export has %d line breaks, want header only:\n%s", n, buf.String())
	}
}

// A settings key missing from system_settings must error and roll back the
// whole update, including the audit entry and any sibling key in the call.
func TestUpdateSettingsMissingKeyRollsBack(t *testing.T) {
	pool, ctx := reportTestPool(t)
	svc := NewService(pool, nil)
	suffix := reportTestSuffix()
	actorID := insertReportTestUser(t, ctx, pool, "rep_set_actor_"+suffix+"@example.test")
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		// audit_logs is append-only (migration 00010): rows stay; actor nullifies via FK below.
		if _, err := pool.Exec(cctx, `DELETE FROM users WHERE id = $1`, actorID); err != nil {
			t.Errorf("cleanup user: %v", err)
		}
	})

	const missingKey = "certificate_signatory_title"
	var origValue, origDesc string
	var origUpdatedBy *int64
	var origUpdatedAt time.Time
	if err := pool.QueryRow(ctx, `
		SELECT value, description, updated_by, updated_at FROM system_settings WHERE key = $1
	`, missingKey).Scan(&origValue, &origDesc, &origUpdatedBy, &origUpdatedAt); err != nil {
		t.Fatalf("snapshot %s (seed migration must have run): %v", missingKey, err)
	}
	var origOrgName string
	if err := pool.QueryRow(ctx, `SELECT value FROM system_settings WHERE key = 'org_name'`).Scan(&origOrgName); err != nil {
		t.Fatalf("snapshot org_name: %v", err)
	}

	// Simulate the missing seed row, restoring it exactly afterwards.
	if _, err := pool.Exec(ctx, `DELETE FROM system_settings WHERE key = $1`, missingKey); err != nil {
		t.Fatalf("delete %s: %v", missingKey, err)
	}
	testOrgName := "PT Uji Rollback " + suffix
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := pool.Exec(cctx, `
			INSERT INTO system_settings (key, value, description, updated_by, updated_at)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (key) DO UPDATE
			SET value = EXCLUDED.value, description = EXCLUDED.description,
			    updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at
		`, missingKey, origValue, origDesc, origUpdatedBy, origUpdatedAt); err != nil {
			t.Errorf("restore %s: %v", missingKey, err)
		}
		// Only undo org_name if it still holds this test's value.
		if _, err := pool.Exec(cctx, `
			UPDATE system_settings SET value = $1 WHERE key = 'org_name' AND value = $2
		`, origOrgName, testOrgName); err != nil {
			t.Errorf("restore org_name: %v", err)
		}
	})

	err := svc.UpdateSettings(ctx, actorID, map[string]string{
		"org_name":                    testOrgName,
		"certificate_signatory_title": "Jabatan Uji " + suffix,
	}, "127.0.0.1", reportTestPassword)
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("UpdateSettings with missing key err = %v, want ErrValidation", err)
	}

	var orgName string
	if err := pool.QueryRow(ctx, `SELECT value FROM system_settings WHERE key = 'org_name'`).Scan(&orgName); err != nil {
		t.Fatalf("read org_name after rollback: %v", err)
	}
	if orgName != origOrgName {
		t.Fatalf("org_name = %q after failed update, want unchanged %q (rollback)", orgName, origOrgName)
	}
	var auditCount int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM audit_logs
		WHERE actor_user_id = $1 AND action = 'system_settings.updated'
	`, actorID).Scan(&auditCount); err != nil {
		t.Fatalf("count audit logs: %v", err)
	}
	if auditCount != 0 {
		t.Fatalf("failed update wrote %d audit entries, want 0", auditCount)
	}
}

// Invalid filter dates are validation errors on every filtered report path,
// never a silently unfiltered result.
func TestReportInvalidDateFilterIntegration(t *testing.T) {
	pool, ctx := reportTestPool(t)
	svc := NewService(pool, nil)

	badFilters := []ReportFilter{
		{FromDate: "bukan-tanggal"},
		{ToDate: "2026-02-30"},
		{FromDate: "2026-12-21", ToDate: "2026-12-20"},
	}
	for _, f := range badFilters {
		if _, _, err := svc.ListEnrollmentReport(ctx, f, 1, 25); !errors.Is(err, ErrValidation) {
			t.Fatalf("ListEnrollmentReport(%+v) err = %v, want ErrValidation", f, err)
		}
		if _, err := svc.ListCourseSummaries(ctx, f); !errors.Is(err, ErrValidation) {
			t.Fatalf("ListCourseSummaries(%+v) err = %v, want ErrValidation", f, err)
		}
		var buf bytes.Buffer
		if _, err := svc.ExportEnrollmentsCSV(ctx, 1, f, &buf, "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Fatalf("ExportEnrollmentsCSV(%+v) err = %v, want ErrValidation", f, err)
		}
		if buf.Len() != 0 {
			t.Fatalf("ExportEnrollmentsCSV(%+v) wrote %d bytes on validation error, want 0", f, buf.Len())
		}
	}

	// A valid (empty-result) range still works end to end.
	if _, total, err := svc.ListEnrollmentReport(ctx, ReportFilter{FromDate: "2999-01-01", ToDate: "2999-01-01"}, 1, 25); err != nil || total != 0 {
		t.Fatalf("valid future range = total %d, err %v; want 0, nil", total, err)
	}
}
