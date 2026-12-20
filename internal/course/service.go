package course

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/validate"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound            = errors.New("kursus tidak ditemukan")
	ErrDuplicateCodeOrSlug = errors.New("kode atau slug kursus sudah digunakan")
	ErrForbidden           = errors.New("Anda tidak memiliki izin untuk mengakses atau mengelola kursus ini")
	ErrValidation          = errors.New("data kursus tidak valid")
	ErrInvalidThumbnail    = errors.New("thumbnail harus berupa gambar PNG, JPG, atau WebP yang valid")
)

var slugRegex = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// Course represents a training course and its completion policy settings.
type Course struct {
	ID                      int64
	Code                    string
	Slug                    string
	Title                   string
	Summary                 string
	Description             string
	ThumbnailStorageKey     string
	Status                  string
	Audience                string
	EnrollmentMode          string
	RequireMandatoryLessons bool
	RequireAssessments      bool
	MinAssessmentScore      *float64
	RequireAttendance       bool
	CreatedAt               time.Time
	UpdatedAt               time.Time
}

// InstructorInfo describes an assigned or eligible instructor.
type InstructorInfo struct {
	UserID   int64
	FullName string
	Email    string
}

// CatalogSyllabusLesson is a read-only preview of a published lesson on the catalog page.
type CatalogSyllabusLesson struct {
	ID          int64
	Title       string
	ContentType string
	IsMandatory bool
}

// CatalogSyllabusModule groups published lessons inside a published module for catalog preview.
type CatalogSyllabusModule struct {
	ID      int64
	Title   string
	Lessons []CatalogSyllabusLesson
}

// CatalogSchedulePreview lists open training schedules for a published course.
type CatalogSchedulePreview struct {
	ID            int64
	Title         string
	DeliveryMode  string
	StartsAt      time.Time
	EndsAt        time.Time
	Capacity      *int
	EnrolledCount int
}

// ListFilter configures admin course list filtering and pagination.
type ListFilter struct {
	Search   string
	Status   string
	Audience string
	Page     int
	PageSize int
}

// CatalogFilter configures public/internal catalog search, topic, audience, sort, and pagination.
type CatalogFilter struct {
	Search   string
	Topic    string
	Audience string
	Sort     string
	Page     int
	PageSize int
}

// CatalogCard holds enriched course metadata rendered on the catalog grid.
type CatalogCard struct {
	Course         Course
	Topic          string
	LessonCount    int
	DurationLabel  string
	Instructor     string
	OpenSchedules  int
	HasSeatCap     bool
	RemainingSeats int
	SeatLabel      string
	ImageURL       string
}

// CatalogResult groups catalog cards, filter options, and aggregate counts.
type CatalogResult struct {
	Items          []CatalogCard
	Topics         []string
	TotalAll       int
	TotalPublic    int
	TotalInternal  int
	TotalFiltered  int
	TotalSeats     int
	HasAnySeatCap  bool
	CanSeeInternal bool
}

// SaveInput holds validated inputs for creating or updating a course.
type SaveInput struct {
	Code                    string
	Slug                    string
	Title                   string
	Summary                 string
	Description             string
	Status                  string
	Audience                string
	EnrollmentMode          string
	RequireMandatoryLessons bool
	RequireAssessments      bool
	MinAssessmentScoreStr   string
	RequireAttendance       bool
}

// EnrollmentStatusChecker lets course detail views inspect the current user's enrollment without importing enrollment.
type EnrollmentStatusChecker interface {
	GetStatus(ctx context.Context, userID, courseID int64) (enrolled bool, status string, err error)
}

// Service manages courses, visibility rules, completion policies, thumbnails, and instructor assignments.
type Service struct {
	pool  *pgxpool.Pool
	store *storage.LocalStore
}

// NewService constructs a course Service.
func NewService(pool *pgxpool.Pool, store *storage.LocalStore) *Service {
	return &Service{pool: pool, store: store}
}

