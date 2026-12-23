package schedule

import (
	"context"
	"fmt"

	"inpartner-lms/internal/web"
)

// ListPublicSchedules returns upcoming classes of published courses for the
// public schedule page. Internal courses only appear for viewers who may see
// them in the catalog, and the location or meeting link is never selected.
func (s *Service) ListPublicSchedules(ctx context.Context, viewer *web.Principal, limit int) ([]web.PublicSchedule, error) {
	if limit < 1 || limit > 60 {
		limit = 60
	}
	rows, err := s.pool.Query(ctx, `
		SELECT c.title, c.slug, c.audience, ts.title, ts.delivery_mode, ts.starts_at, ts.ends_at, ts.capacity,
		       (SELECT COUNT(*)::int FROM enrollments e WHERE e.schedule_id = ts.id AND e.status = 'active')
		FROM training_schedules ts
		JOIN courses c ON c.id = ts.course_id
		WHERE c.status = 'published'
		  AND ($1::bool OR c.audience = 'all')
		  AND ts.status IN ('scheduled', 'ongoing')
		  AND ts.ends_at > NOW()
		ORDER BY ts.starts_at ASC, ts.id ASC
		LIMIT $2
	`, viewer.ViewerCategory() == "internal", limit)
	if err != nil {
		return nil, fmt.Errorf("list public schedules: %w", err)
	}
	defer rows.Close()

	var out []web.PublicSchedule
	for rows.Next() {
		var item web.PublicSchedule
		var slug, audience string
		var capacity *int
		var enrolled int
		if err := rows.Scan(&item.CourseTitle, &slug, &audience, &item.Title, &item.DeliveryMode, &item.StartsAt, &item.EndsAt, &capacity, &enrolled); err != nil {
			return nil, fmt.Errorf("scan public schedule: %w", err)
		}
		item.Href = "/courses/" + slug
		item.Internal = audience == "internal_only"
		if capacity != nil {
			item.SeatLabel = "Kelas penuh"
			if left := *capacity - enrolled; left > 0 {
				item.SeatLabel = fmt.Sprintf("%d kursi tersisa", left)
			}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
