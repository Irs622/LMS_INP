package course

import (
	"context"
	"fmt"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
)

// A class that already ended must not be offered on the course page, even
// when nobody changed its status from "scheduled".
func TestListOpenSchedulesPreviewSkipsEndedClasses(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, testdb.URL(t))
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	var userID, courseID int64
	if err := pool.QueryRow(ctx, `INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1, 'test-hash', 'Admin Uji', 'internal', 'active', 'PT Uji') RETURNING id`, "prev_"+suffix+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer ccancel()
		_, _ = pool.Exec(cctx, `DELETE FROM training_schedules WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(cctx, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(cctx, `DELETE FROM users WHERE id = $1`, userID)
	}()
	if err := pool.QueryRow(ctx, `INSERT INTO courses (code, slug, title, status, created_by)
		VALUES ($1, $2, 'Kursus Uji', 'published', $3) RETURNING id`, "PREV"+suffix, "prev-"+suffix, userID).Scan(&courseID); err != nil {
		t.Fatalf("insert course: %v", err)
	}
	for title, start := range map[string]time.Time{"Lewat": time.Now().Add(-4 * time.Hour), "Mendatang": time.Now().Add(time.Hour)} {
		if _, err := pool.Exec(ctx, `INSERT INTO training_schedules (course_id, title, delivery_mode, starts_at, ends_at, status, created_by)
			VALUES ($1, $2, 'online', $3, $4, 'scheduled', $5)`, courseID, title, start, start.Add(time.Hour), userID); err != nil {
			t.Fatalf("insert schedule: %v", err)
		}
	}
	got, err := NewService(pool, nil).ListOpenSchedulesPreview(ctx, courseID)
	if err != nil {
		t.Fatalf("ListOpenSchedulesPreview: %v", err)
	}
	if len(got) != 1 || got[0].Title != "Mendatang" {
		t.Fatalf("want only the upcoming class, got %+v", got)
	}
}