// ListCatalog returns published courses visible to viewerCategory ("internal" or "").
func (s *Service) ListCatalog(ctx context.Context, viewerCategory, search string, page, pageSize int) ([]Course, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 50 {
		pageSize = 12
	}

	includeInternal := viewerCategory == "internal"
	searchLike := validate.LikePattern(search)

	const countQ = `
		SELECT COUNT(*)::int
		FROM courses
		WHERE status = 'published'
		  AND ($1::bool OR audience = 'all')
		  AND ($2 = '' OR LOWER(title) LIKE $2 OR LOWER(code) LIKE $2 OR LOWER(summary) LIKE $2)
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, includeInternal, searchLike).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count catalog courses: %w", err)
	}

	const listQ = `
		SELECT id, code, slug, title, summary, description, COALESCE(thumbnail_storage_key, ''),
		       status, audience, enrollment_mode, require_mandatory_lessons, require_assessments,
		       min_assessment_score::float8, require_attendance, created_at, updated_at
		FROM courses
		WHERE status = 'published'
		  AND ($1::bool OR audience = 'all')
		  AND ($2 = '' OR LOWER(title) LIKE $2 OR LOWER(code) LIKE $2 OR LOWER(summary) LIKE $2)
		ORDER BY created_at DESC, id DESC
		LIMIT $3 OFFSET $4
	`
	rows, err := s.pool.Query(ctx, listQ, includeInternal, searchLike, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("list catalog courses: %w", err)
	}
	defer rows.Close()

	items, err := scanCourses(rows)
	return items, total, err
}

var fallbackCourseImages = [...]string{
	"/static/img/course-meal.jpg",
	"/static/img/course-ai.jpg",
	"/static/img/course-finance.jpg",
	"/static/img/course-operations.jpg",
	"/static/img/course-presentation.jpg",
}

// ListLandingCourses loads published courses with lesson counts, instructors, and remaining schedule seats for the landing showcase.
func (s *Service) ListLandingCourses(ctx context.Context, viewerCategory string, limit int) ([]web.LandingCourse, error) {
	if limit <= 0 {
		limit = 8
	}
	if limit > 20 {
		limit = 20
	}

	includeInternal := viewerCategory == "internal"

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
				JOIN users u ON u.id = ci.user_id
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
				WHERE e.schedule_id = ts.id AND e.status IN ('active', 'completed')
			) ec ON TRUE
			WHERE ts.course_id = c.id
			  AND ts.status IN ('scheduled', 'ongoing')
			  AND ts.ends_at > NOW()
		) sched ON TRUE
		WHERE c.status = 'published'
		  AND ($1::bool OR c.audience = 'all')
		ORDER BY c.updated_at DESC, c.id DESC
		LIMIT $2
	`

	rows, err := s.pool.Query(ctx, q, includeInternal, limit)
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

		category := strings.TrimSpace(code)
		if category == "" {
			category = "Pelatihan INPARTNER"
		}

		accessKey := "public"
		accessLabel := "Publik"
		if audience == "internal_only" {
			accessKey = "internal"
			accessLabel = "Internal"
		}

		durationLabel := "Mandiri"
		if lessonCount > 0 {
			durationLabel = fmt.Sprintf("%d pelajaran", lessonCount)
		}

		hasSeatCap := cappedSchedules > 0
		seatLabel := "Kursus mandiri"
		if hasSeatCap {
			seatLabel = fmt.Sprintf("%d kursi tersisa", remainingSeats)
		} else if openSchedules > 0 {
			remainingSeats = 0
			seatLabel = "Kuota terbuka"
		} else {
			remainingSeats = 0
		}

		cleanSummary := strings.TrimSpace(summary)
		if cleanSummary == "" {
			cleanSummary = "Pelatihan terstruktur bersama praktisi INPARTNER Academy."
		}

		cleanInstructor := strings.TrimSpace(instructors)
		if cleanInstructor == "" {
			cleanInstructor = "Tim Praktisi INPARTNER"
		}

		imageURL := web.AssetURL(fallbackCourseImages[int(id)%len(fallbackCourseImages)])
		if thumbnailKey != "" {
			imageURL = fmt.Sprintf("/courses/%d/thumbnail", id)
		}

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
			Href:           "/courses/" + slug,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate landing courses: %w", err)
	}
	return items, nil
}

