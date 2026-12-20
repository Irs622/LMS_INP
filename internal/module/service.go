package module

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/validate"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound   = errors.New("modul tidak ditemukan")
	ErrInUse      = errors.New("modul tidak dapat dihapus karena pelajarannya sudah memiliki riwayat progres peserta")
	ErrValidation = errors.New("data modul tidak valid")
)

// Module represents a course_modules row.
type Module struct {
	ID          int64
	CourseID    int64
	Title       string
	Description string
	SortOrder   int
	IsPublished bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// FileDeleter removes orphaned stored material files after a module is deleted.
type FileDeleter interface {
	Delete(storageKey string) error
}

// Service manages course modules.
type Service struct {
	pool  *pgxpool.Pool
	store FileDeleter
}

// NewService constructs a module Service.
func NewService(pool *pgxpool.Pool, store FileDeleter) *Service {
	return &Service{pool: pool, store: store}
}

// ListByCourse returns modules for courseID ordered by sort_order.
func (s *Service) ListByCourse(ctx context.Context, courseID int64, publishedOnly bool) ([]Module, error) {
	const q = `
		SELECT id, course_id, title, description, sort_order, is_published, created_at, updated_at
		FROM course_modules
		WHERE course_id = $1 AND ($2::bool = FALSE OR is_published = TRUE)
		ORDER BY sort_order ASC, id ASC
	`
	rows, err := s.pool.Query(ctx, q, courseID, publishedOnly)
	if err != nil {
		return nil, fmt.Errorf("list modules: %w", err)
	}
	defer rows.Close()

	var items []Module
	for rows.Next() {
		var m Module
		if err := rows.Scan(&m.ID, &m.CourseID, &m.Title, &m.Description, &m.SortOrder, &m.IsPublished, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan module: %w", err)
		}
		items = append(items, m)
	}
	return items, rows.Err()
}

// GetByID fetches a module by ID.
func (s *Service) GetByID(ctx context.Context, id int64) (Module, error) {
	const q = `
		SELECT id, course_id, title, description, sort_order, is_published, created_at, updated_at
		FROM course_modules
		WHERE id = $1
	`
	var m Module
	err := s.pool.QueryRow(ctx, q, id).Scan(&m.ID, &m.CourseID, &m.Title, &m.Description, &m.SortOrder, &m.IsPublished, &m.CreatedAt, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Module{}, ErrNotFound
	}
	if err != nil {
		return Module{}, fmt.Errorf("get module: %w", err)
	}
	return m, nil
}

func checkModuleLengths(title, description string) error {
	for _, chk := range []error{
		validate.MaxLen("judul modul", title, 200),
		validate.MaxLen("deskripsi modul", strings.TrimSpace(description), 5000),
	} {
		if chk != nil {
			return fmt.Errorf("%w: %s", ErrValidation, chk.Error())
		}
	}
	return nil
}

// Create inserts a new module into courseID.
func (s *Service) Create(ctx context.Context, actorID, courseID int64, title, description string, sortOrder int, isPublished bool, ip string) (int64, error) {
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		return 0, fmt.Errorf("%w: judul modul wajib diisi", ErrValidation)
	}
	if err := checkModuleLengths(cleanTitle, description); err != nil {
		return 0, err
	}
	if sortOrder <= 0 {
		sortOrder = 1
	}

	var moduleID int64
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		const q = `
			INSERT INTO course_modules (course_id, title, description, sort_order, is_published)
			VALUES ($1, $2, $3, $4, $5)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, q, courseID, cleanTitle, strings.TrimSpace(description), sortOrder, isPublished).Scan(&moduleID); err != nil {
			if database.IsForeignKeyViolation(err) {
				return ErrNotFound
			}
			return fmt.Errorf("insert module: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "module.created",
			EntityType:  "course_module",
			EntityID:    &moduleID,
			Metadata:    map[string]any{"course_id": courseID, "title": cleanTitle},
			IPAddress:   ip,
		})
	})
	if err != nil {
		return 0, err
	}
	return moduleID, nil
}

// Update modifies a module's title, description, order, and published status.
func (s *Service) Update(ctx context.Context, actorID, moduleID int64, title, description string, sortOrder int, isPublished bool, ip string) error {
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		return fmt.Errorf("%w: judul modul wajib diisi", ErrValidation)
	}
	if err := checkModuleLengths(cleanTitle, description); err != nil {
		return err
	}
	if sortOrder <= 0 {
		return fmt.Errorf("%w: urutan modul harus lebih dari 0", ErrValidation)
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		const q = `
			UPDATE course_modules
			SET title = $1, description = $2, sort_order = $3, is_published = $4, updated_at = NOW()
			WHERE id = $5
		`
		tag, err := tx.Exec(ctx, q, cleanTitle, strings.TrimSpace(description), sortOrder, isPublished, moduleID)
		if err != nil {
			return fmt.Errorf("update module: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "module.updated",
			EntityType:  "course_module",
			EntityID:    &moduleID,
			Metadata:    map[string]any{"title": cleanTitle},
			IPAddress:   ip,
		})
	})
}

// Delete removes a module and its physical material files unless its lessons already have recorded learner progress.
func (s *Service) Delete(ctx context.Context, actorID, moduleID int64, ip string) (int64, error) {
	var courseID int64
	var storageKeys []string
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT lm.storage_key
			FROM lesson_materials lm
			JOIN lessons l ON l.id = lm.lesson_id
			WHERE l.module_id = $1
		`, moduleID)
		if err != nil {
			return fmt.Errorf("list module material keys: %w", err)
		}
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				rows.Close()
				return fmt.Errorf("scan module material key: %w", err)
			}
			storageKeys = append(storageKeys, k)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		err = tx.QueryRow(ctx, `DELETE FROM course_modules WHERE id = $1 RETURNING course_id`, moduleID).Scan(&courseID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			if database.IsForeignKeyViolation(err) {
				return ErrInUse
			}
			return fmt.Errorf("delete module: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "module.deleted",
			EntityType:  "course_module",
			EntityID:    &moduleID,
			Metadata:    map[string]any{"course_id": courseID},
			IPAddress:   ip,
		})
	})
	if err != nil {
		return 0, err
	}
	if s.store != nil {
		for _, k := range storageKeys {
			deleteOrLog(s.store, k)
		}
	}
	return courseID, nil
}

// deleteOrLog removes a storage file, logging failures as orphans instead of
// silently swallowing them. The database remains the source of truth, so a
// cleanup failure never fails the already-committed operation.
func deleteOrLog(store FileDeleter, key string) {
	if err := store.Delete(key); err != nil {
		slog.Error("cleanup storage file failed; file orphaned", "storage_key", key, "error", err)
	}
}
