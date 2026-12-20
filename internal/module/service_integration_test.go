package module

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
)

type recordingFileDeleter struct {
	deleted []string
}

func (r *recordingFileDeleter) Delete(storageKey string) error {
	r.deleted = append(r.deleted, storageKey)
	return nil
}

// Integration: module CRUD with validation, published-only listing, audit
// rows, material-file cleanup on delete, and ErrInUse while a lesson still
// has learner progress. Only runs against a TEST_DATABASE_URL ending in
// _test (see internal/testdb).
func TestModuleCRUDIntegration(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	var actorID, courseID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1, 'test-hash', 'Admin Modul Uji', 'internal', 'active', 'PT Uji') RETURNING id
	`, "module_"+suffix+"@example.test").Scan(&actorID); err != nil {
		t.Fatalf("insert actor: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO courses (code, slug, title, status, audience, created_by)
		VALUES ($1, $2, 'Kursus Modul Uji', 'published', 'all', $3) RETURNING id
	`, "MOD"+suffix, "mod-"+suffix, actorID).Scan(&courseID); err != nil {
		t.Fatalf("insert course: %v", err)
	}
	// Service mutations enforce CanManageCourse/admin for every actor
	// (Batch 4): the fixture actor needs a real admin role.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1, id FROM roles WHERE code = 'learning_admin'
		ON CONFLICT DO NOTHING
	`, actorID); err != nil {
		t.Fatalf("grant actor learning_admin: %v", err)
	}

	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM lesson_progress WHERE lesson_id IN (SELECT id FROM lessons WHERE module_id IN (SELECT id FROM course_modules WHERE course_id = $1))`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM enrollments WHERE course_id = $1`, courseID)
		// audit_logs is append-only (migration 00010): rows stay; actor nullifies via FK on user delete.
		_, _ = pool.Exec(ctx, `DELETE FROM courses WHERE id = $1`, courseID) // cascades modules/lessons/materials
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, actorID)
	})

	files := &recordingFileDeleter{}
	svc := NewService(pool, files)

	// Create trims the title and defaults a non-positive sort order to 1.
	publishedID, err := svc.Create(ctx, actorID, courseID, "  Modul Terbit  ", " deskripsi ", 0, true, "127.0.0.1")
	if err != nil {
		t.Fatalf("Create published: %v", err)
	}
	draftID, err := svc.Create(ctx, actorID, courseID, "Modul Draf", "", 2, false, "127.0.0.1")
	if err != nil {
		t.Fatalf("Create draft: %v", err)
	}

	got, err := svc.GetByID(ctx, publishedID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.Title != "Modul Terbit" || got.Description != "deskripsi" || got.SortOrder != 1 || !got.IsPublished || got.CourseID != courseID {
		t.Errorf("created module = %+v", got)
	}
	if _, err := svc.GetByID(ctx, -1); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetByID(-1): err = %v, want ErrNotFound", err)
	}

	// Creating into a nonexistent course maps the FK violation to ErrNotFound.
	if _, err := svc.Create(ctx, actorID, -1, "Modul Yatim", "", 1, true, "127.0.0.1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Create unknown course: err = %v, want ErrNotFound", err)
	}

	all, err := svc.ListByCourse(ctx, courseID, false)
	if err != nil {
		t.Fatalf("ListByCourse all: %v", err)
	}
	if len(all) != 2 || all[0].ID != publishedID || all[1].ID != draftID {
		t.Errorf("ListByCourse all = %+v, want [published draft] in sort order", all)
	}
	publishedOnly, err := svc.ListByCourse(ctx, courseID, true)
	if err != nil {
		t.Fatalf("ListByCourse publishedOnly: %v", err)
	}
	if len(publishedOnly) != 1 || publishedOnly[0].ID != publishedID {
		t.Errorf("ListByCourse publishedOnly = %+v, want only published module", publishedOnly)
	}

	// Update applies, and unknown IDs report ErrNotFound.
	if err := svc.Update(ctx, actorID, draftID, "Modul Draf Baru", "baru", 5, true, "127.0.0.1"); err != nil {
		t.Fatalf("Update: %v", err)
	}
	updated, err := svc.GetByID(ctx, draftID)
	if err != nil {
		t.Fatalf("GetByID updated: %v", err)
	}
	if updated.Title != "Modul Draf Baru" || updated.SortOrder != 5 || !updated.IsPublished {
		t.Errorf("updated module = %+v", updated)
	}
	if err := svc.Update(ctx, actorID, -1, "Tidak Ada", "", 1, true, "127.0.0.1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Update unknown: err = %v, want ErrNotFound", err)
	}

	// A lesson with learner progress blocks deletion (ErrInUse) and its
	// material file must not be removed while the module survives.
	var lessonID, enrollmentID int64
	storageKey := "materials/module-test-" + suffix + ".pdf"
	if err := pool.QueryRow(ctx, `
		INSERT INTO lessons (module_id, course_id, title, content_type, sort_order, is_mandatory, is_published)
		VALUES ($1, $2, 'Pelajaran Uji', 'article', 1, TRUE, TRUE) RETURNING id
	`, publishedID, courseID).Scan(&lessonID); err != nil {
		t.Fatalf("insert lesson: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO lesson_materials (lesson_id, title, original_filename, storage_key, mime_type, size_bytes, uploaded_by)
		VALUES ($1, 'Materi Uji', 'materi.pdf', $2, 'application/pdf', 128, $3)
	`, lessonID, storageKey, actorID); err != nil {
		t.Fatalf("insert material: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO enrollments (user_id, course_id, status, enrolled_by)
		VALUES ($1, $2, 'active', $1) RETURNING id
	`, actorID, courseID).Scan(&enrollmentID); err != nil {
		t.Fatalf("insert enrollment: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO lesson_progress (enrollment_id, lesson_id, course_id, status)
		VALUES ($1, $2, $3, 'in_progress')
	`, enrollmentID, lessonID, courseID); err != nil {
		t.Fatalf("insert lesson progress: %v", err)
	}

	if _, err := svc.Delete(ctx, actorID, publishedID, "127.0.0.1"); !errors.Is(err, ErrInUse) {
		t.Fatalf("Delete in-use module: err = %v, want ErrInUse", err)
	}
	if _, err := svc.GetByID(ctx, publishedID); err != nil {
		t.Errorf("module should survive ErrInUse delete: %v", err)
	}
	if len(files.deleted) != 0 {
		t.Errorf("files deleted on refused delete = %v, want none", files.deleted)
	}

	// Once progress is gone, delete succeeds, returns the course ID, and
	// removes the orphaned material file exactly once.
	if _, err := pool.Exec(ctx, `DELETE FROM lesson_progress WHERE enrollment_id = $1`, enrollmentID); err != nil {
		t.Fatalf("delete progress: %v", err)
	}
	deletedCourseID, err := svc.Delete(ctx, actorID, publishedID, "127.0.0.1")
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if deletedCourseID != courseID {
		t.Errorf("Delete returned course %d, want %d", deletedCourseID, courseID)
	}
	if !slices.Equal(files.deleted, []string{storageKey}) {
		t.Errorf("files deleted = %v, want [%s]", files.deleted, storageKey)
	}
	if _, err := svc.GetByID(ctx, publishedID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetByID after delete: err = %v, want ErrNotFound", err)
	}
	if _, err := svc.Delete(ctx, actorID, publishedID, "127.0.0.1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete again: err = %v, want ErrNotFound", err)
	}

	// Create/update/delete were audited (the refused delete was not).
	var auditActions []string
	rows, err := pool.Query(ctx, `
		SELECT action FROM audit_logs
		WHERE actor_user_id = $1 AND entity_type = 'course_module'
		ORDER BY id ASC
	`, actorID)
	if err != nil {
		t.Fatalf("query audit rows: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatalf("scan audit action: %v", err)
		}
		auditActions = append(auditActions, action)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate audit rows: %v", err)
	}
	wantActions := []string{"module.created", "module.created", "module.updated", "module.deleted"}
	if !slices.Equal(auditActions, wantActions) {
		t.Errorf("audit actions = %v, want %v", auditActions, wantActions)
	}
}