// ListCatalogCards loads published courses with lesson counts, instructors, remaining seats, topics, and counts.
func (s *Service) ListCatalogCards(ctx context.Context, viewerCategory string, f CatalogFilter) (CatalogResult, error) {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize <= 0 || f.PageSize > 50 {
		f.PageSize = 12
	}

	includeInternal := viewerCategory == "internal"
	searchLike := validate.LikePattern(f.Search)
	topicFilter := strings.TrimSpace(f.Topic)

	audienceFilter := ""
	switch strings.ToLower(strings.TrimSpace(f.Audience)) {
	case "public":
		audienceFilter = "public"
	case "internal":
		if includeInternal {
			audienceFilter = "internal"
		}
	}

	orderClause := "c.updated_at DESC, c.id DESC"
	switch strings.ToLower(strings.TrimSpace(f.Sort)) {
	case "lessons_desc":
		orderClause = "lesson_count DESC, c.updated_at DESC, c.id DESC"
	case "seats_desc":
		orderClause = "remaining_seats DESC, c.updated_at DESC, c.id DESC"
	case "title_asc":
		orderClause = "LOWER(c.title) ASC, c.id ASC"
	}

	res := CatalogResult{
		CanSeeInternal: includeInternal,
	}

	const topicsQ = `
		SELECT DISTINCT BTRIM(code)
		FROM courses
		WHERE status = 'published'
		  AND BTRIM(code) <> ''
		  AND ($1::bool OR audience = 'all')
		ORDER BY BTRIM(code) ASC
	`
	topicRows, err := s.pool.Query(ctx, topicsQ, includeInternal)
	if err != nil {
		return CatalogResult{}, fmt.Errorf("list catalog topics: %w", err)
	}
	defer topicRows.Close()
	for topicRows.Next() {
		var code string
		if err := topicRows.Scan(&code); err != nil {
			return CatalogResult{}, fmt.Errorf("scan catalog topic: %w", err)
		}
		res.Topics = append(res.Topics, code)
	}
	if err := topicRows.Err(); err != nil {
		return CatalogResult{}, fmt.Errorf("iterate catalog topics: %w", err)
	}

	const countsQ = `
		SELECT
			COUNT(*)::int AS total_all,
			COUNT(*) FILTER (WHERE c.audience = 'all')::int AS total_public,
			COUNT(*) FILTER (WHERE $1::bool AND c.audience = 'internal_only')::int AS total_internal,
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
				WHERE e.schedule_id = ts.id AND e.status IN ('active', 'completed')
			) ec ON TRUE
			WHERE ts.course_id = c.id
			  AND ts.status IN ('scheduled', 'ongoing')
			  AND ts.ends_at > NOW()
		) sched ON TRUE
		WHERE c.status = 'published'
		  AND ($1::bool OR c.audience = 'all')
		  AND ($2 = '' OR BTRIM(c.code) = $2)
		  AND (
			$4 = ''
			OR LOWER(c.title) LIKE $4
			OR LOWER(c.code) LIKE $4
			OR LOWER(c.summary) LIKE $4
			OR EXISTS (
				SELECT 1
				FROM course_instructors ci
				JOIN users u ON u.id = ci.user_id
				WHERE ci.course_id = c.id AND LOWER(u.full_name) LIKE $4
			)
		  )
	`
	if err := s.pool.QueryRow(ctx, countsQ, includeInternal, topicFilter, audienceFilter, searchLike).Scan(
		&res.TotalAll, &res.TotalPublic, &res.TotalInternal,
		&res.TotalFiltered, &res.TotalSeats, &res.HasAnySeatCap,
	); err != nil {
		return CatalogResult{}, fmt.Errorf("count catalog cards: %w", err)
	}

	listQ := fmt.Sprintf(`
		SELECT
			c.id, c.code, c.slug, c.title, c.summary, c.description, COALESCE(c.thumbnail_storage_key, ''),
			c.status, c.audience, c.enrollment_mode, c.require_mandatory_lessons, c.require_assessments,
			c.min_assessment_score::float8, c.require_attendance, c.created_at, c.updated_at,
			COALESCE((
				SELECT COUNT(*)::int
				FROM lessons l
				JOIN course_modules m ON m.id = l.module_id
				WHERE m.course_id = c.id AND m.is_published = TRUE AND l.is_published = TRUE
			), 0) AS lesson_count,
			COALESCE((
				SELECT STRING_AGG(u.full_name, ', ' ORDER BY u.full_name)
				FROM course_instructors ci
				JOIN users u ON u.id = ci.user_id
				WHERE ci.course_id = c.id
			), '') AS instructors,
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
				WHERE e.schedule_id = ts.id AND e.status IN ('active', 'completed')
			) ec ON TRUE
			WHERE ts.course_id = c.id
			  AND ts.status IN ('scheduled', 'ongoing')
			  AND ts.ends_at > NOW()
		) sched ON TRUE
		WHERE c.status = 'published'
		  AND ($1::bool OR c.audience = 'all')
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
				JOIN users u ON u.id = ci.user_id
				WHERE ci.course_id = c.id AND LOWER(u.full_name) LIKE $4
			)
		  )
		ORDER BY %s
		LIMIT $5 OFFSET $6
	`, orderClause)

	rows, err := s.pool.Query(ctx, listQ, includeInternal, topicFilter, audienceFilter, searchLike, f.PageSize, (f.Page-1)*f.PageSize)
	if err != nil {
		return CatalogResult{}, fmt.Errorf("list catalog cards: %w", err)
	}
	defer rows.Close()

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

		topic, durationLabel, hasSeatCap, seats, seatLabel, _, cleanInstructor, imageURL := formatCourseShowcaseMeta(
			c.ID, c.Code, c.Summary, c.ThumbnailStorageKey, lessonCount, instructors, openSchedules, cappedSchedules, remainingSeats,
		)

		res.Items = append(res.Items, CatalogCard{
			Course:         c,
			Topic:          topic,
			LessonCount:    lessonCount,
			DurationLabel:  durationLabel,
			Instructor:     cleanInstructor,
			OpenSchedules:  openSchedules,
			HasSeatCap:     hasSeatCap,
			RemainingSeats: seats,
			SeatLabel:      seatLabel,
			ImageURL:       imageURL,
		})
	}
	if err := rows.Err(); err != nil {
		return CatalogResult{}, fmt.Errorf("iterate catalog cards: %w", err)
	}
	return res, nil
}

