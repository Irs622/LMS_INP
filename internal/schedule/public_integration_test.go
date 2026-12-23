package schedule

import (
	"context"
	"fmt"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
	"inpartner-lms/internal/web"
)

// Visitors may only see upcoming classes of published public courses.
func TestListPublicSchedulesVisibility(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, testdb.URL(t))
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	var userID int64
	if err := pool.QueryRow(ctx, `INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1, 'test-hash', 'Admin Uji', 'internal', 'active', 'PT Uji') RETURNING id`, "pub_"+suffix+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	var courseIDs []int64
	defer func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer ccancel()
		_, _ = pool.Exec(cctx, `DELETE FROM training_schedules WHERE course_id = ANY($1)`, courseIDs)
		_, _ = pool.Exec(cctx, `DELETE FROM courses WHERE id = ANY($1)`, courseIDs)
		_, _ = pool.Exec(cctx, `DELETE FROM users WHERE id = $1`, userID)
	}()

	soon := time.Now().Add(time.Hour)
	add := func(name, courseStatus, audience, schedStatus string, start time.Time) {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `INSERT INTO courses (code, slug, title, status, audience, created_by)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, name+suffix, name+"-"+suffix, name+suffix, courseStatus, audience, userID).Scan(&id); err != nil {
			t.Fatalf("insert course %s: %v", name, err)
		}
		courseIDs = append(courseIDs, id)
		if _, err := pool.Exec(ctx, `INSERT INTO training_schedules (course_id, title, delivery_mode, location_or_link, starts_at, ends_at, capacity, status, created_by)
			VALUES ($1, 'Sesi', 'online', 'https://rapat.example.test/rahasia', $2, $3, 5, $4, $5)`, id, start, start.Add(time.Hour), schedStatus, userID); err != nil {
			t.Fatalf("insert schedule %s: %v", name, err)
		}
	}
	add("terbuka", "published", "all", "scheduled", soon)
	add("internal", "published", "internal_only", "scheduled", soon)
	add("draf", "draft", "all", "scheduled", soon)
	add("batal", "published", "all", "cancelled", soon)
	add("lewat", "published", "all", "scheduled", time.Now().Add(-3*time.Hour))

	svc := NewService(pool, time.UTC, nil)
	visible := func(viewer *web.Principal) map[string]web.PublicSchedule {
		t.Helper()
		items, err := svc.ListPublicSchedules(ctx, viewer, 60)
		if err != nil {
			t.Fatalf("ListPublicSchedules: %v", err)
		}
		out := map[string]web.PublicSchedule{}
		for _, it := range items {
			out[it.CourseTitle] = it
		}
		return out
	}
	guest := visible(nil)
	if got := guest["terbuka"+suffix]; got.SeatLabel != "5 kursi tersisa" || got.Href != "/courses/terbuka-"+suffix {
		t.Errorf("public class missing or wrong: %+v", got)
	}
	for _, hidden := range []string{"internal", "draf", "batal", "lewat"} {
		if _, ok := guest[hidden+suffix]; ok {
			t.Errorf("visitors must not see the %q class", hidden)
		}
	}
	if _, ok := visible(&web.Principal{UserID: userID, Category: "external"})["internal"+suffix]; ok {
		t.Error("external participants must not see internal classes")
	}
	if got, ok := visible(&web.Principal{UserID: userID, Category: "internal"})["internal"+suffix]; !ok || !got.Internal {
		t.Error("employees should see internal classes, marked as internal")
	}
}
