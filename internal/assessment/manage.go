package assessment

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/web"
	"math"
)

// ListByCourse returns all assessments configured for courseID with question and attempt counts.
func (s *Service) ListByCourse(ctx context.Context, courseID int64) ([]Assessment, error) {
	const q = `
		SELECT a.id, a.course_id, a.module_id, COALESCE(cm.title, ''), a.title, a.description,
		       a.is_required, a.time_limit_minutes, a.max_attempts, a.passing_score::float8,
		       a.is_published,
		       (SELECT COUNT(*)::int FROM questions q WHERE q.assessment_id = a.id) AS question_count,
		       (SELECT COUNT(*)::int FROM assessment_attempts aa WHERE aa.assessment_id = a.id) AS attempt_count,
		       a.created_at, a.updated_at
		FROM assessments a
		LEFT JOIN course_modules cm ON cm.id = a.module_id
		WHERE a.course_id = $1
		ORDER BY a.created_at ASC, a.id ASC
	`
	rows, err := s.pool.Query(ctx, q, courseID)
	if err != nil {
		return nil, fmt.Errorf("list course assessments: %w", err)
	}
	defer rows.Close()

	var items []Assessment
	for rows.Next() {
		var a Assessment
		if err := rows.Scan(
			&a.ID, &a.CourseID, &a.ModuleID, &a.ModuleTitle, &a.Title, &a.Description,
			&a.IsRequired, &a.TimeLimitMinutes, &a.MaxAttempts, &a.PassingScore,
			&a.IsPublished, &a.QuestionCount, &a.AttemptCount, &a.CreatedAt, &a.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan assessment: %w", err)
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

// GetForManage fetches an assessment and its full question bank (including answer keys) for authorized managers.
func (s *Service) GetForManage(ctx context.Context, assessmentID int64) (Assessment, []Question, error) {
	const aQ = `
		SELECT a.id, a.course_id, a.module_id, COALESCE(cm.title, ''), a.title, a.description,
		       a.is_required, a.time_limit_minutes, a.max_attempts, a.passing_score::float8,
		       a.is_published,
		       (SELECT COUNT(*)::int FROM questions q WHERE q.assessment_id = a.id) AS question_count,
		       (SELECT COUNT(*)::int FROM assessment_attempts aa WHERE aa.assessment_id = a.id) AS attempt_count,
		       a.created_at, a.updated_at
		FROM assessments a
		LEFT JOIN course_modules cm ON cm.id = a.module_id
		WHERE a.id = $1
	`
	var a Assessment
	err := s.pool.QueryRow(ctx, aQ, assessmentID).Scan(
		&a.ID, &a.CourseID, &a.ModuleID, &a.ModuleTitle, &a.Title, &a.Description,
		&a.IsRequired, &a.TimeLimitMinutes, &a.MaxAttempts, &a.PassingScore,
		&a.IsPublished, &a.QuestionCount, &a.AttemptCount, &a.CreatedAt, &a.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Assessment{}, nil, ErrNotFound
	}
	if err != nil {
		return Assessment{}, nil, fmt.Errorf("get assessment for manage: %w", err)
	}

	questions, err := loadQuestionsWithKeys(ctx, s.pool, assessmentID)
	if err != nil {
		return Assessment{}, nil, err
	}
	return a, questions, nil
}

// Create creates a new assessment in courseID (always starting unpublished if no questions exist yet).
func (s *Service) Create(ctx context.Context, actorID, courseID int64, in SaveAssessmentInput, ip string) (int64, error) {
	clean, err := validateAssessmentInput(in)
	if err != nil {
		return 0, err
	}
	if clean.IsPublished {
		return 0, ErrAssessmentNotReady
	}

	var id int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		if err := validateModuleBelongsToCourseTx(ctx, tx, courseID, clean.ModuleID); err != nil {
			return err
		}

		const insQ = `
			INSERT INTO assessments (
				course_id, module_id, title, description, is_required,
				time_limit_minutes, max_attempts, passing_score, is_published, created_by
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, FALSE, $9)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, insQ,
			courseID, clean.ModuleID, clean.Title, clean.Description, clean.IsRequired,
			clean.TimeLimitMinutes, clean.MaxAttempts, clean.PassingScore, actorID,
		).Scan(&id); err != nil {
			if database.IsForeignKeyViolation(err) {
				return ErrNotFound
			}
			return fmt.Errorf("insert assessment: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "assessment.created",
			EntityType:  "assessment",
			EntityID:    &id,
			Metadata:    map[string]any{"course_id": courseID},
			IPAddress:   ip,
		})
	})
	return id, err
}

// Update modifies assessment metadata and validates readiness before publishing.
func (s *Service) Update(ctx context.Context, actorID, assessmentID int64, in SaveAssessmentInput, ip string) error {
	clean, err := validateAssessmentInput(in)
	if err != nil {
		return err
	}

	var needsRecompute bool
	var recomputeCourseID int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			courseID       int64
			curRequired    bool
			curPublished   bool
			curTimeLimit   int
			curMaxAttempts int
			curPassing     float64
		)
		if err := tx.QueryRow(ctx, `
			SELECT course_id, is_required, is_published, time_limit_minutes, max_attempts, passing_score::float8
			FROM assessments WHERE id = $1 FOR UPDATE
		`, assessmentID).Scan(&courseID, &curRequired, &curPublished, &curTimeLimit, &curMaxAttempts, &curPassing); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock assessment for update: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}

		// Grading-affecting settings freeze once attempts exist; title,
		// description, module, and publish state may still change (including
		// unpublishing to stop new attempts).
		gradingChanged := clean.IsRequired != curRequired ||
			clean.TimeLimitMinutes != curTimeLimit ||
			clean.MaxAttempts != curMaxAttempts ||
			math.Abs(clean.PassingScore-curPassing) > 1e-9
		if gradingChanged {
			if err := ensureAssessmentMutableTx(ctx, tx, assessmentID); err != nil {
				return err
			}
		}

		if err := validateModuleBelongsToCourseTx(ctx, tx, courseID, clean.ModuleID); err != nil {
			return err
		}

		if clean.IsPublished {
			if err := verifyAssessmentReadyTx(ctx, tx, assessmentID); err != nil {
				return err
			}
		}

		const updQ = `
			UPDATE assessments
			SET module_id = $1, title = $2, description = $3, is_required = $4,
			    time_limit_minutes = $5, max_attempts = $6, passing_score = $7,
			    is_published = $8, updated_at = NOW()
			WHERE id = $9
		`
		if _, err := tx.Exec(ctx, updQ,
			clean.ModuleID, clean.Title, clean.Description, clean.IsRequired,
			clean.TimeLimitMinutes, clean.MaxAttempts, clean.PassingScore,
			clean.IsPublished, assessmentID,
		); err != nil {
			return fmt.Errorf("update assessment: %w", err)
		}

		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "assessment.updated",
			EntityType:  "assessment",
			EntityID:    &assessmentID,
			Metadata:    map[string]any{"is_published": clean.IsPublished, "is_required": clean.IsRequired},
			IPAddress:   ip,
		}); err != nil {
			return err
		}
		// Only required/published/grading changes affect completion eligibility;
		// title, description, and module edits must not trigger a full recompute.
		if clean.IsRequired != curRequired || clean.IsPublished != curPublished || gradingChanged {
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

// Delete deletes an assessment unless learner attempts already exist.
// Deleting a required assessment can complete enrollments (one fewer
// requirement) or drift completed ones, so completion is recomputed in
// the same transaction — previously this trigger was missing entirely.
func (s *Service) Delete(ctx context.Context, actorID, assessmentID int64, ip string) (courseID int64, err error) {
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT course_id FROM assessments WHERE id = $1 FOR UPDATE`, assessmentID).Scan(&courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock assessment for delete: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM assessments WHERE id = $1`, assessmentID); err != nil {
			if database.IsForeignKeyViolation(err) {
				return ErrInUse
			}
			return fmt.Errorf("delete assessment: %w", err)
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "assessment.deleted",
			EntityType:  "assessment",
			EntityID:    &assessmentID,
			Metadata:    map[string]any{"course_id": courseID},
			IPAddress:   ip,
		}); err != nil {
			return err
		}
		return nil
	})
	if err == nil {
		if rerr := s.recomputeAfterCommit(ctx, courseID, ip); rerr != nil {
			return courseID, rerr
		}
	}
	return courseID, err
}

// AddQuestion inserts a validated question and its options into assessmentID atomically.
func (s *Service) AddQuestion(ctx context.Context, actorID, assessmentID int64, in SaveQuestionInput, ip string) (int64, error) {
	clean, err := ValidateQuestionInput(in)
	if err != nil {
		return 0, err
	}

	var questionID int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var courseID int64
		if err := tx.QueryRow(ctx, `SELECT course_id FROM assessments WHERE id = $1 FOR UPDATE`, assessmentID).Scan(&courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock assessment for question insert: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		if err := ensureAssessmentMutableTx(ctx, tx, assessmentID); err != nil {
			return err
		}
		var questionCount int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*)::int FROM questions WHERE assessment_id = $1`, assessmentID).Scan(&questionCount); err != nil {
			return fmt.Errorf("count questions: %w", err)
		}
		if questionCount >= 200 {
			return fmt.Errorf("%w: maksimal 200 soal per asesmen", ErrValidation)
		}

		const insQ = `
			INSERT INTO questions (assessment_id, question_type, prompt, points, sort_order)
			VALUES ($1, $2, $3, $4, $5)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, insQ, assessmentID, clean.QuestionType, clean.Prompt, clean.Points, clean.SortOrder).Scan(&questionID); err != nil {
			return fmt.Errorf("insert question: %w", err)
		}

		const insOptQ = `
			INSERT INTO question_options (question_id, option_text, is_correct, sort_order)
			VALUES ($1, $2, $3, $4)
		`
		for idx, opt := range clean.Options {
			if _, err := tx.Exec(ctx, insOptQ, questionID, opt.Text, opt.IsCorrect, idx+1); err != nil {
				return fmt.Errorf("insert question option: %w", err)
			}
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "assessment.question_added",
			EntityType:  "question",
			EntityID:    &questionID,
			Metadata:    map[string]any{"assessment_id": assessmentID, "type": clean.QuestionType},
			IPAddress:   ip,
		})
	})
	return questionID, err
}

// DeleteQuestion deletes a question unless referenced by learner answers or if it is the last question of a published assessment.
func (s *Service) DeleteQuestion(ctx context.Context, actorID, questionID int64, ip string) (assessmentID int64, err error) {
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var isPublished bool
		var courseID int64
		const lockQ = `
			SELECT q.assessment_id, a.is_published, a.course_id
			FROM questions q
			JOIN assessments a ON a.id = q.assessment_id
			WHERE q.id = $1
			FOR UPDATE OF a
		`
		if err := tx.QueryRow(ctx, lockQ, questionID).Scan(&assessmentID, &isPublished, &courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock question for delete: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}

		if err := ensureAssessmentMutableTx(ctx, tx, assessmentID); err != nil {
			return err
		}

		if isPublished {
			var qCount int
			if err := tx.QueryRow(ctx, `SELECT COUNT(*)::int FROM questions WHERE assessment_id = $1`, assessmentID).Scan(&qCount); err != nil {
				return fmt.Errorf("count remaining questions: %w", err)
			}
			if qCount <= 1 {
				return ErrLastQuestionPublished
			}
		}

		if _, err := tx.Exec(ctx, `DELETE FROM questions WHERE id = $1`, questionID); err != nil {
			if database.IsForeignKeyViolation(err) {
				return ErrInUse
			}
			return fmt.Errorf("delete question: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "assessment.question_deleted",
			EntityType:  "question",
			EntityID:    &questionID,
			Metadata:    map[string]any{"assessment_id": assessmentID},
			IPAddress:   ip,
		})
	})
	return assessmentID, err
}

// ensureAssessmentMutableTx rejects question/grading changes once an
// assessment has any attempt (submitted, in progress, or expired awaiting
// auto-submit). Grading and answer review read the current questions
// and passing score without a per-attempt snapshot, so changing them would
// alter in-flight grading and rewrite submitted history. Callers must hold
// the assessment row lock (FOR UPDATE): attempt insertion takes a key-share
// lock via its foreign key, so a concurrent StartAttempt either commits
// first (and is seen here) or waits and starts under the new settings.
func ensureAssessmentMutableTx(ctx context.Context, tx pgx.Tx, assessmentID int64) error {
	var frozen bool
	const q = `
		SELECT EXISTS (
			SELECT 1 FROM assessment_attempts
			WHERE assessment_id = $1
		)
	`
	if err := tx.QueryRow(ctx, q, assessmentID).Scan(&frozen); err != nil {
		return fmt.Errorf("check assessment attempts for freeze: %w", err)
	}
	if frozen {
		return ErrAssessmentFrozen
	}
	return nil
}

// ResultsPageSize is the number of attempts per page on the results screen.
const ResultsPageSize = 200

// ListResultsForManage returns one page of participant attempts on
// assessmentID for instructors and admins; Assessment.AttemptCount is the total.
func (s *Service) ListResultsForManage(ctx context.Context, assessmentID int64, page int) (Assessment, []ParticipantAttemptRow, error) {
	a, _, err := s.GetForManage(ctx, assessmentID)
	if err != nil {
		return Assessment{}, nil, err
	}

	const q = `
		SELECT aa.id, u.id, u.full_name, u.email, aa.attempt_number,
		       aa.status, aa.score::float8, aa.max_score::float8, aa.percentage::float8,
		       aa.passed, aa.started_at, aa.submitted_at
		FROM assessment_attempts aa
		JOIN enrollments e ON e.id = aa.enrollment_id
		JOIN users u ON u.id = e.user_id
		WHERE aa.assessment_id = $1
		ORDER BY aa.started_at DESC, aa.id DESC
		LIMIT $2 OFFSET $3
	`
	rows, err := s.pool.Query(ctx, q, assessmentID, ResultsPageSize, (web.ClampPage(page)-1)*ResultsPageSize)
	if err != nil {
		return Assessment{}, nil, fmt.Errorf("list assessment results: %w", err)
	}
	defer rows.Close()

	var list []ParticipantAttemptRow
	for rows.Next() {
		var r ParticipantAttemptRow
		if err := rows.Scan(
			&r.AttemptID, &r.UserID, &r.FullName, &r.Email, &r.AttemptNumber,
			&r.Status, &r.Score, &r.MaxScore, &r.Percentage,
			&r.Passed, &r.StartedAt, &r.SubmittedAt,
		); err != nil {
			return Assessment{}, nil, fmt.Errorf("scan participant attempt: %w", err)
		}
		list = append(list, r)
	}
	return a, list, rows.Err()
}

// ensureCanManageTx re-checks course management rights inside the mutation
// transaction (closing the handler check-then-act race with instructor
// removal) for EVERY actor, mirroring course.CanManageCourse: an active
// admin, or an active instructor still assigned to the course. There is
// no trusted-internal-caller bypass: a service mutation with an actorID
// that could not pass the handler check fails here too.
func ensureCanManageTx(ctx context.Context, tx pgx.Tx, actorID, courseID int64) error {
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
		return ErrForbidden
	}
	return nil
}