func formatCourseShowcaseMeta(id int64, code, summary, thumbnailKey string, lessonCount int, instructors string, openSchedules, cappedSchedules, remainingSeats int) (category, durationLabel string, hasSeatCap bool, seats int, seatLabel, cleanSummary, cleanInstructor, imageURL string) {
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

	imageURL = web.AssetURL(fallbackCourseImages[int(id)%len(fallbackCourseImages)])
	if thumbnailKey != "" {
		imageURL = fmt.Sprintf("/courses/%d/thumbnail", id)
	}
	return
}

// GetPublishedBySlug loads a published course enforcing audience visibility.
func (s *Service) GetPublishedBySlug(ctx context.Context, slug, viewerCategory string) (Course, error) {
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
	if c.Audience == "internal_only" && viewerCategory != "internal" {
		return Course{}, ErrForbidden
	}
	return c, nil
}

// GetByID fetches any course by ID.
func (s *Service) GetByID(ctx context.Context, id int64) (Course, error) {
	const q = `
		SELECT id, code, slug, title, summary, description, COALESCE(thumbnail_storage_key, ''),
		       status, audience, enrollment_mode, require_mandatory_lessons, require_assessments,
		       min_assessment_score::float8, require_attendance, created_at, updated_at
		FROM courses
		WHERE id = $1
	`
	var c Course
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&c.ID, &c.Code, &c.Slug, &c.Title, &c.Summary, &c.Description, &c.ThumbnailStorageKey,
		&c.Status, &c.Audience, &c.EnrollmentMode, &c.RequireMandatoryLessons, &c.RequireAssessments,
		&c.MinAssessmentScore, &c.RequireAttendance, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Course{}, ErrNotFound
	}
	if err != nil {
		return Course{}, fmt.Errorf("get course by id: %w", err)
	}
	return c, nil
}

