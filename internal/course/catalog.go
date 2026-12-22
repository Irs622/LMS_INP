package course

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"inpartner-lms/internal/validate"
	"inpartner-lms/internal/web"
	"strings"
	"time"
)

var fallbackCourseImages = [...]string{
	"/static/img/course-meal.jpg",
	"/static/img/course-ai.jpg",
	"/static/img/course-finance.jpg",
	"/static/img/course-operations.jpg",
	"/static/img/course-presentation.jpg",
}

// ListLandingCourses loads published courses with lesson counts, instructors, and remaining schedule seats for the landing showcase.
func (s *Service) ListLandingCourses(ctx context.Context, viewer *web.Principal, limit int) ([]web.LandingCourse, error) {
	if limit <= 0 {
		limit = 8
	}
	if limit > 20 {
		limit = 20
	}

	includeInternal := viewer.ViewerCategory() == "internal"
	var viewerID int64
	if viewer != nil {
		viewerID = viewer.UserID
	}
	// External users who are instructors can see internal_only courses they
	// are explicitly assigned to; bypass the shared audience cache so those
	// rows can never leak to anonymous or regular external viewers.
	cacheable := includeInternal || viewer == nil || !viewer.HasRole(web.RoleInstructor)
	cacheKey := fmt.Sprintf("%t/%d", includeInternal, limit)
	if cacheable {
		now := s.now()
		s.landingMu.RLock()
		if entry, ok := s.landingCache[cacheKey]; ok && now.Before(entry.expires) {
			items := entry.items
			err := entry.err
			s.landingMu.RUnlock()
			return cloneLandingCourses(items), err
		}
		stale := s.landingCache[cacheKey].items
		s.landingMu.RUnlock()

		items, err := s.queryLandingCourses(ctx, includeInternal, viewerID, limit)
		if err != nil {
			fallback := cloneLandingCourses(stale)
			s.landingMu.Lock()
			if s.landingCache == nil {
				s.landingCache = make(map[string]landingCacheEntry)
			}
			s.landingCache[cacheKey] = landingCacheEntry{
				items:   fallback,
				err:     err,
				expires: s.now().Add(landingErrorCacheTTL),
			}
			s.landingMu.Unlock()
			return cloneLandingCourses(fallback), err
		}
		s.landingMu.Lock()
		if s.landingCache == nil {
			s.landingCache = make(map[string]landingCacheEntry)
		}
		s.landingCache[cacheKey] = landingCacheEntry{
			items:   cloneLandingCourses(items),
			expires: s.now().Add(landingCacheTTL),
		}
		s.landingMu.Unlock()
		return items, nil
	}

	return s.queryLandingCourses(ctx, includeInternal, viewerID, limit)
}

func cloneLandingCourses(in []web.LandingCourse) []web.LandingCourse {
	if len(in) == 0 {
		return nil
	}
	out := make([]web.LandingCourse, len(in))
	copy(out, in)
	return out
}

