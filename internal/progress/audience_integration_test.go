package progress

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/assessment"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/enrollment"
)

// Regression test: an internal_only course stays closed to an enrolled
// external learner across course lists, progress, and assessments, while an
// enrolled internal learner keeps access.
//
// It only runs against an explicitly configured test database whose name
// ends in "_test" (TEST_DATABASE_URL); otherwise it skips.
func TestInternalOnlyAudienceReenforcedAfterEnrollment(t *testing.T) {
	dbURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping audience integration test")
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
	actorID := mkUser("aud_actor", "internal")
	externalID := mkUser("aud_external", "external")
	internalID := mkUser("aud_internal", "internal")

	var courseID, moduleID, lessonID, assessmentID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO courses (code, slug, title, status, audience, created_by)
		VALUES ($1, $2, 'Kursus Internal Uji', 'published', 'internal_only', $3) RETURNING id
	`, "AUD"+suffix, "aud-"+suffix, actorID).Scan(&courseID); err != nil {
		t.Fatalf("insert course: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO course_modules (course_id, title, sort_order, is_published)
		VALUES ($1, 'Modul Uji', 1, TRUE) RETURNING id
	`, courseID).Scan(&moduleID); err != nil {
		t.Fatalf("insert module: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO lessons (module_id, title, content_type, sort_order, is_mandatory, is_published)
		VALUES ($1, 'Pelajaran Uji', 'article', 1, TRUE, TRUE) RETURNING id
	`, moduleID).Scan(&lessonID); err != nil {
		t.Fatalf("insert lesson: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO assessments (course_id, title, is_required, time_limit_minutes, max_attempts, passing_score, is_published)
		VALUES ($1, 'Asesmen Internal Uji', TRUE, 30, 2, 70, TRUE) RETURNING id
	`, courseID).Scan(&assessmentID); err != nil {
		t.Fatalf("insert assessment: %v", err)
	}
	enroll := func(userID int64) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO enrollments (user_id, course_id, status, enrolled_by)
			VALUES ($1, $2, 'active', $3) RETURNING id
		`, userID, courseID, actorID).Scan(&id); err != nil {
			t.Fatalf("insert enrollment: %v", err)
		}
		return id
	}
	externalEnrollmentID := enroll(externalID)
	enroll(internalID)

	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM lesson_progress WHERE enrollment_id IN (SELECT id FROM enrollments WHERE course_id = $1)`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM audit_logs WHERE actor_user_id IN ($1, $2, $3)`, actorID, externalID, internalID)
		_, _ = pool.Exec(ctx, `DELETE FROM assessments WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM enrollments WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM lessons WHERE module_id = $1`, moduleID)
		_, _ = pool.Exec(ctx, `DELETE FROM course_modules WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id IN ($1, $2, $3)`, actorID, externalID, internalID)
	})

	enrollSvc := enrollment.NewService(pool)
	progressSvc := NewService(pool)
	assessmentSvc := assessment.NewService(pool, nil)

	// External learner: enrolled, but the internal-only course is closed.
	cards, err := enrollSvc.ListLearnerCourses(ctx, externalID)
	if err != nil {
		t.Fatalf("list external courses: %v", err)
	}
	if len(cards) != 0 {
		t.Fatalf("external learner must not see internal-only course, got %d cards", len(cards))
	}
	progressList, err := progressSvc.ListLearnerProgress(ctx, externalID)
	if err != nil {
		t.Fatalf("list external progress: %v", err)
	}
	if len(progressList) != 0 {
		t.Fatalf("external learner must not see internal-only progress, got %d entries", len(progressList))
	}
	if err := progressSvc.RecordLessonVisit(ctx, externalEnrollmentID, courseID, lessonID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("external lesson visit: got %v, want ErrNotFound", err)
	}
	if _, _, err := progressSvc.MarkLessonCompleted(ctx, externalID, courseID, lessonID, "127.0.0.1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("external lesson completion: got %v, want ErrNotFound", err)
	}
	if _, err := assessmentSvc.GetOverviewForLearner(ctx, externalID, courseID, assessmentID); !errors.Is(err, assessment.ErrForbidden) {
		t.Fatalf("external assessment overview: got %v, want ErrForbidden", err)
	}
	if _, err := assessmentSvc.StartAttempt(ctx, externalID, courseID, assessmentID, "127.0.0.1"); !errors.Is(err, assessment.ErrForbidden) {
		t.Fatalf("external assessment start: got %v, want ErrForbidden", err)
	}

	// Internal learner keeps full access.
	cards, err = enrollSvc.ListLearnerCourses(ctx, internalID)
	if err != nil {
		t.Fatalf("list internal courses: %v", err)
	}
	if len(cards) != 1 {
		t.Fatalf("internal learner must see the course, got %d cards", len(cards))
	}
	if _, err := assessmentSvc.GetOverviewForLearner(ctx, internalID, courseID, assessmentID); err != nil {
		t.Fatalf("internal assessment overview: %v", err)
	}
	if _, _, err := progressSvc.MarkLessonCompleted(ctx, internalID, courseID, lessonID, "127.0.0.1"); err != nil {
		t.Fatalf("internal lesson completion: %v", err)
	}
}
