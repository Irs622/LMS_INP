package course

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/web"
	"regexp"
	"sync"
	"time"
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
	// Cursor is the opaque keyset position from the previous page
	// (infinite scroll). Empty means plain page/OFFSET navigation.
	Cursor string
	// CardsOnly skips the topics and aggregate-count queries: the
	// infinite-scroll partial renders neither, so it should not pay
	// for them on every scroll step.
	CardsOnly bool
}

// CatalogCard holds enriched course metadata rendered on the catalog grid.
type CatalogCard struct {
	Course         Course
	Topic          string
	DurationLabel  string
	Instructor     string
	HasSeatCap     bool
	RemainingSeats int
	SeatLabel      string
	ImageURL       string
	ImageSrcSet    string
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
	// HasMore/NextCursor drive infinite scroll: HasMore is proven by
	// fetching one row past the page, NextCursor is that page's
	// keyset continuation.
	HasMore    bool
	NextCursor string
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
	pool       *pgxpool.Pool
	store      *storage.LocalStore
	recomputer CompletionRecomputer

	topicsMu    sync.Mutex
	topicsCache map[string]topicsCacheEntry

	landingMu    sync.RWMutex
	landingCache map[string]landingCacheEntry
	nowFunc      func() time.Time
}

type topicsCacheEntry struct {
	topics  []string
	expires time.Time
}

type landingCacheEntry struct {
	items   []web.LandingCourse
	err     error
	expires time.Time
}

const (
	landingCacheTTL       = 20 * time.Second
	landingErrorCacheTTL  = 5 * time.Second
	maxTopicsCacheEntries = 512
)

func (s *Service) now() time.Time {
	if s.nowFunc != nil {
		return s.nowFunc()
	}
	return time.Now()
}

// NewService constructs a course Service.
func NewService(pool *pgxpool.Pool, store *storage.LocalStore) *Service {
	return &Service{pool: pool, store: store}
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

// CompletionRecomputer re-evaluates enrollment completion after policy or
// content changes (progress.Service). Optional: nil disables recompute.
type CompletionRecomputer interface {
	RecomputeCourseTx(ctx context.Context, tx pgx.Tx, courseID int64, ip string) ([]int64, int, error)
	AfterCompletionCommit(ctx context.Context, enrollmentIDs ...int64)
}

// SetCompletionRecomputer wires the progress service after construction
// (avoids an import cycle / construction-order problem in main).
func (s *Service) SetCompletionRecomputer(r CompletionRecomputer) { s.recomputer = r }

func (s *Service) recomputeTx(ctx context.Context, tx pgx.Tx, courseID int64, ip string) ([]int64, error) {
	if s.recomputer == nil {
		return nil, nil
	}
	newly, _, err := s.recomputer.RecomputeCourseTx(ctx, tx, courseID, ip)
	return newly, err
}

func (s *Service) afterRecompute(ctx context.Context, newly []int64) {
	if s.recomputer != nil && len(newly) > 0 {
		s.recomputer.AfterCompletionCommit(ctx, newly...)
	}
}

// ThumbnailMeta is the minimal course projection the thumbnail handler
// needs for authorization and cache validation, instead of loading the
// whole course row on every image request.
type ThumbnailMeta struct {
	Status     string
	Audience   string
	StorageKey string
}

// GetThumbnailMeta loads only status/audience/thumbnail key by ID.
func (s *Service) GetThumbnailMeta(ctx context.Context, id int64) (ThumbnailMeta, error) {
	var m ThumbnailMeta
	err := s.pool.QueryRow(ctx, `
		SELECT status, audience, COALESCE(thumbnail_storage_key, '')
		FROM courses WHERE id = $1`, id).Scan(&m.Status, &m.Audience, &m.StorageKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return ThumbnailMeta{}, ErrNotFound
	}
	if err != nil {
		return ThumbnailMeta{}, fmt.Errorf("get thumbnail meta: %w", err)
	}
	return m, nil
}
