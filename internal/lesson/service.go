package lesson

import (
	"context"
	"errors"
	"fmt"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/module"
	"inpartner-lms/internal/storage"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound        = errors.New("pelajaran atau materi tidak ditemukan")
	ErrInUse           = errors.New("pelajaran tidak dapat dihapus karena sudah memiliki progres peserta")
	ErrValidation      = errors.New("data pelajaran tidak valid")
	ErrForbiddenManage = errors.New("Anda tidak ditugaskan pada kursus ini")
	ErrInvalidFile     = errors.New("tipe file tidak diizinkan atau isi file tidak cocok dengan ekstensinya")
	ErrFileTooLarge    = errors.New("ukuran file melebihi batas maksimum yang diizinkan")
)

// EnrollmentChecker verifies whether userID has an active or completed enrollment in courseID.
type EnrollmentChecker interface {
	IsEnrolled(ctx context.Context, userID, courseID int64) (bool, error)
}

// Lesson represents a lessons row joined with its parent course_id.
type Lesson struct {
	ID           int64
	ModuleID     int64
	CourseID     int64
	Title        string
	ContentType  string
	BodyMarkdown string
	VideoURL     string
	ExternalURL  string
	SortOrder    int
	IsMandatory  bool
	IsPublished  bool
	Materials    []Material
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Material represents an uploaded lesson_materials row.
type Material struct {
	ID               int64
	LessonID         int64
	Title            string
	OriginalFilename string
	StorageKey       string
	MimeType         string
	SizeBytes        int64
	CreatedAt        time.Time
}

// MaterialAccessInfo adds course/module/lesson publication metadata for download authorization.
type MaterialAccessInfo struct {
	Material        Material
	CourseID        int64
	CourseStatus    string
	CourseAudience  string
	ModulePublished bool
	LessonPublished bool
}

// CurriculumModule bundles a module with its ordered lessons and attached materials.
type CurriculumModule struct {
	Module  module.Module
	Lessons []Lesson
}

// SaveLessonInput holds fields for creating or updating a lesson.
type SaveLessonInput struct {
	Title        string
	ContentType  string
	BodyMarkdown string
	VideoURL     string
	ExternalURL  string
	SortOrder    int
	IsMandatory  bool
	IsPublished  bool
}

// Service manages lessons and non-public lesson materials.
type Service struct {
	pool       *pgxpool.Pool
	store      *storage.LocalStore
	recomputer CompletionRecomputer
}

// NewService constructs a lesson Service.
func NewService(pool *pgxpool.Pool, store *storage.LocalStore) *Service {
	return &Service{pool: pool, store: store}
}

// ListCurriculum returns ordered modules, lessons, and materials for courseID.
func (s *Service) ListCurriculum(ctx context.Context, courseID int64, publishedOnly bool) ([]CurriculumModule, error) {
	const modQ = `
		SELECT id, course_id, title, description, sort_order, is_published, created_at, updated_at
		FROM course_modules
		WHERE course_id = $1 AND ($2::bool = FALSE OR is_published = TRUE)
		ORDER BY sort_order ASC, id ASC
	`
	mRows, err := s.pool.Query(ctx, modQ, courseID, publishedOnly)
	if err != nil {
		return nil, fmt.Errorf("list curriculum modules: %w", err)
	}
	defer mRows.Close()

	var result []CurriculumModule
	modIdx := make(map[int64]int)
	for mRows.Next() {
		var m module.Module
		if err := mRows.Scan(&m.ID, &m.CourseID, &m.Title, &m.Description, &m.SortOrder, &m.IsPublished, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan curriculum module: %w", err)
		}
		modIdx[m.ID] = len(result)
		result = append(result, CurriculumModule{Module: m})
	}
	if err := mRows.Err(); err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return result, nil
	}

	const lesQ = `
		SELECT l.id, l.module_id, cm.course_id, l.title, l.content_type, '' AS body_markdown, l.video_url,
		       l.external_url, l.sort_order, l.is_mandatory, l.is_published, l.created_at, l.updated_at
		FROM lessons l
		JOIN course_modules cm ON cm.id = l.module_id
		WHERE cm.course_id = $1
		  AND ($2::bool = FALSE OR (cm.is_published = TRUE AND l.is_published = TRUE))
		ORDER BY l.sort_order ASC, l.id ASC
	`
	lRows, err := s.pool.Query(ctx, lesQ, courseID, publishedOnly)
	if err != nil {
		return nil, fmt.Errorf("list curriculum lessons: %w", err)
	}
	defer lRows.Close()

	lessonLoc := make(map[int64][2]int)
	lessonIDs := make([]int64, 0)
	for lRows.Next() {
		var l Lesson
		if err := lRows.Scan(
			&l.ID, &l.ModuleID, &l.CourseID, &l.Title, &l.ContentType, &l.BodyMarkdown, &l.VideoURL,
			&l.ExternalURL, &l.SortOrder, &l.IsMandatory, &l.IsPublished, &l.CreatedAt, &l.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan curriculum lesson: %w", err)
		}
		if idx, ok := modIdx[l.ModuleID]; ok {
			lIdx := len(result[idx].Lessons)
			result[idx].Lessons = append(result[idx].Lessons, l)
			lessonLoc[l.ID] = [2]int{idx, lIdx}
			lessonIDs = append(lessonIDs, l.ID)
		}
	}
	if err := lRows.Err(); err != nil {
		return nil, err
	}

	if len(lessonIDs) > 0 {
		const matQ = `
			SELECT id, lesson_id, title, original_filename, storage_key, mime_type, size_bytes, created_at
			FROM lesson_materials
			WHERE lesson_id = ANY($1)
			ORDER BY created_at ASC, id ASC
		`
		matRows, err := s.pool.Query(ctx, matQ, lessonIDs)
		if err != nil {
			return nil, fmt.Errorf("list curriculum materials: %w", err)
		}
		defer matRows.Close()

		for matRows.Next() {
			var mat Material
			if err := matRows.Scan(
				&mat.ID, &mat.LessonID, &mat.Title, &mat.OriginalFilename,
				&mat.StorageKey, &mat.MimeType, &mat.SizeBytes, &mat.CreatedAt,
			); err != nil {
				return nil, fmt.Errorf("scan material: %w", err)
			}
			if loc, ok := lessonLoc[mat.LessonID]; ok {
				result[loc[0]].Lessons[loc[1]].Materials = append(result[loc[0]].Lessons[loc[1]].Materials, mat)
			}
		}
		if err := matRows.Err(); err != nil {
			return nil, err
		}
	}

	return result, nil
}

