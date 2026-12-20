package lesson

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/module"
	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/validate"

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
		SELECT l.id, l.module_id, cm.course_id, l.title, l.content_type, l.body_markdown, l.video_url,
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
	var newlyCompleted []int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var courseID int64
		if err := tx.QueryRow(ctx, `SELECT course_id FROM course_modules WHERE id = $1 FOR SHARE`, moduleID).Scan(&courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock module for lesson create: %w", err)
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
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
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
		var rerr error
		newlyCompleted, rerr = s.recomputeTx(ctx, tx, courseID, ip)
		return rerr
	})
	if err == nil {
		s.afterRecompute(ctx, newlyCompleted)
	}
	return lessonID, err
}

// UpdateLesson updates an existing lesson.
func (s *Service) UpdateLesson(ctx context.Context, actorID, lessonID int64, in SaveLessonInput, ip string) error {
	clean, err := validateLessonInput(in)
	if err != nil {
		return err
	}

	var newlyCompleted []int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var courseID int64
		if err := tx.QueryRow(ctx, `
			SELECT cm.course_id FROM lessons l
			JOIN course_modules cm ON cm.id = l.module_id
			WHERE l.id = $1 FOR UPDATE OF l, cm
		`, lessonID).Scan(&courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock lesson for update: %w", err)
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
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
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
		var rerr error
		newlyCompleted, rerr = s.recomputeTx(ctx, tx, courseID, ip)
		return rerr
	})
	if err == nil {
		s.afterRecompute(ctx, newlyCompleted)
	}
	return err
}

// DeleteLesson removes a lesson and its disk materials unless referenced by learner progress.
func (s *Service) DeleteLesson(ctx context.Context, actorID, lessonID int64, ip string) (courseID int64, err error) {
	var storageKeys []string
	var newlyCompleted []int64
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

		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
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
		var rerr error
		newlyCompleted, rerr = s.recomputeTx(ctx, tx, courseID, ip)
		return rerr
	})
	if err != nil {
		return 0, err
	}
	s.afterRecompute(ctx, newlyCompleted)
	for _, k := range storageKeys {
		deleteOrLog(s.store, k)
	}
	return courseID, nil
}

// MaxUploadBytes reads max_upload_size_mb from system_settings, defaulting to 10 MiB.
func (s *Service) MaxUploadBytes(ctx context.Context) int64 {
	const fallback int64 = 10 << 20
	var val string
	if err := s.pool.QueryRow(ctx, `SELECT value FROM system_settings WHERE key = 'max_upload_size_mb'`).Scan(&val); err != nil {
		slog.Warn("read max_upload_size_mb failed, using fallback", "error", err)
		return fallback
	}
	mb, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64)
	if err != nil || mb <= 0 || mb > 50 {
		slog.Warn("max_upload_size_mb setting invalid, using fallback", "value", val)
		return fallback
	}
	return mb << 20
}

// Upload bounds: explicit limits so a hostile or accidental giant
// filename/title never reaches the database or a Content-Disposition header.
const (
	MaxMaterialTitleRunes    = 200
	MaxMaterialFilenameBytes = 255
)

func cleanMaterialTitle(title, originalFilename string) (string, string, error) {
	safeOrig := filepath.Base(strings.TrimSpace(originalFilename))
	if safeOrig == "." || safeOrig == "/" || safeOrig == "" {
		return "", "", fmt.Errorf("%w: nama file materi tidak valid", ErrValidation)
	}
	if len(safeOrig) > MaxMaterialFilenameBytes {
		return "", "", fmt.Errorf("%w: nama file melebihi %d byte", ErrValidation, MaxMaterialFilenameBytes)
	}
	for _, r := range safeOrig {
		if r < 0x20 || r == 0x7f {
			return "", "", fmt.Errorf("%w: nama file mengandung karakter kontrol", ErrValidation)
		}
	}
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = safeOrig
	}
	if utf8.RuneCountInString(cleanTitle) > MaxMaterialTitleRunes {
		return "", "", fmt.Errorf("%w: judul materi melebihi %d karakter", ErrValidation, MaxMaterialTitleRunes)
	}
	for _, r := range cleanTitle {
		if r < 0x20 || r == 0x7f {
			return "", "", fmt.Errorf("%w: judul materi mengandung karakter kontrol", ErrValidation)
		}
	}
	return cleanTitle, safeOrig, nil
}

