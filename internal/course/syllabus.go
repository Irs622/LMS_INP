package course

import (
	"context"
	"fmt"
)

// GetPublicSyllabus returns published modules and published lesson summaries for the course catalog detail page.
func (s *Service) GetPublicSyllabus(ctx context.Context, courseID int64) ([]CatalogSyllabusModule, error) {
	const modQ = `
		SELECT id, title
		FROM course_modules
		WHERE course_id = $1 AND is_published = TRUE
		ORDER BY sort_order ASC, id ASC
	`
	rows, err := s.pool.Query(ctx, modQ, courseID)
	if err != nil {
		return nil, fmt.Errorf("list public syllabus modules: %w", err)
	}
	defer rows.Close()

	var mods []CatalogSyllabusModule
	modIdx := make(map[int64]int)
	for rows.Next() {
		var m CatalogSyllabusModule
		if err := rows.Scan(&m.ID, &m.Title); err != nil {
			return nil, fmt.Errorf("scan syllabus module: %w", err)
		}
		modIdx[m.ID] = len(mods)
		mods = append(mods, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(mods) == 0 {
		return mods, nil
	}

	const lesQ = `
		SELECT l.id, l.module_id, l.title, l.content_type, l.is_mandatory
		FROM lessons l
		JOIN course_modules cm ON cm.id = l.module_id
		WHERE cm.course_id = $1 AND cm.is_published = TRUE AND l.is_published = TRUE
		ORDER BY l.sort_order ASC, l.id ASC
	`
	lRows, err := s.pool.Query(ctx, lesQ, courseID)
	if err != nil {
		return nil, fmt.Errorf("list public syllabus lessons: %w", err)
	}
	defer lRows.Close()

	for lRows.Next() {
		var (
			les   CatalogSyllabusLesson
			modID int64
		)
		if err := lRows.Scan(&les.ID, &modID, &les.Title, &les.ContentType, &les.IsMandatory); err != nil {
			return nil, fmt.Errorf("scan syllabus lesson: %w", err)
		}
		if idx, ok := modIdx[modID]; ok {
			mods[idx].Lessons = append(mods[idx].Lessons, les)
		}
	}
	return mods, lRows.Err()
}

// ListOpenSchedulesPreview returns scheduled/ongoing cohorts for courseID that
// have not ended yet, whatever their stored status still says.
func (s *Service) ListOpenSchedulesPreview(ctx context.Context, courseID int64) ([]CatalogSchedulePreview, error) {
	const q = `
		SELECT ts.id, ts.title, ts.delivery_mode, ts.starts_at, ts.ends_at, ts.capacity,
		       COUNT(e.id) FILTER (WHERE e.status = 'active')::int AS enrolled_count
		FROM training_schedules ts
		LEFT JOIN enrollments e ON e.schedule_id = ts.id
		WHERE ts.course_id = $1 AND ts.status IN ('scheduled', 'ongoing') AND ts.ends_at > NOW()
		GROUP BY ts.id
		ORDER BY ts.starts_at ASC
	`
	rows, err := s.pool.Query(ctx, q, courseID)
	if err != nil {
		return nil, fmt.Errorf("list open schedules preview: %w", err)
	}
	defer rows.Close()

	var list []CatalogSchedulePreview
	for rows.Next() {
		var item CatalogSchedulePreview
		if err := rows.Scan(&item.ID, &item.Title, &item.DeliveryMode, &item.StartsAt, &item.EndsAt, &item.Capacity, &item.EnrolledCount); err != nil {
			return nil, fmt.Errorf("scan schedule preview: %w", err)
		}
		list = append(list, item)
	}
	return list, rows.Err()
}