// ListAdmin returns filtered courses for admin management.
func (s *Service) ListAdmin(ctx context.Context, f ListFilter) ([]Course, int, error) {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize <= 0 || f.PageSize > 100 {
		f.PageSize = 20
	}
	status := strings.TrimSpace(f.Status)
	if status != "draft" && status != "published" && status != "archived" {
		status = "all"
	}
	audience := strings.TrimSpace(f.Audience)
	if audience != "all" && audience != "internal_only" {
		audience = "any"
	}
	searchLike := validate.LikePattern(f.Search)

	const countQ = `
		SELECT COUNT(*)::int
		FROM courses
		WHERE ($1 = 'all' OR status = $1)
		  AND ($2 = 'any' OR audience = $2)
		  AND ($3 = '' OR LOWER(title) LIKE $3 OR LOWER(code) LIKE $3 OR LOWER(slug) LIKE $3)
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, status, audience, searchLike).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count admin courses: %w", err)
	}

	const listQ = `
		SELECT id, code, slug, title, summary, description, COALESCE(thumbnail_storage_key, ''),
		       status, audience, enrollment_mode, require_mandatory_lessons, require_assessments,
		       min_assessment_score::float8, require_attendance, created_at, updated_at
		FROM courses
		WHERE ($1 = 'all' OR status = $1)
		  AND ($2 = 'any' OR audience = $2)
		  AND ($3 = '' OR LOWER(title) LIKE $3 OR LOWER(code) LIKE $3 OR LOWER(slug) LIKE $3)
		ORDER BY created_at DESC, id DESC
		LIMIT $4 OFFSET $5
	`
	rows, err := s.pool.Query(ctx, listQ, status, audience, searchLike, f.PageSize, (f.Page-1)*f.PageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("list admin courses: %w", err)
	}
	defer rows.Close()

	items, err := scanCourses(rows)
	return items, total, err
}

// ListAllMinimal returns all courses ordered by title for dropdown selectors.
func (s *Service) ListAllMinimal(ctx context.Context) ([]Course, error) {
	const q = `
		SELECT id, code, slug, title, summary, description, COALESCE(thumbnail_storage_key, ''),
		       status, audience, enrollment_mode, require_mandatory_lessons, require_assessments,
		       min_assessment_score::float8, require_attendance, created_at, updated_at
		FROM courses
		ORDER BY title ASC, id ASC
	`
	rows, err := s.pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list minimal courses: %w", err)
	}
	defer rows.Close()
	return scanCourses(rows)
}

// Create creates a new course with completion policy settings.
func (s *Service) Create(ctx context.Context, actorID int64, in SaveInput, ip string) (int64, error) {
	parsed, minScore, err := normalizeAndValidate(in)
	if err != nil {
		return 0, err
	}

	var courseID int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		const q = `
			INSERT INTO courses (
				code, slug, title, summary, description, status, audience, enrollment_mode,
				require_mandatory_lessons, require_assessments, min_assessment_score, require_attendance, created_by
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			RETURNING id
		`
		err := tx.QueryRow(ctx, q,
			parsed.Code, parsed.Slug, parsed.Title, parsed.Summary, parsed.Description,
			parsed.Status, parsed.Audience, parsed.EnrollmentMode,
			parsed.RequireMandatoryLessons, parsed.RequireAssessments, minScore, parsed.RequireAttendance, actorID,
		).Scan(&courseID)
		if err != nil {
			if database.IsUniqueViolation(err) {
				return ErrDuplicateCodeOrSlug
			}
			return fmt.Errorf("insert course: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "course.created",
			EntityType:  "course",
			EntityID:    &courseID,
			Metadata:    map[string]any{"code": parsed.Code, "slug": parsed.Slug, "status": parsed.Status},
			IPAddress:   ip,
		})
	})
	if err != nil {
		return 0, err
	}
	return courseID, nil
}

// Update updates course metadata and completion policies.
func (s *Service) Update(ctx context.Context, actorID, courseID int64, in SaveInput, ip string) error {
	parsed, minScore, err := normalizeAndValidate(in)
	if err != nil {
		return err
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		const q = `
			UPDATE courses
			SET code = $1, slug = $2, title = $3, summary = $4, description = $5,
			    status = $6, audience = $7, enrollment_mode = $8,
			    require_mandatory_lessons = $9, require_assessments = $10,
			    min_assessment_score = $11, require_attendance = $12, updated_at = NOW()
			WHERE id = $13
		`
		tag, err := tx.Exec(ctx, q,
			parsed.Code, parsed.Slug, parsed.Title, parsed.Summary, parsed.Description,
			parsed.Status, parsed.Audience, parsed.EnrollmentMode,
			parsed.RequireMandatoryLessons, parsed.RequireAssessments, minScore, parsed.RequireAttendance, courseID,
		)
		if err != nil {
			if database.IsUniqueViolation(err) {
				return ErrDuplicateCodeOrSlug
			}
			return fmt.Errorf("update course: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "course.updated",
			EntityType:  "course",
			EntityID:    &courseID,
			Metadata:    map[string]any{"code": parsed.Code, "status": parsed.Status},
			IPAddress:   ip,
		})
	})
}

// UpdateStatus transitions a course between draft, published, and archived.
func (s *Service) UpdateStatus(ctx context.Context, actorID, courseID int64, newStatus, ip string) error {
	if newStatus != "draft" && newStatus != "published" && newStatus != "archived" {
		return fmt.Errorf("%w: status kursus tidak valid", ErrValidation)
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE courses SET status = $1, updated_at = NOW() WHERE id = $2`, newStatus, courseID)
		if err != nil {
			return fmt.Errorf("update course status: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "course.status_changed",
			EntityType:  "course",
			EntityID:    &courseID,
			Metadata:    map[string]any{"status": newStatus},
			IPAddress:   ip,
		})
	})
}