// UploadMaterial is the in-memory convenience wrapper (tests, small files).
// The HTTP path uses UploadMaterialStream so a 50 MiB material is never
// held in RAM.
func (s *Service) UploadMaterial(ctx context.Context, actorID, lessonID int64, title, originalFilename string, data []byte, ip string) (int64, error) {
	return s.UploadMaterialStream(ctx, actorID, lessonID, title, originalFilename, bytes.NewReader(data), ip)
}

// UploadMaterialStream validates and stores a material by streaming: the
// upload is spooled to a temp file with a hard size cap, validated from
// disk (magic bytes + OOXML structure), then streamed into storage. Peak
// memory is bounded by copy buffers, not by the file size.
func (s *Service) UploadMaterialStream(ctx context.Context, actorID, lessonID int64, title, originalFilename string, r io.Reader, ip string) (int64, error) {
	maxBytes := s.MaxUploadBytes(ctx)
	cleanTitle, safeOrig, err := cleanMaterialTitle(title, originalFilename)
	if err != nil {
		return 0, err
	}

	// Authorize for THIS lesson's course before spooling up to 50 MiB to
	// a temp file; the in-transaction recheck below still closes the
	// race with instructor removal.
	var courseID int64
	if err := s.pool.QueryRow(ctx, `
		SELECT cm.course_id FROM lessons l
		JOIN course_modules cm ON cm.id = l.module_id
		WHERE l.id = $1
	`, lessonID).Scan(&courseID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrNotFound
		}
		return 0, fmt.Errorf("lookup lesson course for upload: %w", err)
	}
	if err := ensureCanManagePool(ctx, s.pool, actorID, courseID); err != nil {
		return 0, err
	}

	tmp, err := os.CreateTemp("", "inpartner-upload-*")
	if err != nil {
		return 0, fmt.Errorf("spool upload: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	size, err := io.Copy(tmp, io.LimitReader(r, maxBytes+1))
	if err != nil {
		tmp.Close()
		return 0, fmt.Errorf("read upload: %w", err)
	}
	if size == 0 {
		tmp.Close()
		return 0, fmt.Errorf("%w: file materi tidak boleh kosong", ErrValidation)
	}
	if size > maxBytes {
		tmp.Close()
		return 0, ErrFileTooLarge
	}
	ext, mimeType, err := validateUploadReaderAt(safeOrig, tmp, size)
	if err != nil {
		tmp.Close()
		return 0, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		tmp.Close()
		return 0, fmt.Errorf("rewind upload spool: %w", err)
	}
	storageKey, sizeBytes, err := s.store.Save(storage.BucketMaterials, ext, tmp)
	tmp.Close()
	if err != nil {
		return 0, fmt.Errorf("save material file: %w", err)
	}

	var matID int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var courseID int64
		if err := tx.QueryRow(ctx, `
			SELECT cm.course_id FROM lessons l
			JOIN course_modules cm ON cm.id = l.module_id
			WHERE l.id = $1 FOR SHARE OF l, cm
		`, lessonID).Scan(&courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup lesson course for material upload: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		const q = `
			INSERT INTO lesson_materials (lesson_id, title, original_filename, storage_key, mime_type, size_bytes, uploaded_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, q, lessonID, cleanTitle, safeOrig, storageKey, mimeType, sizeBytes, actorID).Scan(&matID); err != nil {
			if database.IsForeignKeyViolation(err) {
				return ErrNotFound
			}
			return fmt.Errorf("insert lesson material: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "lesson_material.uploaded",
			EntityType:  "lesson_material",
			EntityID:    &matID,
			Metadata:    map[string]any{"lesson_id": lessonID, "size_bytes": sizeBytes},
			IPAddress:   ip,
		})
	})
	if err != nil {
		deleteOrLog(s.store, storageKey)
		return 0, err
	}
	return matID, nil
}

// DeleteMaterial removes a material record and its stored file.
func (s *Service) DeleteMaterial(ctx context.Context, actorID, materialID int64, ip string) (lessonID int64, courseID int64, err error) {
	var storageKey string
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		const lookupQ = `
			SELECT lm.lesson_id, cm.course_id, lm.storage_key
			FROM lesson_materials lm
			JOIN lessons l ON l.id = lm.lesson_id
			JOIN course_modules cm ON cm.id = l.module_id
			WHERE lm.id = $1
			FOR UPDATE OF lm
		`
		if err := tx.QueryRow(ctx, lookupQ, materialID).Scan(&lessonID, &courseID, &storageKey); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock material: %w", err)
		}

		if _, err := tx.Exec(ctx, `DELETE FROM lesson_materials WHERE id = $1`, materialID); err != nil {
			return fmt.Errorf("delete material: %w", err)
		}

		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "lesson_material.deleted",
			EntityType:  "lesson_material",
			EntityID:    &materialID,
			Metadata:    map[string]any{"lesson_id": lessonID, "course_id": courseID},
			IPAddress:   ip,
		})
	})
	if err != nil {
		return 0, 0, err
	}
	deleteOrLog(s.store, storageKey)
	return lessonID, courseID, nil
}

// GetMaterialForDownload loads material metadata alongside course/module/lesson publication flags.
func (s *Service) GetMaterialForDownload(ctx context.Context, materialID int64) (MaterialAccessInfo, error) {
	const q = `
		SELECT lm.id, lm.lesson_id, lm.title, lm.original_filename, lm.storage_key, lm.mime_type, lm.size_bytes, lm.created_at,
		       c.id, c.status, c.audience, cm.is_published, l.is_published
		FROM lesson_materials lm
		JOIN lessons l ON l.id = lm.lesson_id
		JOIN course_modules cm ON cm.id = l.module_id
		JOIN courses c ON c.id = cm.course_id
		WHERE lm.id = $1
	`
	var info MaterialAccessInfo
	err := s.pool.QueryRow(ctx, q, materialID).Scan(
		&info.Material.ID, &info.Material.LessonID, &info.Material.Title,
		&info.Material.OriginalFilename, &info.Material.StorageKey, &info.Material.MimeType,
		&info.Material.SizeBytes, &info.Material.CreatedAt,
		&info.CourseID, &info.CourseStatus, &info.CourseAudience, &info.ModulePublished, &info.LessonPublished,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return MaterialAccessInfo{}, ErrNotFound
	}
	if err != nil {
		return MaterialAccessInfo{}, fmt.Errorf("get material access info: %w", err)
	}
	return info, nil
}

// OpenMaterial opens a stored material stream safely.
func (s *Service) OpenMaterial(storageKey string) (io.ReadCloser, error) {
	return s.store.Open(storageKey)
}

// ValidateAndDetectUpload validates allowlisted extensions and inspects
// magic bytes to prevent spoofed/HTML uploads (in-memory variant).
func ValidateAndDetectUpload(filename string, data []byte) (ext, mimeType string, err error) {
	return validateUploadReaderAt(filename, bytes.NewReader(data), int64(len(data)))
}

func validateUploadReaderAt(filename string, ra io.ReaderAt, size int64) (ext, mimeType string, err error) {
	ext = strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	head := make([]byte, 512)
	n, _ := ra.ReadAt(head, 0)
	detected := http.DetectContentType(head[:n])

	switch ext {
	case ".pdf":
		if detected != "application/pdf" {
			return "", "", ErrInvalidFile
		}
		return ".pdf", "application/pdf", nil
	case ".docx":
		if detected != "application/zip" || !validateOOXMLZip(ra, size, "word/document.xml", "wordprocessingml.document.main") {
			return "", "", ErrInvalidFile
		}
		return ".docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", nil
	case ".pptx":
		if detected != "application/zip" || !validateOOXMLZip(ra, size, "ppt/presentation.xml", "presentationml.presentation.main") {
			return "", "", ErrInvalidFile
		}
		return ".pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation", nil
	case ".xlsx":
		if detected != "application/zip" || !validateOOXMLZip(ra, size, "xl/workbook.xml", "spreadsheetml.sheet.main") {
			return "", "", ErrInvalidFile
		}
		return ".xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", nil
	case ".png":
		if detected != "image/png" {
			return "", "", ErrInvalidFile
		}
		return ".png", "image/png", nil
	case ".jpg", ".jpeg":
		if detected != "image/jpeg" {
			return "", "", ErrInvalidFile
		}
		return ".jpg", "image/jpeg", nil
	case ".webp":
		if detected != "image/webp" {
			return "", "", ErrInvalidFile
		}
		return ".webp", "image/webp", nil
	default:
		return "", "", ErrInvalidFile
	}
}

// validateOOXMLZip checks more than entry presence: bounded entry count and
// total uncompressed size (zip-bomb), no absolute/escaping entry names, no
// macro/ActiveX payloads, and [Content_Types].xml must actually declare the
// expected main part content type (a renamed zip with two planted entries
// is not a document).
func validateOOXMLZip(ra io.ReaderAt, size int64, requiredEntry, mainContentType string) bool {
	zr, err := zip.NewReader(ra, size)
	if err != nil || len(zr.File) == 0 || len(zr.File) > 2000 {
		return false
	}
	var totalUncompressed uint64
	// Cap expansion: at most ~20x the archive and 512 MiB absolute.
	expansionCap := uint64(size)*20 + (10 << 20)
	if expansionCap > 512<<20 {
		expansionCap = 512 << 20
	}
	var hasRequired bool
	var contentTypes *zip.File
	for _, f := range zr.File {
		name := f.Name
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") {
			return false
		}
		for _, seg := range strings.Split(name, "/") {
			if seg == ".." {
				return false
			}
		}
		lower := strings.ToLower(name)
		if strings.Contains(lower, "vbaproject") || strings.HasPrefix(lower, "word/macros/") ||
			strings.HasPrefix(lower, "xl/macrosheets/") || strings.Contains(lower, "/activex/") ||
			strings.HasSuffix(lower, ".bin") && strings.Contains(lower, "macro") {
			return false // macro-enabled payload in a macro-free extension
		}
		totalUncompressed += f.UncompressedSize64
		if totalUncompressed > expansionCap {
			return false
		}
		switch name {
		case "[Content_Types].xml":
			contentTypes = f
		case requiredEntry:
			hasRequired = true
		}
	}
	if !hasRequired || contentTypes == nil || contentTypes.UncompressedSize64 > 1<<20 {
		return false
	}
	rc, err := contentTypes.Open()
	if err != nil {
		return false
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return false
	}
	ct := string(raw)
	return strings.Contains(ct, mainContentType) && strings.Contains(ct, "/"+requiredEntry)
}

// ValidateSafeURL allows empty URLs or http/https URLs with a non-empty host.
func ValidateSafeURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: URL harus diawali http:// atau https:// yang valid", ErrValidation)
	}
	return nil
}

func validYouTubeID(id string) bool {
	if len(id) < 6 || len(id) > 20 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func validVimeoID(id string) bool {
	if id == "" || len(id) > 15 {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// SafeVideoEmbedURL converts YouTube or Vimeo URLs to privacy-preserving embed URLs, returning "" if unrecognized.
// IDs are charset-validated so a crafted URL cannot smuggle path/query
// fragments into the embed src.
func SafeVideoEmbedURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "youtu.be":
		id := strings.Trim(u.Path, "/")
		if validYouTubeID(id) {
			return "https://www.youtube-nocookie.com/embed/" + id
		}
	case "www.youtube.com", "youtube.com", "m.youtube.com":
		if u.Path == "/watch" {
			if vid := u.Query().Get("v"); validYouTubeID(vid) {
				return "https://www.youtube-nocookie.com/embed/" + vid
			}
		}
		if strings.HasPrefix(u.Path, "/embed/") {
			id := strings.TrimPrefix(u.Path, "/embed/")
			if validYouTubeID(id) {
				return "https://www.youtube-nocookie.com/embed/" + id
			}
		}
	case "www.youtube-nocookie.com", "youtube-nocookie.com":
		if strings.HasPrefix(u.Path, "/embed/") {
			id := strings.TrimPrefix(u.Path, "/embed/")
			if validYouTubeID(id) {
				return "https://www.youtube-nocookie.com/embed/" + id
			}
		}
	case "vimeo.com", "www.vimeo.com":
		id := strings.Trim(u.Path, "/")
		if validVimeoID(id) {
			return "https://player.vimeo.com/video/" + id
		}
	case "player.vimeo.com":
		if id := strings.TrimPrefix(u.Path, "/video/"); validVimeoID(id) {
			return "https://player.vimeo.com/video/" + id
		}
	}
	return ""
}

func validateLessonInput(in SaveLessonInput) (SaveLessonInput, error) {
	out := in
	out.Title = strings.TrimSpace(in.Title)
	out.BodyMarkdown = strings.TrimSpace(in.BodyMarkdown)
	out.VideoURL = strings.TrimSpace(in.VideoURL)
	out.ExternalURL = strings.TrimSpace(in.ExternalURL)

	if out.Title == "" {
		return out, fmt.Errorf("%w: judul pelajaran wajib diisi", ErrValidation)
	}
	for _, chk := range []error{
		validate.MaxLen("judul pelajaran", out.Title, 200),
		validate.MaxLen("isi pelajaran", out.BodyMarkdown, 100000),
		validate.MaxLen("URL video", out.VideoURL, 2048),
		validate.MaxLen("URL eksternal", out.ExternalURL, 2048),
	} {
		if chk != nil {
			return out, fmt.Errorf("%w: %s", ErrValidation, chk.Error())
		}
	}
	switch out.ContentType {
	case "article", "video_embed", "document", "link", "mixed":
	default:
		return out, fmt.Errorf("%w: tipe konten pelajaran tidak valid", ErrValidation)
	}
	if err := ValidateSafeURL(out.VideoURL); err != nil {
		return out, err
	}
	if err := ValidateSafeURL(out.ExternalURL); err != nil {
		return out, err
	}
	if out.SortOrder <= 0 {
		out.SortOrder = 1
	}
	return out, nil
}

// deleteOrLog removes a storage file, logging failures as orphans instead of
// silently swallowing them. The database remains the source of truth, so a
// cleanup failure never fails the already-committed operation.
func deleteOrLog(store *storage.LocalStore, key string) {
	if err := store.Delete(key); err != nil {
		slog.Error("cleanup storage file failed; file orphaned", "storage_key", key, "error", err)
	}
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

// ensureCanManageTx re-checks course management rights inside the mutation
// transaction (closing the handler check-then-act race with instructor
// removal) for EVERY actor, mirroring course.CanManageCourse: an active
// admin, or an active instructor still assigned to the course. There is
// no trusted-internal-caller bypass: a service mutation with an actorID
// that could not pass the handler check fails here too.
type manageQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func ensureCanManagePool(ctx context.Context, q manageQuerier, actorID, courseID int64) error {
	return ensureCanManage(ctx, q, actorID, courseID)
}

func ensureCanManageTx(ctx context.Context, tx pgx.Tx, actorID, courseID int64) error {
	return ensureCanManage(ctx, tx, actorID, courseID)
}

func ensureCanManage(ctx context.Context, tx manageQuerier, actorID, courseID int64) error {
	var isActive, isAdmin, isInstructor, assigned bool
	err := tx.QueryRow(ctx, `
		SELECT
		  COALESCE((SELECT status = 'active' FROM users WHERE id = $1), FALSE),
		  EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		          WHERE ur.user_id = $1 AND r.code IN ('super_admin', 'learning_admin')),
		  EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		          WHERE ur.user_id = $1 AND r.code = 'instructor'),
		  EXISTS (SELECT 1 FROM course_instructors WHERE course_id = $2 AND user_id = $1)
	`, actorID, courseID).Scan(&isActive, &isAdmin, &isInstructor, &assigned)
	if err != nil {
		return fmt.Errorf("recheck course management rights: %w", err)
	}
	if !isActive || (!isAdmin && !(isInstructor && assigned)) {
		return ErrForbiddenManage
	}
	return nil
}
