package course

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/validate"
	"log/slog"
	"strings"
)

// ListAdmin returns filtered courses for admin management.
func (s *Service) ListAdmin(ctx context.Context, f ListFilter) ([]Course, int, error) {
	if f.Page < 1 {
		f.Page = 1
	} else if f.Page > 1000 {
		f.Page = 1000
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

// ListAllMinimal returns courses ordered by title for dropdown selectors (capped at 500).
func (s *Service) ListAllMinimal(ctx context.Context) ([]Course, error) {
	const q = `
		SELECT id, code, slug, title, summary, description, COALESCE(thumbnail_storage_key, ''),
		       status, audience, enrollment_mode, require_mandatory_lessons, require_assessments,
		       min_assessment_score::float8, require_attendance, created_at, updated_at
		FROM courses
		ORDER BY title ASC, id ASC
		LIMIT 500
	`
	rows, err := s.pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list minimal courses: %w", err)
	}
	defer rows.Close()
	return scanCourses(rows)
}

// CompletionPolicyWarnings returns actionable warnings when a course's
// completion policy cannot currently be satisfied by learners (for example,
// requiring assessments when zero required assessments are published).
func (s *Service) CompletionPolicyWarnings(ctx context.Context, c Course) ([]string, error) {
	if !c.RequireMandatoryLessons && !c.RequireAssessments && !c.RequireAttendance {
		return []string{"Minimal satu syarat kelulusan harus diaktifkan agar peserta dapat lulus."}, nil
	}

	var (
		mandatoryLessons    int
		requiredAssessments int
	)
	const q = `
		SELECT
			(SELECT COUNT(*)::int
			 FROM lessons l
			 JOIN course_modules cm ON cm.id = l.module_id
			 WHERE cm.course_id = $1
			   AND cm.is_published = TRUE
			   AND l.is_published = TRUE
			   AND l.is_mandatory = TRUE),
			(SELECT COUNT(*)::int
			 FROM assessments a
			 WHERE a.course_id = $1
			   AND a.is_published = TRUE
			   AND a.is_required = TRUE)
	`
	if err := s.pool.QueryRow(ctx, q, c.ID).Scan(&mandatoryLessons, &requiredAssessments); err != nil {
		return nil, fmt.Errorf("check course publish readiness: %w", err)
	}

	var warnings []string
	if c.RequireMandatoryLessons && mandatoryLessons == 0 {
		warnings = append(warnings, "Kebijakan kelulusan mewajibkan materi wajib, tetapi kursus ini belum memiliki pelajaran wajib yang dipublikasikan. Peserta belum dapat lulus.")
	}
	if c.RequireAssessments && requiredAssessments == 0 {
		warnings = append(warnings, "Kebijakan kelulusan mewajibkan asesmen, tetapi kursus ini belum memiliki asesmen wajib yang dipublikasikan. Peserta belum dapat lulus.")
	}
	return warnings, nil
}

// Create creates a new course with completion policy settings.
func (s *Service) Create(ctx context.Context, actorID int64, in SaveInput, ip string) (int64, error) {
	parsed, minScore, err := normalizeAndValidate(in)
	if err != nil {
		return 0, err
	}

	var courseID int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := ensureAdminTx(ctx, tx, actorID); err != nil {
			return err
		}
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

// ThumbnailUpload is a validated-in-service thumbnail replacement.
type ThumbnailUpload struct {
	Filename string
	Data     []byte
}

// UpdateWithThumbnail updates course metadata and, when thumb is non-nil,
// replaces the thumbnail in the same database transaction. Validation and
// the file save happen before the transaction, so a rejected thumbnail never
// leaves metadata half-updated. The old file is deleted only after commit;
// a failed cleanup is logged as an orphan, not reported as update failure.
func (s *Service) UpdateWithThumbnail(ctx context.Context, actorID, courseID int64, in SaveInput, thumb *ThumbnailUpload, ip string) error {
	parsed, minScore, err := normalizeAndValidate(in)
	if err != nil {
		return err
	}

	var newKey string
	if thumb != nil {
		ext, err := validateImageMagic(thumb.Filename, thumb.Data)
		if err != nil {
			return err
		}
		// Normalize before storing: EXIF orientation applied, metadata
		// stripped, animated images rejected, intrinsic width encoded
		// in the key for honest srcset descriptors.
		stored, storedExt, err := prepareThumbnailUpload(ext, thumb.Data)
		if err != nil {
			return err
		}
		thumb.Data = stored
		newKey, _, err = s.store.Save(storage.BucketThumbnails, storedExt, bytes.NewReader(stored))
		if err != nil {
			return fmt.Errorf("save thumbnail file: %w", err)
		}
		// Resize variants at upload time; a PNG/JPEG that does not
		// actually decode is rejected here, before any DB write.
		if err := generateThumbnailVariants(s.store, newKey, thumb.Data); err != nil {
			_ = deleteThumbnailFiles(s.store, newKey)
			return err
		}
	}

	var oldKey string
	var newlyCompleted []int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var oldStatus, oldAudience string
		var oldReqLessons, oldReqAssess, oldReqAttend bool
		var oldMinScore *float64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(thumbnail_storage_key, ''), status, audience, require_mandatory_lessons, require_assessments, require_attendance, min_assessment_score::float8 FROM courses WHERE id = $1 FOR UPDATE`, courseID).Scan(&oldKey, &oldStatus, &oldAudience, &oldReqLessons, &oldReqAssess, &oldReqAttend, &oldMinScore); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock course for update: %w", err)
		}
		if err := ensureAdminTx(ctx, tx, actorID); err != nil {
			return err
		}
		const q = `
			UPDATE courses
			SET code = $1, slug = $2, title = $3, summary = $4, description = $5,
			    status = $6, audience = $7, enrollment_mode = $8,
			    require_mandatory_lessons = $9, require_assessments = $10,
			    min_assessment_score = $11, require_attendance = $12,
			    thumbnail_storage_key = CASE WHEN $13 = '' THEN thumbnail_storage_key ELSE $13 END,
			    updated_at = NOW()
			WHERE id = $14
		`
		if _, err := tx.Exec(ctx, q,
			parsed.Code, parsed.Slug, parsed.Title, parsed.Summary, parsed.Description,
			parsed.Status, parsed.Audience, parsed.EnrollmentMode,
			parsed.RequireMandatoryLessons, parsed.RequireAssessments, minScore, parsed.RequireAttendance,
			newKey, courseID,
		); err != nil {
			if database.IsUniqueViolation(err) {
				return ErrDuplicateCodeOrSlug
			}
			return fmt.Errorf("update course: %w", err)
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "course.updated",
			EntityType:  "course",
			EntityID:    &courseID,
			Metadata:    map[string]any{"code": parsed.Code, "status": parsed.Status},
			IPAddress:   ip,
		}); err != nil {
			return err
		}
		if thumb != nil {
			if err := audit.Write(ctx, tx, audit.Entry{
				ActorUserID: &actorID,
				Action:      "course.thumbnail_updated",
				EntityType:  "course",
				EntityID:    &courseID,
				IPAddress:   ip,
			}); err != nil {
				return err
			}
		}
		// Every completion-relevant change recomputes: status, audience,
		// requirement flags, AND the minimum assessment score (previously
		// missed, so lowering it never completed anyone until some other
		// event happened to re-evaluate).
		minScoreChanged := (oldMinScore == nil) != (minScore == nil) ||
			(oldMinScore != nil && minScore != nil && *oldMinScore != *minScore)
		if oldStatus != parsed.Status || oldAudience != parsed.Audience ||
			oldReqLessons != parsed.RequireMandatoryLessons ||
			oldReqAssess != parsed.RequireAssessments || oldReqAttend != parsed.RequireAttendance ||
			minScoreChanged {
			var rerr error
			newlyCompleted, rerr = s.recomputeTx(ctx, tx, courseID, ip)
			if rerr != nil {
				return rerr
			}
		}
		return nil
	})
	if err != nil {
		if newKey != "" {
			if delErr := deleteThumbnailFiles(s.store, newKey); delErr != nil {
				slog.Error("cleanup orphan thumbnail after failed update", "course_id", courseID, "storage_key", newKey, "error", delErr)
			}
		}
		return err
	}

	s.afterRecompute(ctx, newlyCompleted)
	if thumb != nil && oldKey != "" && oldKey != newKey {
		if delErr := deleteThumbnailFiles(s.store, oldKey); delErr != nil {
			slog.Error("cleanup replaced thumbnail failed; file orphaned", "course_id", courseID, "storage_key", oldKey, "error", delErr)
		}
	}
	return nil
}

// UpdateStatus transitions a course between draft, published, and archived.
func (s *Service) UpdateStatus(ctx context.Context, actorID, courseID int64, newStatus, ip string) error {
	if newStatus != "draft" && newStatus != "published" && newStatus != "archived" {
		return fmt.Errorf("%w: status kursus tidak valid", ErrValidation)
	}

	var newlyCompleted []int64
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var curStatus string
		if err := tx.QueryRow(ctx, `SELECT status FROM courses WHERE id = $1 FOR UPDATE`, courseID).Scan(&curStatus); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock course for status update: %w", err)
		}
		if err := ensureAdminTx(ctx, tx, actorID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE courses SET status = $1, updated_at = NOW() WHERE id = $2`, newStatus, courseID); err != nil {
			return fmt.Errorf("update course status: %w", err)
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "course.status_changed",
			EntityType:  "course",
			EntityID:    &courseID,
			Metadata:    map[string]any{"status": newStatus},
			IPAddress:   ip,
		}); err != nil {
			return err
		}
		if curStatus != newStatus {
			var rerr error
			newlyCompleted, rerr = s.recomputeTx(ctx, tx, courseID, ip)
			return rerr
		}
		return nil
	})
	if err == nil {
		s.afterRecompute(ctx, newlyCompleted)
	}
	return err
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