// SaveThumbnail validates and stores a course thumbnail outside webroot and deletes the replaced file.
func (s *Service) SaveThumbnail(ctx context.Context, actorID, courseID int64, filename string, data []byte, ip string) error {
	ext, err := validateImageMagic(filename, data)
	if err != nil {
		return err
	}

	newKey, _, err := s.store.Save(storage.BucketThumbnails, ext, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("save thumbnail file: %w", err)
	}

	var oldKey string
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT COALESCE(thumbnail_storage_key, '') FROM courses WHERE id = $1 FOR UPDATE`, courseID).Scan(&oldKey); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock course thumbnail: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE courses SET thumbnail_storage_key = $1, updated_at = NOW() WHERE id = $2`, newKey, courseID); err != nil {
			return fmt.Errorf("update course thumbnail key: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "course.thumbnail_updated",
			EntityType:  "course",
			EntityID:    &courseID,
			IPAddress:   ip,
		})
	})
	if err != nil {
		_ = s.store.Delete(newKey)
		return err
	}

	if oldKey != "" && oldKey != newKey {
		_ = s.store.Delete(oldKey)
	}
	return nil
}

// ListInstructors returns instructors assigned to courseID.
func (s *Service) ListInstructors(ctx context.Context, courseID int64) ([]InstructorInfo, error) {
	const q = `
		SELECT u.id, u.full_name, u.email
		FROM course_instructors ci
		JOIN users u ON u.id = ci.user_id
		WHERE ci.course_id = $1
		ORDER BY u.full_name ASC
	`
	rows, err := s.pool.Query(ctx, q, courseID)
	if err != nil {
		return nil, fmt.Errorf("list course instructors: %w", err)
	}
	defer rows.Close()

	var items []InstructorInfo
	for rows.Next() {
		var i InstructorInfo
		if err := rows.Scan(&i.UserID, &i.FullName, &i.Email); err != nil {
			return nil, fmt.Errorf("scan course instructor: %w", err)
		}
		items = append(items, i)
	}
	return items, rows.Err()
}

// ListEligibleInstructors returns active users holding the instructor role.
func (s *Service) ListEligibleInstructors(ctx context.Context) ([]InstructorInfo, error) {
	const q = `
		SELECT u.id, u.full_name, u.email
		FROM users u
		JOIN user_roles ur ON ur.user_id = u.id
		JOIN roles r ON r.id = ur.role_id
		WHERE u.status = 'active' AND r.code = $1
		ORDER BY u.full_name ASC
	`
	rows, err := s.pool.Query(ctx, q, web.RoleInstructor)
	if err != nil {
		return nil, fmt.Errorf("list eligible instructors: %w", err)
	}
	defer rows.Close()

	var items []InstructorInfo
	for rows.Next() {
		var i InstructorInfo
		if err := rows.Scan(&i.UserID, &i.FullName, &i.Email); err != nil {
			return nil, fmt.Errorf("scan eligible instructor: %w", err)
		}
		items = append(items, i)
	}
	return items, rows.Err()
}

