package course

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/web"
)

// ListInstructors returns instructors assigned to courseID.
func (s *Service) ListInstructors(ctx context.Context, courseID int64) ([]InstructorInfo, error) {
	const q = `
		SELECT u.id, u.full_name, u.email
		FROM course_instructors ci
		JOIN users u ON u.id = ci.user_id AND u.status = 'active'
		JOIN user_roles ur ON ur.user_id = ci.user_id
		JOIN roles r ON r.id = ur.role_id AND r.code = 'instructor'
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
// Re-authenticates the acting admin so a hijacked session alone cannot grant
// persistent course/PII/answer-key access to an instructor account.
func (s *Service) AssignInstructor(ctx context.Context, actorID, courseID, userID int64, ip, actorPassword string) error {
	if err := auth.VerifyActorPassword(ctx, s.pool, actorID, actorPassword, ip); err != nil {
		return fmt.Errorf("%w: %s", ErrValidation, auth.ReauthFailureMessage(err, "kata sandi Anda tidak sesuai; instruktur tidak ditugaskan"))
	}
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var lockedCourse int64
		if err := tx.QueryRow(ctx, `SELECT id FROM courses WHERE id = $1 FOR UPDATE`, courseID).Scan(&lockedCourse); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock course for instructor assign: %w", err)
		}
		if err := ensureAdminTx(ctx, tx, actorID); err != nil {
			return err
		}
		var lockedUser int64
		if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR SHARE`, userID).Scan(&lockedUser); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: pengguna harus aktif dan memiliki role Instruktur", ErrValidation)
			}
			return fmt.Errorf("lock instructor user: %w", err)
		}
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
		var lockedCourse int64
		if err := tx.QueryRow(ctx, `SELECT id FROM courses WHERE id = $1 FOR UPDATE`, courseID).Scan(&lockedCourse); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock course for instructor remove: %w", err)
		}
		if err := ensureAdminTx(ctx, tx, actorID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM course_instructors WHERE course_id = $1 AND user_id = $2`, courseID, userID); err != nil {
			return fmt.Errorf("remove instructor: %w", err)
		}
		// Clear schedule assignments for this course so the revoked instructor
		// does not keep privileged access to schedule links.
		res, err := tx.Exec(ctx, `
			UPDATE training_schedules
			SET instructor_id = NULL, updated_at = NOW()
			WHERE course_id = $1 AND instructor_id = $2
		`, courseID, userID)
		if err != nil {
			return fmt.Errorf("clear schedule instructor assignments: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "course.instructor_removed",
			EntityType:  "course",
			EntityID:    &courseID,
			Metadata: map[string]any{
				"instructor_user_id": userID,
				"schedules_cleared":  res.RowsAffected(),
			},
			IPAddress: ip,
		})
	})
}

// IsInstructorAssigned reports whether userID is an active instructor
// (role still held) assigned to courseID. A stale assignment row left by
// a revoked instructor role grants nothing.
func (s *Service) IsInstructorAssigned(ctx context.Context, courseID, userID int64) (bool, error) {
	var assigned bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM course_instructors ci
			JOIN users u ON u.id = ci.user_id AND u.status = 'active'
			JOIN user_roles ur ON ur.user_id = ci.user_id
			JOIN roles r ON r.id = ur.role_id AND r.code = 'instructor'
			WHERE ci.course_id = $1 AND ci.user_id = $2
		)`, courseID, userID).Scan(&assigned)
	if err != nil {
		return false, fmt.Errorf("check instructor assignment: %w", err)
	}
	return assigned, nil
}

// ensureAdminTx enforces, inside the mutation transaction and for every
// actor, the admin-only rule the routes declare for course metadata,
// status, and instructor assignment: an active super/learning admin.
// Assigned instructors manage content (module/lesson/assessment/schedule
// services enforce CanManageCourse there), not the course record itself.
func ensureAdminTx(ctx context.Context, tx pgx.Tx, actorID int64) error {
	var ok bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM users u
			JOIN user_roles ur ON ur.user_id = u.id
			JOIN roles r ON r.id = ur.role_id
			WHERE u.id = $1 AND u.status = 'active'
			  AND r.code IN ('super_admin', 'learning_admin')
		)
	`, actorID).Scan(&ok)
	if err != nil {
		return fmt.Errorf("recheck admin rights: %w", err)
	}
	if !ok {
		return ErrForbidden
	}
	return nil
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
		JOIN user_roles ur ON ur.user_id = ci.user_id
		JOIN roles r ON r.id = ur.role_id AND r.code = 'instructor'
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