func (s *Service) queryLandingCourses(ctx context.Context, includeInternal bool, viewerID int64, limit int) ([]web.LandingCourse, error) {

	const q = `
		SELECT
			c.id,
			c.code,
			c.slug,
			c.title,
			c.summary,
			COALESCE(c.thumbnail_storage_key, ''),
			c.audience,
			COALESCE((
				SELECT COUNT(*)::int
				FROM lessons l
				JOIN course_modules m ON m.id = l.module_id
				WHERE m.course_id = c.id AND m.is_published = TRUE AND l.is_published = TRUE
			), 0) AS lesson_count,
			COALESCE((
				SELECT STRING_AGG(u.full_name, ', ' ORDER BY u.full_name)
				FROM course_instructors ci
				JOIN users u ON u.id = ci.user_id AND u.status = 'active'
				JOIN user_roles ur ON ur.user_id = ci.user_id
				JOIN roles r ON r.id = ur.role_id AND r.code = 'instructor'
				WHERE ci.course_id = c.id
			), '') AS instructors,
			COALESCE(sched.open_schedules, 0)::int,
			COALESCE(sched.capped_schedules, 0)::int,
			COALESCE(sched.remaining_seats, 0)::int
		FROM courses c
		LEFT JOIN LATERAL (
			SELECT
				COUNT(*)::int AS open_schedules,
				COUNT(*) FILTER (WHERE ts.capacity IS NOT NULL)::int AS capped_schedules,
				COALESCE(SUM(GREATEST(ts.capacity - COALESCE(ec.enrolled_cnt, 0), 0)) FILTER (WHERE ts.capacity IS NOT NULL), 0)::int AS remaining_seats
			FROM training_schedules ts
			LEFT JOIN LATERAL (
				SELECT COUNT(*)::int AS enrolled_cnt
				FROM enrollments e
				WHERE e.schedule_id = ts.id AND e.status = 'active'
			) ec ON TRUE
			WHERE ts.course_id = c.id
			  AND ts.status IN ('scheduled', 'ongoing')
			  AND ts.ends_at > NOW()
		) sched ON TRUE
		WHERE c.status = 'published'
		  AND ($1::bool OR c.audience = 'all' OR EXISTS (SELECT 1 FROM course_instructors ci JOIN user_roles ur2 ON ur2.user_id = ci.user_id JOIN roles r2 ON r2.id = ur2.role_id AND r2.code = 'instructor' WHERE ci.course_id = c.id AND ci.user_id = $3))
		ORDER BY c.updated_at DESC, c.id DESC
		LIMIT $2
	`

	rows, err := s.pool.Query(ctx, q, includeInternal, limit, viewerID)
	if err != nil {
		return nil, fmt.Errorf("list landing courses: %w", err)
	}
	defer rows.Close()

	var items []web.LandingCourse
	for rows.Next() {
		var (
			id              int64
			code            string
			slug            string
			title           string
			summary         string
			thumbnailKey    string
			audience        string
			lessonCount     int
			instructors     string
			openSchedules   int
			cappedSchedules int
			remainingSeats  int
		)
		if err := rows.Scan(
			&id, &code, &slug, &title, &summary, &thumbnailKey, &audience,
			&lessonCount, &instructors, &openSchedules, &cappedSchedules, &remainingSeats,
		); err != nil {
			return nil, fmt.Errorf("scan landing course: %w", err)
		}

		accessKey := "public"
		accessLabel := "Publik"
		if audience == "internal_only" {
			accessKey = "internal"
			accessLabel = "Internal"
		}
		category, durationLabel, hasSeatCap, remainingSeats, seatLabel, cleanSummary, cleanInstructor, imageURL, imageSrcSet := formatCourseShowcaseMeta(id, code, summary, thumbnailKey, lessonCount, instructors, openSchedules, cappedSchedules, remainingSeats)

		items = append(items, web.LandingCourse{
			ID:             slug,
			ShortTitle:     title,
			FullTitle:      title,
			Category:       category,
			AccessLabel:    accessLabel,
			AccessKey:      accessKey,
			DurationSort:   lessonCount,
			DurationLabel:  durationLabel,
			RemainingSeats: remainingSeats,
			HasSeatCap:     hasSeatCap,
			SeatLabel:      seatLabel,
			Summary:        cleanSummary,
			Instructor:     cleanInstructor,
			ImageURL:       imageURL,
			ImageSrcSet:    imageSrcSet,
			Href:           "/courses/" + slug,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate landing courses: %w", err)
	}
	return items, nil
}

// ListCatalogCards loads published courses with lesson counts, instructors, remaining seats, topics, and counts.
//
// Cost shape: topics are cached for a minute per viewer scope, the
// counts query only computes seat laterals for the filtered audience,
// and instructor name aggregation runs only for the page being
// returned, not every filtered course. Infinite scroll (CardsOnly)
// skips topics/counts entirely and continues by keyset cursor instead
// of OFFSET, so concurrent updates cannot duplicate or skip cards.
func (s *Service) ListCatalogCards(ctx context.Context, viewer *web.Principal, f CatalogFilter) (CatalogResult, error) {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize <= 0 || f.PageSize > 50 {
		f.PageSize = 12
	}

	includeInternal := viewer.ViewerCategory() == "internal"
	var viewerID int64
	if viewer != nil {
		viewerID = viewer.UserID
	}
	searchLike := validate.LikePattern(f.Search)
	topicFilter := strings.TrimSpace(f.Topic)

	audienceFilter := ""
	switch strings.ToLower(strings.TrimSpace(f.Audience)) {
	case "public":
		audienceFilter = "public"
	case "internal":
		// Assigned external instructors may filter to internal courses;
		// the SQL predicate still scopes them to their own courses.
		if includeInternal || viewer.IsInstructor() {
			audienceFilter = "internal"
		}
	}

	sortBy := strings.ToLower(strings.TrimSpace(f.Sort))
	switch sortBy {
	case "lessons_desc", "seats_desc", "title_asc":
	default:
		sortBy = "recommended"
	}
	orderClause := catalogOrderClause(sortBy)
	cursor, hasCursor := decodeCatalogCursor(f.Cursor, sortBy)

	res := CatalogResult{
		CanSeeInternal: includeInternal || viewer.IsInstructor(),
	}

	if !f.CardsOnly {
		topics, err := s.catalogTopics(ctx, includeInternal, viewerID)
		if err != nil {
			return CatalogResult{}, err
		}
		res.Topics = topics

		const countsQ = `
			SELECT
				COUNT(*)::int AS total_all,
				COUNT(*) FILTER (WHERE c.audience = 'all')::int AS total_public,
				COUNT(*) FILTER (WHERE c.audience = 'internal_only' AND ($1::bool OR EXISTS (SELECT 1 FROM course_instructors ci JOIN user_roles ur2 ON ur2.user_id = ci.user_id JOIN roles r2 ON r2.id = ur2.role_id AND r2.code = 'instructor' WHERE ci.course_id = c.id AND ci.user_id = $5)))::int AS total_internal,
				COUNT(*) FILTER (
					WHERE $3 = ''
					   OR ($3 = 'public' AND c.audience = 'all')
					   OR ($3 = 'internal' AND c.audience = 'internal_only')
				)::int AS total_filtered,
				COALESCE(SUM(COALESCE(sched.remaining_seats, 0)) FILTER (
					WHERE $3 = ''
					   OR ($3 = 'public' AND c.audience = 'all')
					   OR ($3 = 'internal' AND c.audience = 'internal_only')
				), 0)::int AS total_seats,
				COALESCE(BOOL_OR(COALESCE(sched.capped_schedules, 0) > 0) FILTER (
					WHERE $3 = ''
					   OR ($3 = 'public' AND c.audience = 'all')
					   OR ($3 = 'internal' AND c.audience = 'internal_only')
				), FALSE) AS has_any_seat_cap
			FROM courses c
			LEFT JOIN LATERAL (
				SELECT
					COUNT(*) FILTER (WHERE ts.capacity IS NOT NULL)::int AS capped_schedules,
					COALESCE(SUM(GREATEST(ts.capacity - COALESCE(ec.enrolled_cnt, 0), 0)) FILTER (WHERE ts.capacity IS NOT NULL), 0)::int AS remaining_seats
				FROM training_schedules ts
				LEFT JOIN LATERAL (
					SELECT COUNT(*)::int AS enrolled_cnt
					FROM enrollments e
					WHERE e.schedule_id = ts.id AND e.status = 'active'
				) ec ON TRUE
				WHERE ts.course_id = c.id
				  AND ts.status IN ('scheduled', 'ongoing')
				  AND ts.ends_at > NOW()
				  AND ($3 = '' OR ($3 = 'public' AND c.audience = 'all') OR ($3 = 'internal' AND c.audience = 'internal_only'))
			) sched ON TRUE
			WHERE c.status = 'published'
			  AND ($1::bool OR c.audience = 'all' OR EXISTS (SELECT 1 FROM course_instructors ci JOIN user_roles ur2 ON ur2.user_id = ci.user_id JOIN roles r2 ON r2.id = ur2.role_id AND r2.code = 'instructor' WHERE ci.course_id = c.id AND ci.user_id = $5))
			  AND ($2 = '' OR BTRIM(c.code) = $2)
			  AND (
				$4 = ''
				OR LOWER(c.title) LIKE $4
				OR LOWER(c.code) LIKE $4
				OR LOWER(c.summary) LIKE $4
				OR EXISTS (
					SELECT 1
					FROM course_instructors ci
					JOIN users u ON u.id = ci.user_id AND u.status = 'active'
					JOIN user_roles ur ON ur.user_id = ci.user_id
					JOIN roles r ON r.id = ur.role_id AND r.code = 'instructor'
					WHERE ci.course_id = c.id AND LOWER(u.full_name) LIKE $4
				)
			  )
		`
		if err := s.pool.QueryRow(ctx, countsQ, includeInternal, topicFilter, audienceFilter, searchLike, viewerID).Scan(
			&res.TotalAll, &res.TotalPublic, &res.TotalInternal,
			&res.TotalFiltered, &res.TotalSeats, &res.HasAnySeatCap,
		); err != nil {
			return CatalogResult{}, fmt.Errorf("count catalog cards: %w", err)
		}
	}

	keysetClause := "TRUE"
	snapshotClause := "TRUE"
	offset := (f.Page - 1) * f.PageSize
	// Snapshot time comes from the database clock (set below once we
	// know a continuation cursor is needed): course timestamps are DB
	// times, and app/DB clock skew must not exclude courses the first
	// page already showed.
	var snap time.Time
	if hasCursor {
		// The typed tautologies pin parameter types for the cursor
		// fields this sort does not compare (e.g. $10 lessons under
		// recommended): pgx/PostgreSQL cannot infer the type of an
		// unreferenced parameter and the query fails with 42P18.
		keysetClause = "(" + catalogKeysetClause(sortBy) + ")" +
			" AND $8::timestamptz IS NOT NULL AND $10::int >= 0" +
			" AND $11::int >= 0 AND $12::text IS NOT NULL"
		// Snapshot continuation: only courses as they stood when the
		// first page was served, and never a card already served.
		// $13 = snap, $14 = seen ids (appended with the cursor args).
		snapshotClause = "c.created_at <= $13 AND c.updated_at <= $13 AND NOT (c.id = ANY($14::bigint[]))"
		offset = 0
		if !cursor.Snap.IsZero() {
			snap = cursor.Snap
		}
	}
	// Two phases: `filtered` computes the sort keys (lesson/seat
	// counts) for matching courses, `page` cuts one page (+1 row to
	// prove HasMore), and instructor aggregation runs only for that
	// page. ORDER BY is repeated on the outer select because the page
	// CTE order is not guaranteed to survive the join back.
	listQ := fmt.Sprintf(`
		WITH filtered AS (
			SELECT
				c.id, c.code, c.slug, c.title, c.summary, c.description, COALESCE(c.thumbnail_storage_key, '') AS thumbnail_storage_key,
				c.status, c.audience, c.enrollment_mode, c.require_mandatory_lessons, c.require_assessments,
				c.min_assessment_score::float8 AS min_assessment_score, c.require_attendance, c.created_at, c.updated_at,
				COALESCE((
					SELECT COUNT(*)::int
					FROM lessons l
					JOIN course_modules m ON m.id = l.module_id
					WHERE m.course_id = c.id AND m.is_published = TRUE AND l.is_published = TRUE
				), 0) AS lesson_count,
				COALESCE(sched.open_schedules, 0)::int AS open_schedules,
				COALESCE(sched.capped_schedules, 0)::int AS capped_schedules,
				COALESCE(sched.remaining_seats, 0)::int AS remaining_seats
			FROM courses c
			LEFT JOIN LATERAL (
				SELECT
					COUNT(*)::int AS open_schedules,
					COUNT(*) FILTER (WHERE ts.capacity IS NOT NULL)::int AS capped_schedules,
					COALESCE(SUM(GREATEST(ts.capacity - COALESCE(ec.enrolled_cnt, 0), 0)) FILTER (WHERE ts.capacity IS NOT NULL), 0)::int AS remaining_seats
				FROM training_schedules ts
				LEFT JOIN LATERAL (
					SELECT COUNT(*)::int AS enrolled_cnt
					FROM enrollments e
					WHERE e.schedule_id = ts.id AND e.status = 'active'
				) ec ON TRUE
				WHERE ts.course_id = c.id
				  AND ts.status IN ('scheduled', 'ongoing')
				  AND ts.ends_at > NOW()
			) sched ON TRUE
			WHERE c.status = 'published'
			  AND ($1::bool OR c.audience = 'all' OR EXISTS (SELECT 1 FROM course_instructors ci JOIN user_roles ur2 ON ur2.user_id = ci.user_id JOIN roles r2 ON r2.id = ur2.role_id AND r2.code = 'instructor' WHERE ci.course_id = c.id AND ci.user_id = $7))
			  AND ($2 = '' OR BTRIM(c.code) = $2)
			  AND (
				$3 = ''
				OR ($3 = 'public' AND c.audience = 'all')
				OR ($3 = 'internal' AND c.audience = 'internal_only')
			  )
			  AND (
				$4 = ''
				OR LOWER(c.title) LIKE $4
				OR LOWER(c.code) LIKE $4
				OR LOWER(c.summary) LIKE $4
				OR EXISTS (
					SELECT 1
					FROM course_instructors ci
					JOIN users u ON u.id = ci.user_id AND u.status = 'active'
					JOIN user_roles ur ON ur.user_id = ci.user_id
					JOIN roles r ON r.id = ur.role_id AND r.code = 'instructor'
					WHERE ci.course_id = c.id AND LOWER(u.full_name) LIKE $4
				)
			  )
			  AND %s
		),
		page AS (
			SELECT * FROM filtered
			WHERE %s
			ORDER BY %s
			LIMIT $5 OFFSET $6
		)
		SELECT
			p.id, p.code, p.slug, p.title, p.summary, p.description, p.thumbnail_storage_key,
			p.status, p.audience, p.enrollment_mode, p.require_mandatory_lessons, p.require_assessments,
			p.min_assessment_score, p.require_attendance, p.created_at, p.updated_at,
			p.lesson_count,
			COALESCE((
				SELECT STRING_AGG(u.full_name, ', ' ORDER BY u.full_name)
				FROM course_instructors ci
				JOIN users u ON u.id = ci.user_id AND u.status = 'active'
				JOIN user_roles ur ON ur.user_id = ci.user_id
				JOIN roles r ON r.id = ur.role_id AND r.code = 'instructor'
				WHERE ci.course_id = p.id
			), '') AS instructors,
			p.open_schedules, p.capped_schedules, p.remaining_seats
		FROM page p
		ORDER BY %s
	`, snapshotClause, keysetClause, orderClause, orderClause)

	// pgx requires exactly the arguments the SQL references; the
	// cursor parameters $8-$12 exist only in keyset mode.
	listArgs := []any{
		includeInternal, topicFilter, audienceFilter, searchLike,
		f.PageSize + 1, offset, viewerID,
	}
	if hasCursor {
		seen := cursor.Seen
		if seen == nil {
			seen = []int64{}
		}
		listArgs = append(listArgs,
			cursor.UpdatedAt, cursor.ID, cursor.Lessons, cursor.Seats, strings.ToLower(cursor.Title),
			snap, seen)
	}
	rows, err := s.pool.Query(ctx, listQ, listArgs...)
	if err != nil {
		return CatalogResult{}, fmt.Errorf("list catalog cards: %w", err)
	}
	defer rows.Close()

	type rawCard struct {
		card        CatalogCard
		lessonCount int
		rawSeats    int
	}
	var raw []rawCard
	for rows.Next() {
		var (
			c               Course
			lessonCount     int
			instructors     string
			openSchedules   int
			cappedSchedules int
			remainingSeats  int
		)
		if err := rows.Scan(
			&c.ID, &c.Code, &c.Slug, &c.Title, &c.Summary, &c.Description, &c.ThumbnailStorageKey,
			&c.Status, &c.Audience, &c.EnrollmentMode, &c.RequireMandatoryLessons, &c.RequireAssessments,
			&c.MinAssessmentScore, &c.RequireAttendance, &c.CreatedAt, &c.UpdatedAt,
			&lessonCount, &instructors, &openSchedules, &cappedSchedules, &remainingSeats,
		); err != nil {
			return CatalogResult{}, fmt.Errorf("scan catalog card: %w", err)
		}

		topic, durationLabel, hasSeatCap, seats, seatLabel, _, cleanInstructor, imageURL, imageSrcSet := formatCourseShowcaseMeta(
			c.ID, c.Code, c.Summary, c.ThumbnailStorageKey, lessonCount, instructors, openSchedules, cappedSchedules, remainingSeats,
		)

		raw = append(raw, rawCard{
			card: CatalogCard{
				Course:         c,
				Topic:          topic,
				DurationLabel:  durationLabel,
				Instructor:     cleanInstructor,
				HasSeatCap:     hasSeatCap,
				RemainingSeats: seats,
				SeatLabel:      seatLabel,
				ImageURL:       imageURL,
				ImageSrcSet:    imageSrcSet,
			},
			lessonCount: lessonCount,
			rawSeats:    remainingSeats,
		})
	}
	if err := rows.Err(); err != nil {
		return CatalogResult{}, fmt.Errorf("iterate catalog cards: %w", err)
	}

	if len(raw) > f.PageSize {
		res.HasMore = true
		raw = raw[:f.PageSize]
	}
	for _, rc := range raw {
		res.Items = append(res.Items, rc.card)
	}
	if res.HasMore && len(raw) > 0 && snap.IsZero() {
		if err := s.pool.QueryRow(ctx, `SELECT NOW()`).Scan(&snap); err != nil {
			snap = time.Now()
		}
	}
	if res.HasMore && len(raw) > 0 {
		last := raw[len(raw)-1]
		seen := append([]int64{}, cursor.Seen...)
		for _, rc := range raw {
			if len(seen) >= maxCursorSeen {
				break
			}
			seen = append(seen, rc.card.Course.ID)
		}
		res.NextCursor = encodeCatalogCursor(catalogCursor{
			Sort:      sortBy,
			ID:        last.card.Course.ID,
			UpdatedAt: last.card.Course.UpdatedAt,
			Lessons:   last.lessonCount,
			Seats:     last.rawSeats,
			Title:     last.card.Course.Title,
			Snap:      snap,
			Seen:      seen,
		})
	}
	return res, nil
}

// catalogTopics lists distinct published course codes visible to the
// viewer, cached for a minute per viewer scope: the topic dropdown
// does not need per-keystroke freshness, and this query ran on every
// catalog request before.
func (s *Service) catalogTopics(ctx context.Context, includeInternal bool, viewerID int64) ([]string, error) {
	cacheKey := fmt.Sprintf("%t/%d", includeInternal, viewerID)
	s.topicsMu.Lock()
	if entry, ok := s.topicsCache[cacheKey]; ok && time.Now().Before(entry.expires) {
		topics := entry.topics
		s.topicsMu.Unlock()
		return topics, nil
	}
	s.topicsMu.Unlock()

	const topicsQ = `
		SELECT DISTINCT BTRIM(code)
		FROM courses
		WHERE status = 'published'
		  AND BTRIM(code) <> ''
		  AND ($1::bool OR audience = 'all' OR EXISTS (SELECT 1 FROM course_instructors ci JOIN user_roles ur2 ON ur2.user_id = ci.user_id JOIN roles r2 ON r2.id = ur2.role_id AND r2.code = 'instructor' WHERE ci.course_id = courses.id AND ci.user_id = $2))
		ORDER BY BTRIM(code) ASC
	`
	rows, err := s.pool.Query(ctx, topicsQ, includeInternal, viewerID)
	if err != nil {
		return nil, fmt.Errorf("list catalog topics: %w", err)
	}
	defer rows.Close()
	var topics []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, fmt.Errorf("scan catalog topic: %w", err)
		}
		topics = append(topics, code)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate catalog topics: %w", err)
	}

	s.topicsMu.Lock()
	if s.topicsCache == nil {
		s.topicsCache = make(map[string]topicsCacheEntry)
	}
	now := s.now()
	if _, exists := s.topicsCache[cacheKey]; !exists && len(s.topicsCache) >= maxTopicsCacheEntries {
		for k, entry := range s.topicsCache {
			if !now.Before(entry.expires) {
				delete(s.topicsCache, k)
			}
		}
		if len(s.topicsCache) >= maxTopicsCacheEntries {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, entry := range s.topicsCache {
				if first || entry.expires.Before(oldestExp) {
					oldestKey = k
					oldestExp = entry.expires
					first = false
				}
			}
			if !first {
				delete(s.topicsCache, oldestKey)
			}
		}
	}
	s.topicsCache[cacheKey] = topicsCacheEntry{topics: topics, expires: now.Add(time.Minute)}
	s.topicsMu.Unlock()
	return topics, nil
}