// AssignInstructor assigns an active instructor to a course idempotently.
func (s *Service) AssignInstructor(ctx context.Context, actorID, courseID, userID int64, ip string) error {
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var eligible bool
		const checkQ = `
			SELECT EXISTS (
				SELECT 1
				FROM users u
				JOIN user_roles ur ON ur.user_id = u.id
				JOIN roles r ON r.id = ur.role_id
				WHERE u.id = $1 AND u.status = 'active' AND r.code = $2
			)
		`
		if err := tx.QueryRow(ctx, checkQ, userID, web.RoleInstructor).Scan(&eligible); err != nil {
			return fmt.Errorf("check instructor eligibility: %w", err)
		}
		if !eligible {
			return fmt.Errorf("%w: pengguna harus aktif dan memiliki role Instruktur", ErrValidation)
		}

		const insQ = `
			INSERT INTO course_instructors (course_id, user_id, assigned_by)
			VALUES ($1, $2, $3)
			ON CONFLICT (course_id, user_id) DO NOTHING
		`
		if _, err := tx.Exec(ctx, insQ, courseID, userID, actorID); err != nil {
			if database.IsForeignKeyViolation(err) {
				return ErrNotFound
			}
			return fmt.Errorf("assign instructor: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "course.instructor_assigned",
			EntityType:  "course",
			EntityID:    &courseID,
			Metadata:    map[string]any{"instructor_user_id": userID},
			IPAddress:   ip,
		})
	})
}

// RemoveInstructor unassigns an instructor from a course.
func (s *Service) RemoveInstructor(ctx context.Context, actorID, courseID, userID int64, ip string) error {
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM course_instructors WHERE course_id = $1 AND user_id = $2`, courseID, userID); err != nil {
			return fmt.Errorf("remove instructor: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "course.instructor_removed",
			EntityType:  "course",
			EntityID:    &courseID,
			Metadata:    map[string]any{"instructor_user_id": userID},
			IPAddress:   ip,
		})
	})
}

// IsInstructorAssigned reports whether userID is assigned to courseID.
func (s *Service) IsInstructorAssigned(ctx context.Context, courseID, userID int64) (bool, error) {
	var assigned bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM course_instructors WHERE course_id = $1 AND user_id = $2)`, courseID, userID).Scan(&assigned)
	if err != nil {
		return false, fmt.Errorf("check instructor assignment: %w", err)
	}
	return assigned, nil
}

// CanManageCourse returns true when p is an Admin or an Instructor explicitly assigned to courseID.
func (s *Service) CanManageCourse(ctx context.Context, p *web.Principal, courseID int64) (bool, error) {
	if p == nil || p.Status != "active" {
		return false, nil
	}
	if p.IsAdmin() {
		return true, nil
	}
	if !p.HasRole(web.RoleInstructor) {
		return false, nil
	}
	return s.IsInstructorAssigned(ctx, courseID, p.UserID)
}

// ListAssignedCourses lists courses assigned to instructorID.
func (s *Service) ListAssignedCourses(ctx context.Context, instructorID int64) ([]Course, error) {
	const q = `
		SELECT c.id, c.code, c.slug, c.title, c.summary, c.description, COALESCE(c.thumbnail_storage_key, ''),
		       c.status, c.audience, c.enrollment_mode, c.require_mandatory_lessons, c.require_assessments,
		       c.min_assessment_score::float8, c.require_attendance, c.created_at, c.updated_at
		FROM courses c
		JOIN course_instructors ci ON ci.course_id = c.id
		WHERE ci.user_id = $1
		ORDER BY c.updated_at DESC, c.id DESC
	`
	rows, err := s.pool.Query(ctx, q, instructorID)
	if err != nil {
		return nil, fmt.Errorf("list assigned courses: %w", err)
	}
	defer rows.Close()
	return scanCourses(rows)
}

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

