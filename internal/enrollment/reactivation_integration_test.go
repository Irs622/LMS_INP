package enrollment

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
)

// Regression test: reactivating a dropped enrollment must pass the same
// eligibility checks as a fresh enrollment (capacity, audience, course and
// schedule status) instead of bypassing them.
//
// It only runs against an explicitly configured test database whose name
// ends in "_test" (TEST_DATABASE_URL); otherwise it skips.
func TestUpdateStatus_ReactivationValidatesEligibility(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	mkUser := func(prefix, category string) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
			VALUES ($1, 'test-hash', 'Pengguna Uji', $2, 'active', 'PT Uji') RETURNING id
		`, prefix+"_"+suffix+"@example.test", category).Scan(&id); err != nil {
			t.Fatalf("insert user %s: %v", prefix, err)
		}
		return id
	}
	actorID := mkUser("react_actor", "internal")
	// Service mutations enforce CanManageCourse/admin for every actor
	// (Batch 4): the fixture actor needs a real admin role.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1, id FROM roles WHERE code = 'learning_admin'
		ON CONFLICT DO NOTHING
	`, actorID); err != nil {
		t.Fatalf("grant actor learning_admin: %v", err)
	}

	learnerID := mkUser("react_learner", "external")
	otherID := mkUser("react_other", "internal")

	var courseID, scheduleID, enrollmentID, otherEnrollmentID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO courses (code, slug, title, status, audience, created_by)
		VALUES ($1, $2, 'Kursus Reaktivasi Uji', 'published', 'all', $3) RETURNING id
	`, "REACT"+suffix, "react-"+suffix, actorID).Scan(&courseID); err != nil {
		t.Fatalf("insert course: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO training_schedules (course_id, title, delivery_mode, starts_at, ends_at, capacity, status, created_by)
		VALUES ($1, 'Jadwal Uji', 'online', NOW() + INTERVAL '1 day', NOW() + INTERVAL '1 day 1 hour', 1, 'scheduled', $2)
		RETURNING id
	`, courseID, actorID).Scan(&scheduleID); err != nil {
		t.Fatalf("insert schedule: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO enrollments (user_id, course_id, schedule_id, status, enrolled_by)
		VALUES ($1, $2, $3, 'dropped', $4) RETURNING id
	`, learnerID, courseID, scheduleID, actorID).Scan(&enrollmentID); err != nil {
		t.Fatalf("insert dropped enrollment: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO enrollments (user_id, course_id, schedule_id, status, enrolled_by)
		VALUES ($1, $2, $3, 'active', $4) RETURNING id
	`, otherID, courseID, scheduleID, actorID).Scan(&otherEnrollmentID); err != nil {
		t.Fatalf("insert filler enrollment: %v", err)
	}
	t.Cleanup(func() {
		// audit_logs is append-only (migration 00010): rows stay; actor nullifies via FK on user delete.
		_, _ = pool.Exec(ctx, `DELETE FROM enrollments WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM training_schedules WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id IN ($1, $2, $3)`, actorID, learnerID, otherID)
	})

	svc := NewService(pool)
	reactivate := func() error {
		return svc.UpdateStatus(ctx, actorID, enrollmentID, "active", "127.0.0.1")
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("setup exec %q: %v", q, err)
		}
	}

	// Capacity 1 already taken by the other active enrollment.
	if err := reactivate(); !errors.Is(err, ErrScheduleFull) {
		t.Fatalf("full schedule: got %v, want ErrScheduleFull", err)
	}
	exec(`UPDATE enrollments SET status = 'dropped' WHERE id = $1`, otherEnrollmentID)

	// External learner, course switched to internal_only after enrollment.
	exec(`UPDATE courses SET audience = 'internal_only' WHERE id = $1`, courseID)
	if err := reactivate(); !errors.Is(err, ErrAudienceForbidden) {
		t.Fatalf("internal_only audience: got %v, want ErrAudienceForbidden", err)
	}
	exec(`UPDATE courses SET audience = 'all' WHERE id = $1`, courseID)

	// Archived course.
	exec(`UPDATE courses SET status = 'archived' WHERE id = $1`, courseID)
	if err := reactivate(); !errors.Is(err, ErrCourseNotPublished) {
		t.Fatalf("archived course: got %v, want ErrCourseNotPublished", err)
	}
	exec(`UPDATE courses SET status = 'published' WHERE id = $1`, courseID)

	// Cancelled bound schedule: reactivation unbinds the dead schedule
	// and reactivates at course level instead of failing forever
	// (analisis ketiga: jadwal terikat mati), and enrolled_at restarts.
	exec(`UPDATE enrollments SET enrolled_at = NOW() - INTERVAL '30 days' WHERE id = $1`, enrollmentID)
	exec(`UPDATE training_schedules SET status = 'cancelled' WHERE id = $1`, scheduleID)
	if err := reactivate(); err != nil {
		t.Fatalf("cancelled schedule reactivation (unbind): %v", err)
	}
	var status string
	var boundSchedule *int64
	var enrolledAgeSeconds float64
	if err := pool.QueryRow(ctx, `
		SELECT status, schedule_id, EXTRACT(EPOCH FROM (NOW() - enrolled_at))
		FROM enrollments WHERE id = $1
	`, enrollmentID).Scan(&status, &boundSchedule, &enrolledAgeSeconds); err != nil {
		t.Fatalf("read reactivated enrollment: %v", err)
	}
	if status != "active" || boundSchedule != nil {
		t.Fatalf("expected active+unbound after reactivation, got status=%q schedule=%v", status, boundSchedule)
	}
	if enrolledAgeSeconds > 60 {
		t.Fatalf("enrolled_at not refreshed on reactivation: age %.0fs", enrolledAgeSeconds)
	}
}