func formatCourseShowcaseMeta(id int64, code, summary, thumbnailKey string, lessonCount int, instructors string, openSchedules, cappedSchedules, remainingSeats int) (category, durationLabel string, hasSeatCap bool, seats int, seatLabel, cleanSummary, cleanInstructor, imageURL, imageSrcSet string) {
	category = strings.TrimSpace(code)
	if category == "" {
		category = "Pelatihan INPARTNER"
	}

	durationLabel = "Mandiri"
	if lessonCount > 0 {
		durationLabel = fmt.Sprintf("%d pelajaran", lessonCount)
	}

	hasSeatCap = cappedSchedules > 0
	seatLabel = "Kursus mandiri"
	if hasSeatCap {
		seats = remainingSeats
		seatLabel = fmt.Sprintf("%d kursi tersisa", remainingSeats)
	} else if openSchedules > 0 {
		seatLabel = "Kuota terbuka"
	}

	cleanSummary = strings.TrimSpace(summary)
	if cleanSummary == "" {
		cleanSummary = "Pelatihan terstruktur bersama praktisi INPARTNER Academy."
	}

	cleanInstructor = strings.TrimSpace(instructors)
	if cleanInstructor == "" {
		cleanInstructor = "Tim Praktisi INPARTNER"
	}

	imageURL, imageSrcSet = fallbackImageSrcSet(fallbackCourseImages[int(id)%len(fallbackCourseImages)])
	if thumbnailKey != "" {
		imageURL = ThumbnailDisplayURL(id, thumbnailKey)
		imageSrcSet = ThumbnailSrcSet(id, thumbnailKey)
	}
	return
}