// ListOpenSchedulesPreview returns scheduled/ongoing cohorts for courseID.
func (s *Service) ListOpenSchedulesPreview(ctx context.Context, courseID int64) ([]CatalogSchedulePreview, error) {
	const q = `
		SELECT ts.id, ts.title, ts.delivery_mode, ts.starts_at, ts.ends_at, ts.capacity,
		       COUNT(e.id) FILTER (WHERE e.status IN ('active', 'completed'))::int AS enrolled_count
		FROM training_schedules ts
		LEFT JOIN enrollments e ON e.schedule_id = ts.id
		WHERE ts.course_id = $1 AND ts.status IN ('scheduled', 'ongoing')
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

func scanCourses(rows pgx.Rows) ([]Course, error) {
	var items []Course
	for rows.Next() {
		var c Course
		if err := rows.Scan(
			&c.ID, &c.Code, &c.Slug, &c.Title, &c.Summary, &c.Description, &c.ThumbnailStorageKey,
			&c.Status, &c.Audience, &c.EnrollmentMode, &c.RequireMandatoryLessons, &c.RequireAssessments,
			&c.MinAssessmentScore, &c.RequireAttendance, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan course: %w", err)
		}
		items = append(items, c)
	}
	return items, rows.Err()
}

func normalizeAndValidate(in SaveInput) (SaveInput, *float64, error) {
	out := in
	out.Code = strings.ToUpper(strings.TrimSpace(in.Code))
	out.Slug = strings.ToLower(strings.TrimSpace(in.Slug))
	out.Title = strings.TrimSpace(in.Title)
	out.Summary = strings.TrimSpace(in.Summary)
	out.Description = strings.TrimSpace(in.Description)

	if out.Code == "" {
		return out, nil, fmt.Errorf("%w: kode kursus wajib diisi", ErrValidation)
	}
	if out.Slug == "" {
		out.Slug = toSlug(out.Title)
	}
	if !slugRegex.MatchString(out.Slug) {
		return out, nil, fmt.Errorf("%w: slug hanya boleh berisi huruf kecil, angka, dan tanda hubung (-)", ErrValidation)
	}
	if out.Title == "" {
		return out, nil, fmt.Errorf("%w: judul kursus wajib diisi", ErrValidation)
	}
	for _, chk := range []error{
		validate.MaxLen("kode kursus", out.Code, 50),
		validate.MaxLen("slug kursus", out.Slug, 100),
		validate.MaxLen("judul kursus", out.Title, 200),
		validate.MaxLen("ringkasan kursus", out.Summary, 500),
		validate.MaxLen("deskripsi kursus", out.Description, 10000),
	} {
		if chk != nil {
			return out, nil, fmt.Errorf("%w: %s", ErrValidation, chk.Error())
		}
	}
	if out.Status != "draft" && out.Status != "published" && out.Status != "archived" {
		return out, nil, fmt.Errorf("%w: status kursus tidak valid", ErrValidation)
	}
	if out.Audience != "all" && out.Audience != "internal_only" {
		return out, nil, fmt.Errorf("%w: visibilitas kursus tidak valid", ErrValidation)
	}
	if out.EnrollmentMode != "admin_only" && out.EnrollmentMode != "self_enroll" {
		return out, nil, fmt.Errorf("%w: mode enrollment tidak valid", ErrValidation)
	}

	var minScore *float64
	scoreStr := strings.TrimSpace(in.MinAssessmentScoreStr)
	if scoreStr != "" {
		val, err := strconv.ParseFloat(scoreStr, 64)
		if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || val > 100 {
			return out, nil, fmt.Errorf("%w: nilai minimum kelulusan harus antara 0 hingga 100", ErrValidation)
		}
		minScore = &val
	}
	return out, minScore, nil
}

func toSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

func validateImageMagic(filename string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", ErrInvalidThumbnail
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	detected := http.DetectContentType(data)

	switch ext {
	case ".png":
		if detected != "image/png" {
			return "", ErrInvalidThumbnail
		}
		return ".png", nil
	case ".jpg", ".jpeg":
		if detected != "image/jpeg" {
			return "", ErrInvalidThumbnail
		}
		return ".jpg", nil
	case ".webp":
		if detected != "image/webp" {
			return "", ErrInvalidThumbnail
		}
		return ".webp", nil
	default:
		return "", ErrInvalidThumbnail
	}
}
