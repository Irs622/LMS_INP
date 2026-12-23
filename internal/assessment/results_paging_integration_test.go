package assessment

import (
	"context"
	"fmt"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
)

// The results screen used to stop silently at 500 attempts.
func TestResultsPagesCoverEveryAttempt(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	const n = 520
	tag := fmt.Sprintf("results%d", time.Now().UnixNano())
	var userID, courseID, assessmentID, enrollmentID int64
	t.Cleanup(func() {
		c := context.Background()
		_, _ = pool.Exec(c, `DELETE FROM assessment_attempts WHERE assessment_id = $1`, assessmentID)
		_, _ = pool.Exec(c, `DELETE FROM assessments WHERE id = $1`, assessmentID)
		_, _ = pool.Exec(c, `DELETE FROM enrollments WHERE id = $1`, enrollmentID)
		_, _ = pool.Exec(c, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(c, `DELETE FROM users WHERE id = $1`, userID)
	})
	insert := func(dst *int64, q string, args ...any) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(dst); err != nil {
			t.Fatalf("setup: %v", err)
		}
	}
	insert(&userID, `INSERT INTO users (email, password_hash, full_name, category, status, organization_name) VALUES ($1 || '@example.test', 'x', 'Uji', 'internal', 'active', 'PT Uji') RETURNING id`, tag)
	insert(&courseID, `INSERT INTO courses (code, slug, title, status) VALUES (upper($1), $1, 'Uji Hasil', 'published') RETURNING id`, tag)
	insert(&assessmentID, `INSERT INTO assessments (course_id, title, time_limit_minutes, max_attempts, passing_score) VALUES ($1, 'Kuis', 30, 3, 70) RETURNING id`, courseID)
	insert(&enrollmentID, `INSERT INTO enrollments (user_id, course_id, status) VALUES ($1, $2, 'active') RETURNING id`, userID, courseID)
	if _, err := pool.Exec(ctx, `
		INSERT INTO assessment_attempts (assessment_id, enrollment_id, course_id, attempt_number, status, score, max_score, percentage, passed, started_at, expires_at, submitted_at)
		SELECT $1, $2, $3, g, 'submitted', 0, 100, 0, FALSE, NOW() - INTERVAL '1 hour', NOW() - INTERVAL '30 minutes', NOW() - INTERVAL '40 minutes'
		FROM generate_series(1, $4::int) g`, assessmentID, enrollmentID, courseID, n); err != nil {
		t.Fatalf("insert attempts: %v", err)
	}

	seen := map[int64]bool{}
	pages := resultsTotalPages(n)
	for page := 1; page <= pages; page++ {
		a, rows, err := NewService(pool, nil).ListResultsForManage(ctx, assessmentID, page)
		if err != nil || a.AttemptCount != n {
			t.Fatalf("page %d: count=%d err=%v", page, a.AttemptCount, err)
		}
		for _, r := range rows {
			seen[r.AttemptID] = true
		}
	}
	if len(seen) != n {
		t.Fatalf("pages covered %d of %d attempts", len(seen), n)
	}
}
