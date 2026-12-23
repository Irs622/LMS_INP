package enrollment

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/schedule"
	"inpartner-lms/internal/testdb"
)

// Lists used to stop silently at 500 rows, leaving the remaining participants
// impossible to enroll or mark.
func TestParticipantsBeyond500AreReachable(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	const n = 520
	tag := fmt.Sprintf("paging%d", time.Now().UnixNano())
	var courseID, scheduleID int64
	t.Cleanup(func() {
		c := context.Background()
		_, _ = pool.Exec(c, `DELETE FROM enrollments WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(c, `DELETE FROM training_schedules WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(c, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(c, `DELETE FROM users WHERE email LIKE $1`, tag+"%")
	})
	if _, err := pool.Exec(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		SELECT $1 || '_' || lpad(g::text, 4, '0') || '@example.test', 'x', 'Peserta Sama', 'internal', 'active', 'PT Uji'
		FROM generate_series(1, $2::int) g`, tag, n); err != nil {
		t.Fatalf("insert users: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO courses (code, slug, title, status) VALUES (upper($1), $1, 'Uji Paging', 'published') RETURNING id`, tag).Scan(&courseID); err != nil {
		t.Fatalf("insert course: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO training_schedules (course_id, title, delivery_mode, starts_at, ends_at, status)
		VALUES ($1, 'Sesi', 'online', NOW() - INTERVAL '1 hour', NOW() + INTERVAL '1 hour', 'ongoing') RETURNING id`, courseID).Scan(&scheduleID); err != nil {
		t.Fatalf("insert schedule: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO enrollments (user_id, course_id, status) SELECT id, $2, 'active' FROM users WHERE email LIKE $1`, tag+"%", courseID); err != nil {
		t.Fatalf("insert enrollments: %v", err)
	}

	svc := NewService(pool)
	all, truncated, err := svc.ListActiveUsersMinimal(ctx, tag)
	if err != nil || len(all) != activeUserOptionLimit || !truncated {
		t.Fatalf("broad search: len=%d truncated=%v err=%v", len(all), truncated, err)
	}
	last := strings.ToUpper(fmt.Sprintf("%s_%04d", tag, n))
	one, truncated, err := svc.ListActiveUsersMinimal(ctx, last)
	if err != nil || len(one) != 1 || truncated {
		t.Fatalf("search for last user: len=%d truncated=%v err=%v", len(one), truncated, err)
	}

	schedSvc := schedule.NewService(pool, time.UTC, nil)
	seen := map[int64]bool{}
	for page := 1; page <= 3; page++ {
		_, rows, total, err := schedSvc.ListAttendanceForSchedule(ctx, scheduleID, page)
		if err != nil || total != n {
			t.Fatalf("attendance page %d: total=%d err=%v", page, total, err)
		}
		for _, r := range rows {
			seen[r.EnrollmentID] = true
		}
	}
	if len(seen) != n {
		t.Fatalf("attendance pages covered %d of %d participants", len(seen), n)
	}
}
