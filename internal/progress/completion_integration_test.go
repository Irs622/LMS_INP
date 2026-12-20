package progress

import (
	"context"
	"fmt"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/schedule"
	"inpartner-lms/internal/testdb"

	"github.com/jackc/pgx/v5"
)

// Regression tests (analisis ketiga, temuan tinggi):
//   - attendance on a cancelled schedule must not carry completion, and
//     cancelling unbinds active enrollments + re-evaluates them;
//   - archiving a course must not complete enrollments or issue
//     certificates via the recompute that archiving triggers; publishing
//     again completes them.
func TestCancelledScheduleAndArchiveDoNotComplete(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	mkUser := func(prefix string) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
			VALUES ($1, 'test-hash', 'Pengguna Uji', 'internal', 'active', 'PT Uji') RETURNING id
		`, prefix+"_"+suffix+"@example.test").Scan(&id); err != nil {
			t.Fatalf("insert user %s: %v", prefix, err)
		}
		return id
	}
	adminID := mkUser("cmp_admin")
	learnerID := mkUser("cmp_learner")
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1, id FROM roles WHERE code = 'learning_admin' ON CONFLICT DO NOTHING
	`, adminID); err != nil {
		t.Fatalf("grant admin role: %v", err)
	}

	var courseID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO courses (code, slug, title, status, audience, require_mandatory_lessons,
		                     require_assessments, require_attendance, created_by)
		VALUES ($1, $2, 'Kursus Kehadiran Uji', 'published', 'all', FALSE, FALSE, TRUE, $3)
		RETURNING id
	`, "CMP"+suffix, "cmp-"+suffix, adminID).Scan(&courseID); err != nil {
		t.Fatalf("insert course: %v", err)
	}
	var scheduleID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO training_schedules (course_id, title, delivery_mode, starts_at, ends_at, status, created_by)
		VALUES ($1, 'Sesi Uji', 'onsite', NOW() - INTERVAL '2 hours', NOW() - INTERVAL '1 hour', 'completed', $2)
		RETURNING id
	`, courseID, adminID).Scan(&scheduleID); err != nil {
		t.Fatalf("insert schedule: %v", err)
	}
	var enrollmentID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO enrollments (user_id, course_id, schedule_id, status, enrolled_by, enrolled_at)
		VALUES ($1, $2, $3, 'active', $4, NOW() - INTERVAL '3 hours') RETURNING id
	`, learnerID, courseID, scheduleID, adminID).Scan(&enrollmentID); err != nil {
		t.Fatalf("insert enrollment: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO schedule_attendances (schedule_id, enrollment_id, course_id, status, marked_by)
		VALUES ($1, $2, $3, 'present', $4)
	`, scheduleID, enrollmentID, courseID, adminID); err != nil {
		t.Fatalf("insert attendance: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM schedule_attendances WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM enrollments WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM training_schedules WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM user_roles WHERE user_id IN ($1, $2)`, adminID, learnerID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id IN ($1, $2)`, adminID, learnerID)
	})

	progressSvc := NewService(pool, nil)
	scheduleSvc := schedule.NewService(pool, nil, progressSvc)

	snap, err := progressSvc.GetCourseProgressSnapshot(ctx, enrollmentID)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if !snap.AttendancePresent || !snap.Eligible || !snap.Completable {
		t.Fatalf("snapshot before cancel = %+v, want attendance+eligible+completable", snap)
	}

	// Archive first: recompute must not complete anyone.
	if _, err := pool.Exec(ctx, `UPDATE courses SET status = 'archived' WHERE id = $1`, courseID); err != nil {
		t.Fatalf("archive course: %v", err)
	}
	err = database.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, _, err := progressSvc.RecomputeCourseTx(ctx, tx, courseID, "127.0.0.1")
		return err
	})
	if err != nil {
		t.Fatalf("recompute archived: %v", err)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM enrollments WHERE id = $1`, enrollmentID).Scan(&status); err != nil {
		t.Fatalf("read enrollment status: %v", err)
	}
	if status != "active" {
		t.Fatalf("archiving completed the enrollment: status = %s, want active", status)
	}

	// Publish again: recompute completes via the valid attendance.
	if _, err := pool.Exec(ctx, `UPDATE courses SET status = 'published' WHERE id = $1`, courseID); err != nil {
		t.Fatalf("publish course: %v", err)
	}
	err = database.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, _, err := progressSvc.RecomputeCourseTx(ctx, tx, courseID, "127.0.0.1")
		return err
	})
	if err != nil {
		t.Fatalf("recompute published: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM enrollments WHERE id = $1`, enrollmentID).Scan(&status); err != nil {
		t.Fatalf("read enrollment status: %v", err)
	}
	if status != "completed" {
		t.Fatalf("status after publish recompute = %s, want completed", status)
	}

	// Drift audit dedupe: cancel the schedule (completed -> cancelled is
	// not a valid transition, so flip it back to ongoing first as a
	// fixture shortcut), then recompute twice; exactly one drift row.
	if _, err := pool.Exec(ctx, `UPDATE training_schedules SET status = 'ongoing' WHERE id = $1`, scheduleID); err != nil {
		t.Fatalf("reset schedule status: %v", err)
	}
	if err := scheduleSvc.UpdateStatus(ctx, adminID, scheduleID, "cancelled", "127.0.0.1"); err != nil {
		t.Fatalf("cancel schedule: %v", err)
	}
	snap, err = progressSvc.GetCourseProgressSnapshot(ctx, enrollmentID)
	if err != nil {
		t.Fatalf("snapshot after cancel: %v", err)
	}
	if snap.AttendancePresent || snap.Eligible {
		t.Fatalf("snapshot after cancel = %+v, want attendance invalidated", snap)
	}
	for i := 0; i < 2; i++ {
		err = database.WithTx(ctx, pool, func(tx pgx.Tx) error {
			_, _, err := progressSvc.RecomputeCourseTx(ctx, tx, courseID, "127.0.0.1")
			return err
		})
		if err != nil {
			t.Fatalf("recompute drift %d: %v", i, err)
		}
	}
	var driftRows int
	if err := pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM audit_logs
		WHERE action = 'enrollment.completion_policy_drift' AND entity_id = $1
	`, enrollmentID).Scan(&driftRows); err != nil {
		t.Fatalf("count drift rows: %v", err)
	}
	if driftRows != 1 {
		t.Fatalf("drift audit rows = %d, want exactly 1 (deduped)", driftRows)
	}
	// Completed enrollment is flagged, never silently downgraded.
	if err := pool.QueryRow(ctx, `SELECT status FROM enrollments WHERE id = $1`, enrollmentID).Scan(&status); err != nil {
		t.Fatalf("read enrollment status: %v", err)
	}
	if status != "completed" {
		t.Fatalf("drifted enrollment status = %s, want completed (flag only)", status)
	}
}