// GetPublishedBySlug loads a published course enforcing audience visibility.
func (s *Service) GetPublishedBySlug(ctx context.Context, slug string, viewer *web.Principal) (Course, error) {
	normSlug := strings.ToLower(strings.TrimSpace(slug))
	const q = `
		SELECT id, code, slug, title, summary, description, COALESCE(thumbnail_storage_key, ''),
		       status, audience, enrollment_mode, require_mandatory_lessons, require_assessments,
		       min_assessment_score::float8, require_attendance, created_at, updated_at
		FROM courses
		WHERE slug = $1 AND status = 'published'
	`
	var c Course
	err := s.pool.QueryRow(ctx, q, normSlug).Scan(
		&c.ID, &c.Code, &c.Slug, &c.Title, &c.Summary, &c.Description, &c.ThumbnailStorageKey,
		&c.Status, &c.Audience, &c.EnrollmentMode, &c.RequireMandatoryLessons, &c.RequireAssessments,
		&c.MinAssessmentScore, &c.RequireAttendance, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Course{}, ErrNotFound
	}
	if err != nil {
		return Course{}, fmt.Errorf("get course by slug: %w", err)
	}
	if c.Audience == "internal_only" && viewer.ViewerCategory() != "internal" {
		// Assigned instructors keep access to their internal course even
		// when their own category is external (AudienceAccessSQL parity).
		assigned := false
		if viewer != nil {
			var err error
			assigned, err = s.IsInstructorAssigned(ctx, c.ID, viewer.UserID)
			if err != nil {
				return Course{}, err
			}
		}
		if !assigned {
			return Course{}, ErrForbidden
		}
	}
	return c, nil
}