// GetLesson fetches a single lesson with its course_id and attached materials.
func (s *Service) GetLesson(ctx context.Context, lessonID int64) (Lesson, error) {
	const q = `
		SELECT l.id, l.module_id, cm.course_id, l.title, l.content_type, l.body_markdown, l.video_url,
		       l.external_url, l.sort_order, l.is_mandatory, l.is_published, l.created_at, l.updated_at
		FROM lessons l
		JOIN course_modules cm ON cm.id = l.module_id
		WHERE l.id = $1
	`
	var l Lesson
	err := s.pool.QueryRow(ctx, q, lessonID).Scan(
		&l.ID, &l.ModuleID, &l.CourseID, &l.Title, &l.ContentType, &l.BodyMarkdown, &l.VideoURL,
		&l.ExternalURL, &l.SortOrder, &l.IsMandatory, &l.IsPublished, &l.CreatedAt, &l.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Lesson{}, ErrNotFound
	}
	if err != nil {
		return Lesson{}, fmt.Errorf("get lesson: %w", err)
	}

	const matQ = `
		SELECT id, lesson_id, title, original_filename, storage_key, mime_type, size_bytes, created_at
		FROM lesson_materials
		WHERE lesson_id = $1
		ORDER BY created_at ASC, id ASC
	`
	rows, err := s.pool.Query(ctx, matQ, lessonID)
	if err != nil {
		return Lesson{}, fmt.Errorf("list lesson materials: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var mat Material
		if err := rows.Scan(&mat.ID, &mat.LessonID, &mat.Title, &mat.OriginalFilename, &mat.StorageKey, &mat.MimeType, &mat.SizeBytes, &mat.CreatedAt); err != nil {
			return Lesson{}, fmt.Errorf("scan lesson material: %w", err)
		}
		l.Materials = append(l.Materials, mat)
	}
	return l, rows.Err()
}

// CreateLesson inserts a lesson inside moduleID.
func (s *Service) CreateLesson(ctx context.Context, actorID, moduleID int64, in SaveLessonInput, ip string) (int64, error) {
	clean, err := validateLessonInput(in)
	if err != nil {
		return 0, err
	}

	var lessonID int64
	var recomputeCourseID int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var courseID int64
		if err := tx.QueryRow(ctx, `SELECT course_id FROM course_modules WHERE id = $1 FOR SHARE`, moduleID).Scan(&courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock module for lesson create: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		const q = `
			INSERT INTO lessons (module_id, course_id, title, content_type, body_markdown, video_url, external_url, sort_order, is_mandatory, is_published)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, q,
			moduleID, courseID, clean.Title, clean.ContentType, clean.BodyMarkdown, clean.VideoURL,
			clean.ExternalURL, clean.SortOrder, clean.IsMandatory, clean.IsPublished,
		).Scan(&lessonID); err != nil {
			if database.IsForeignKeyViolation(err) {
				return ErrNotFound
			}
			return fmt.Errorf("insert lesson: %w", err)
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "lesson.created",
			EntityType:  "lesson",
			EntityID:    &lessonID,
			Metadata:    map[string]any{"module_id": moduleID, "course_id": courseID},
			IPAddress:   ip,
		}); err != nil {
			return err
		}
		if clean.IsPublished && clean.IsMandatory {
			recomputeCourseID = courseID
		}
		return nil
	})
	if err == nil && recomputeCourseID > 0 {
		if rerr := s.recomputeAfterCommit(ctx, recomputeCourseID, ip); rerr != nil {
			return lessonID, rerr
		}
	}
	return lessonID, err
}

// UpdateLesson updates an existing lesson.
func (s *Service) UpdateLesson(ctx context.Context, actorID, lessonID int64, in SaveLessonInput, ip string) error {
	clean, err := validateLessonInput(in)
	if err != nil {
		return err
	}

	var needsRecompute bool
	var recomputeCourseID int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			courseID       int64
			curIsMandatory bool
			curIsPublished bool
		)
		if err := tx.QueryRow(ctx, `
			SELECT cm.course_id, l.is_mandatory, l.is_published FROM lessons l
			JOIN course_modules cm ON cm.id = l.module_id
			WHERE l.id = $1 FOR UPDATE OF l, cm
		`, lessonID).Scan(&courseID, &curIsMandatory, &curIsPublished); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock lesson for update: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		const q = `
			UPDATE lessons
			SET title = $1, content_type = $2, body_markdown = $3, video_url = $4, external_url = $5,
			    sort_order = $6, is_mandatory = $7, is_published = $8, updated_at = NOW()
			WHERE id = $9
		`
		if _, err := tx.Exec(ctx, q,
			clean.Title, clean.ContentType, clean.BodyMarkdown, clean.VideoURL, clean.ExternalURL,
			clean.SortOrder, clean.IsMandatory, clean.IsPublished, lessonID,
		); err != nil {
			return fmt.Errorf("update lesson: %w", err)
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "lesson.updated",
			EntityType:  "lesson",
			EntityID:    &lessonID,
			Metadata:    map[string]any{"course_id": courseID, "is_mandatory": clean.IsMandatory, "is_published": clean.IsPublished},
			IPAddress:   ip,
		}); err != nil {
			return err
		}
		// Only mandatory/publish changes affect completion eligibility;
		// content/title/order edits must not trigger a full course recompute.
		if clean.IsMandatory != curIsMandatory || clean.IsPublished != curIsPublished {
			needsRecompute = true
			recomputeCourseID = courseID
		}
		return nil
	})
	if err == nil && needsRecompute {
		return s.recomputeAfterCommit(ctx, recomputeCourseID, ip)
	}
	return err
}

// DeleteLesson removes a lesson and its disk materials unless referenced by learner progress.
func (s *Service) DeleteLesson(ctx context.Context, actorID, lessonID int64, ip string) (courseID int64, err error) {
	var storageKeys []string
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			SELECT cm.course_id
			FROM lessons l
			JOIN course_modules cm ON cm.id = l.module_id
			WHERE l.id = $1
			FOR UPDATE OF l, cm
		`, lessonID).Scan(&courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup lesson course: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}

		rows, err := tx.Query(ctx, `SELECT storage_key FROM lesson_materials WHERE lesson_id = $1`, lessonID)
		if err != nil {
			return fmt.Errorf("list lesson materials for delete: %w", err)
		}
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				rows.Close()
				return err
			}
			storageKeys = append(storageKeys, k)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `DELETE FROM lessons WHERE id = $1`, lessonID); err != nil {
			if database.IsForeignKeyViolation(err) {
				return ErrInUse
			}
			return fmt.Errorf("delete lesson: %w", err)
		}

		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "lesson.deleted",
			EntityType:  "lesson",
			EntityID:    &lessonID,
			Metadata:    map[string]any{"course_id": courseID},
			IPAddress:   ip,
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, k := range storageKeys {
		deleteOrLog(s.store, k)
	}
	if err := s.recomputeAfterCommit(ctx, courseID, ip); err != nil {
		return courseID, err
	}
	return courseID, nil
}
