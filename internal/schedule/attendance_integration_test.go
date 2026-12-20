package schedule

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/database"

	"github.com/jackc/pgx/v5"
)

// Regression tests for attendance validation: cancelled and future schedules
// reject marking, an enrollment bound to another schedule cannot be marked,
// and corrections after completion re-evaluate course completion.
//
// They only run against an explicitly configured test database whose name
// ends in "_test" (TEST_DATABASE_URL); otherwise they skip.

type recordingEvaluator struct {
	calls int
}

func (r *recordingEvaluator) EvaluateCompletionTx(ctx context.Context, tx pgx.Tx, enrollmentID int64, ip string) error {
	r.calls++
	return nil
}

func (r *recordingEvaluator) AfterCompletionCommit(ctx context.Context) {}

func TestMarkAttendance_ValidationAndCorrection(t *testing.T) {
	dbURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping attendance integration test")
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

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	var actorID, learnerID, courseID int64
	mustScan := func(q string, args []any, dest ...any) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(dest...); err != nil {
			t.Fatalf("setup query %q: %v", q, err)
		}
	}
	mustScan(`INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1, 'test-hash', 'Admin Uji', 'internal', 'active', 'PT Uji') RETURNING id`,
		[]any{"att_actor_" + suffix + "@example.test"}, &actorID)
	mustScan(`INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1, 'test-hash', 'Peserta Uji', 'internal', 'active', 'PT Uji') RETURNING id`,
		[]any{"att_learner_" + suffix + "@example.test"}, &learnerID)
	mustScan(`INSERT INTO courses (code, slug, title, status, created_by)
		VALUES ($1, $2, 'Kursus Absensi Uji', 'published', $3) RETURNING id`,
		[]any{"ATT" + suffix, "att-" + suffix, actorID}, &courseID)

	mkSchedule := func(title, status string, startsAt time.Time) int64 {
		t.Helper()
		var id int64
		mustScan(`INSERT INTO training_schedules (course_id, title, delivery_mode, starts_at, ends_at, status, created_by)
			VALUES ($1, $2, 'online', $3, $4, $5, $6) RETURNING id`,
			[]any{courseID, title, startsAt, startsAt.Add(time.Hour), status, actorID}, &id)
		return id
	}
	past := time.Now().Add(-2 * time.Hour)
	completedID := mkSchedule("Selesai", "completed", past)
	otherID := mkSchedule("Lain", "completed", past)
	cancelledID := mkSchedule("Batal", "cancelled", past)
	futureID := mkSchedule("Depan", "scheduled", time.Now().Add(24*time.Hour))

	var enrollmentID int64
	mustScan(`INSERT INTO enrollments (user_id, course_id, schedule_id, status, enrolled_by)
		VALUES ($1, $2, $3, 'active', $4) RETURNING id`,
		[]any{learnerID, courseID, completedID, actorID}, &enrollmentID)

	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM schedule_attendances WHERE enrollment_id = $1`, enrollmentID)
		_, _ = pool.Exec(ctx, `DELETE FROM audit_logs WHERE actor_user_id = $1`, actorID)
		_, _ = pool.Exec(ctx, `DELETE FROM enrollments WHERE id = $1`, enrollmentID)
		_, _ = pool.Exec(ctx, `DELETE FROM training_schedules WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id IN ($1, $2)`, actorID, learnerID)
	})

	eval := &recordingEvaluator{}
	svc := NewService(pool, nil)
	svc.SetCompletionEvaluator(eval)

	if err := svc.MarkAttendance(ctx, actorID, cancelledID, enrollmentID, "present", "", "127.0.0.1"); !errors.Is(err, ErrCancelled) {
		t.Fatalf("cancelled schedule: got %v, want ErrCancelled", err)
	}
	if err := svc.MarkAttendance(ctx, actorID, futureID, enrollmentID, "present", "", "127.0.0.1"); !errors.Is(err, ErrValidation) {
		t.Fatalf("future schedule: got %v, want ErrValidation", err)
	}
	if err := svc.MarkAttendance(ctx, actorID, otherID, enrollmentID, "present", "", "127.0.0.1"); !errors.Is(err, ErrValidation) {
		t.Fatalf("mismatched schedule: got %v, want ErrValidation", err)
	}
	if eval.calls != 0 {
		t.Fatalf("rejected markings must not evaluate completion, got %d calls", eval.calls)
	}

	// Marking on the bound, completed schedule works and evaluates completion.
	if err := svc.MarkAttendance(ctx, actorID, completedID, enrollmentID, "present", "", "127.0.0.1"); err != nil {
		t.Fatalf("mark present on completed schedule: %v", err)
	}
	// Correction away from present also re-evaluates.
	if err := svc.MarkAttendance(ctx, actorID, completedID, enrollmentID, "absent", "koreksi", "127.0.0.1"); err != nil {
		t.Fatalf("correct attendance after completion: %v", err)
	}
	if eval.calls != 2 {
		t.Fatalf("expected completion re-evaluation on mark and correction, got %d calls", eval.calls)
	}
	var attStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM schedule_attendances WHERE schedule_id = $1 AND enrollment_id = $2`,
		completedID, enrollmentID).Scan(&attStatus); err != nil || attStatus != "absent" {
		t.Fatalf("expected corrected status absent, got %q err=%v", attStatus, err)
	}
}
