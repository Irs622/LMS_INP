package assessment

import (
	"context"
	"errors"
	"fmt"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
)

// ListLearnerAssessments implements enrollment.AssessmentReader for the learning player sidebar.
func (s *Service) ListLearnerAssessments(ctx context.Context, enrollmentID, courseID int64) ([]enrollment.CourseAssessmentItem, error) {
	const q = `
		SELECT a.id, a.module_id, a.title, a.is_required, a.time_limit_minutes, a.max_attempts, a.passing_score::float8,
		       COUNT(aa.id)::int AS attempts_used,
		       MAX(aa.percentage) FILTER (WHERE aa.status = 'submitted')::float8 AS best_pct,
		       BOOL_OR(COALESCE(aa.passed, FALSE)) FILTER (WHERE aa.status = 'submitted') AS has_passed,
		       COALESCE(MAX(aa.id) FILTER (WHERE aa.status = 'in_progress' AND aa.expires_at > NOW()), 0)::bigint AS in_progress_id
		FROM assessments a
		LEFT JOIN assessment_attempts aa ON aa.assessment_id = a.id AND aa.enrollment_id = $1
		WHERE a.course_id = $2
		  AND (a.is_published = TRUE OR EXISTS (
		      SELECT 1 FROM assessment_attempts ip
		      WHERE ip.assessment_id = a.id AND ip.enrollment_id = $1
		        AND ip.status = 'in_progress' AND ip.expires_at > NOW()))
		GROUP BY a.id
		ORDER BY a.created_at ASC, a.id ASC
	`
	rows, err := s.pool.Query(ctx, q, enrollmentID, courseID)
	if err != nil {
		return nil, fmt.Errorf("list learner course assessments: %w", err)
	}
	defer rows.Close()

	var items []enrollment.CourseAssessmentItem
	for rows.Next() {
		var it enrollment.CourseAssessmentItem
		var hasPassed *bool
		if err := rows.Scan(
			&it.ID, &it.ModuleID, &it.Title, &it.IsRequired, &it.TimeLimitMinutes, &it.MaxAttempts, &it.PassingScore,
			&it.AttemptsUsed, &it.BestPercentage, &hasPassed, &it.InProgressID,
		); err != nil {
			return nil, fmt.Errorf("scan learner assessment item: %w", err)
		}
		if hasPassed != nil {
			it.HasPassed = *hasPassed
		}
		it.HasInProgress = it.InProgressID > 0
		items = append(items, it)
	}
	return items, rows.Err()
}

// GetOverviewForLearner loads published assessment details and the learner's attempt history.
func (s *Service) GetOverviewForLearner(ctx context.Context, userID, courseID, assessmentID int64) (LearnerAssessmentOverview, error) {
	var (
		enrollmentID int64
		courseTitle  string
	)
	enrollQ := `
		SELECT e.id, c.title
		FROM enrollments e
		JOIN courses c ON c.id = e.course_id
		JOIN users u ON u.id = e.user_id
		WHERE e.user_id = $1 AND e.course_id = $2
		  AND e.status IN ('active', 'completed')
		  AND c.status = 'published'
		  AND ` + web.AudienceAccessSQL("c", "u") + `
	`
	if err := s.pool.QueryRow(ctx, enrollQ, userID, courseID).Scan(&enrollmentID, &courseTitle); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return LearnerAssessmentOverview{}, ErrForbidden
		}
		return LearnerAssessmentOverview{}, fmt.Errorf("check enrollment for assessment overview: %w", err)
	}

	// Auto-submit any expired attempt of this learner first so history
	// shows the graded result instead of a stale "expired".
	if err := s.finalizeExpiredFor(ctx, enrollmentID, assessmentID); err != nil {
		return LearnerAssessmentOverview{}, err
	}

	const aQ = `
		SELECT a.id, a.course_id, a.module_id, COALESCE(cm.title, ''), a.title, a.description,
		       a.is_required, a.time_limit_minutes, a.max_attempts, a.passing_score::float8,
		       a.is_published,
		       (SELECT COUNT(*)::int FROM questions q WHERE q.assessment_id = a.id) AS question_count,
		       0, a.created_at, a.updated_at
		FROM assessments a
		LEFT JOIN course_modules cm ON cm.id = a.module_id
		WHERE a.id = $1 AND a.course_id = $2
		  AND (a.is_published = TRUE OR EXISTS (
		      SELECT 1 FROM assessment_attempts ip
		      WHERE ip.assessment_id = a.id AND ip.enrollment_id = $3
		        AND ip.status = 'in_progress' AND ip.expires_at > NOW()))
	`
	var a Assessment
	if err := s.pool.QueryRow(ctx, aQ, assessmentID, courseID, enrollmentID).Scan(
		&a.ID, &a.CourseID, &a.ModuleID, &a.ModuleTitle, &a.Title, &a.Description,
		&a.IsRequired, &a.TimeLimitMinutes, &a.MaxAttempts, &a.PassingScore,
		&a.IsPublished, &a.QuestionCount, &a.AttemptCount, &a.CreatedAt, &a.UpdatedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return LearnerAssessmentOverview{}, ErrNotFound
		}
		return LearnerAssessmentOverview{}, fmt.Errorf("load published assessment: %w", err)
	}

	const attQ = `
		SELECT id, attempt_number,
		       CASE WHEN status = 'in_progress' AND expires_at <= NOW() THEN 'expired' ELSE status END,
		       score::float8, max_score::float8, percentage::float8, passed,
		       started_at, expires_at, submitted_at
		FROM assessment_attempts
		WHERE assessment_id = $1 AND enrollment_id = $2
		ORDER BY attempt_number DESC
	`
	rows, err := s.pool.Query(ctx, attQ, assessmentID, enrollmentID)
	if err != nil {
		return LearnerAssessmentOverview{}, fmt.Errorf("list learner attempts: %w", err)
	}
	defer rows.Close()

	var (
		attempts     []LearnerAttemptSummary
		inProgressID int64
	)
	for rows.Next() {
		var at LearnerAttemptSummary
		if err := rows.Scan(
			&at.ID, &at.AttemptNumber, &at.Status,
			&at.Score, &at.MaxScore, &at.Percentage, &at.Passed,
			&at.StartedAt, &at.ExpiresAt, &at.SubmittedAt,
		); err != nil {
			return LearnerAssessmentOverview{}, fmt.Errorf("scan learner attempt: %w", err)
		}
		if at.Status == "in_progress" && inProgressID == 0 {
			inProgressID = at.ID
		}
		attempts = append(attempts, at)
	}
	if err := rows.Err(); err != nil {
		return LearnerAssessmentOverview{}, err
	}

	used := len(attempts)
	remaining := a.MaxAttempts - used
	if remaining < 0 {
		remaining = 0
	}

	prereqMet, totalMandatory, remainingMandatory, err := checkMandatoryLessonsPrerequisite(ctx, s.pool, enrollmentID, courseID, a.ModuleID)
	if err != nil {
		return LearnerAssessmentOverview{}, err
	}

	return LearnerAssessmentOverview{
		CourseID:                  courseID,
		CourseTitle:               courseTitle,
		EnrollmentID:              enrollmentID,
		Assessment:                a,
		Attempts:                  attempts,
		InProgressID:              inProgressID,
		AttemptsUsed:              used,
		CanStartNew:               prereqMet && inProgressID == 0 && used < a.MaxAttempts && a.QuestionCount > 0,
		RemainingTries:            remaining,
		PrerequisitesMet:          prereqMet,
		RemainingMandatoryLessons: remainingMandatory,
		TotalMandatoryLessons:     totalMandatory,
	}, nil
}

type prereqQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// checkMandatoryLessonsPrerequisite returns whether the learner may start a new
// assessment attempt under the course's require_mandatory_lessons policy.
// Module-bound quizzes require completion of mandatory lessons in that module
// only; course-level assessments (moduleID == nil) require all mandatory
// lessons across the course.
func checkMandatoryLessonsPrerequisite(ctx context.Context, q prereqQuerier, enrollmentID, courseID int64, moduleID *int64) (met bool, totalMandatory int, remaining int, err error) {
	const sql = `
		SELECT
			c.require_mandatory_lessons,
			(SELECT COUNT(*)::int
			 FROM lessons l
			 JOIN course_modules cm ON cm.id = l.module_id
			 WHERE cm.course_id = c.id
			   AND cm.is_published = TRUE
			   AND l.is_published = TRUE
			   AND l.is_mandatory = TRUE
			   AND ($3::bigint IS NULL OR l.module_id = $3::bigint)) AS total_mandatory,
			(SELECT COUNT(*)::int
			 FROM lessons l
			 JOIN course_modules cm ON cm.id = l.module_id
			 JOIN lesson_progress lp ON lp.lesson_id = l.id AND lp.enrollment_id = $1 AND lp.status = 'completed'
			 WHERE cm.course_id = c.id
			   AND cm.is_published = TRUE
			   AND l.is_published = TRUE
			   AND l.is_mandatory = TRUE
			   AND ($3::bigint IS NULL OR l.module_id = $3::bigint)) AS completed_mandatory
		FROM courses c
		WHERE c.id = $2
	`
	var (
		requireMandatory bool
		completed        int
	)
	if err := q.QueryRow(ctx, sql, enrollmentID, courseID, moduleID).Scan(&requireMandatory, &totalMandatory, &completed); err != nil {
		return false, 0, 0, fmt.Errorf("check assessment lesson prerequisites: %w", err)
	}
	if !requireMandatory || totalMandatory == 0 {
		return true, totalMandatory, 0, nil
	}
	remaining = totalMandatory - completed
	if remaining < 0 {
		remaining = 0
	}
	return remaining == 0, totalMandatory, remaining, nil
}

// StartAttempt resumes an active attempt or creates a new timed attempt within max_attempts.
func (s *Service) StartAttempt(ctx context.Context, userID, courseID, assessmentID int64, ip string) (int64, error) {
	var attemptID int64

	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			enrollmentID int64
			enrollStatus string
		)
		lockEnrollQ := `
			SELECT e.id, e.status
			FROM enrollments e
			JOIN courses c ON c.id = e.course_id
			JOIN users u ON u.id = e.user_id
			WHERE e.user_id = $1 AND e.course_id = $2 AND c.status = 'published'
			  AND ` + web.AudienceAccessSQL("c", "u") + `
			FOR UPDATE OF e
		`
		if err := tx.QueryRow(ctx, lockEnrollQ, userID, courseID).Scan(&enrollmentID, &enrollStatus); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrForbidden
			}
			return fmt.Errorf("lock enrollment for start attempt: %w", err)
		}
		if enrollStatus != "active" && enrollStatus != "completed" {
			return ErrForbidden
		}

		var (
			timeLimit   int
			maxAttempts int
			isPublished bool
			moduleID    *int64
		)
		const assessQ = `
			SELECT time_limit_minutes, max_attempts, is_published, module_id
			FROM assessments
			WHERE id = $1 AND course_id = $2
			FOR SHARE
		`
		if err := tx.QueryRow(ctx, assessQ, assessmentID, courseID).Scan(&timeLimit, &maxAttempts, &isPublished, &moduleID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("load assessment for start: %w", err)
		}
		if !isPublished {
			return ErrNotFound
		}

		if err := verifyAssessmentReadyTx(ctx, tx, assessmentID); err != nil {
			return err
		}

		// Auto-submit stale attempts from their drafts before checking
		// active resume or max_attempts, so expiry never loses answers.
		staleRows, err := tx.Query(ctx, `
			SELECT id FROM assessment_attempts
			WHERE assessment_id = $1 AND enrollment_id = $2
			  AND ((status = 'in_progress' AND expires_at <= NOW()) OR status = 'expired')
			ORDER BY id ASC
			FOR UPDATE
		`, assessmentID, enrollmentID)
		if err != nil {
			return fmt.Errorf("list stale attempts: %w", err)
		}
		var staleIDs []int64
		for staleRows.Next() {
			var id int64
			if err := staleRows.Scan(&id); err != nil {
				staleRows.Close()
				return fmt.Errorf("scan stale attempt: %w", err)
			}
			staleIDs = append(staleIDs, id)
		}
		staleRows.Close()
		if err := staleRows.Err(); err != nil {
			return err
		}
		for _, staleID := range staleIDs {
			if _, err := s.finalizeExpiredTx(ctx, tx, staleID, assessmentID, enrollmentID, userID, ip); err != nil {
				return err
			}
		}

		// Resume active attempt if one exists.
		err = tx.QueryRow(ctx, `
			SELECT id
			FROM assessment_attempts
			WHERE assessment_id = $1 AND enrollment_id = $2 AND status = 'in_progress'
		`, assessmentID, enrollmentID).Scan(&attemptID)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check active attempt: %w", err)
		}

		prereqMet, _, _, err := checkMandatoryLessonsPrerequisite(ctx, tx, enrollmentID, courseID, moduleID)
		if err != nil {
			return err
		}
		if !prereqMet {
			return ErrPrerequisitesNotMet
		}

		// The limit is on the COUNT of attempts (matching the overview's
		// AttemptsUsed), not MAX(attempt_number): a deleted attempt
		// leaves a numbering gap that must not eat a remaining try.
		// The new attempt_number still continues from MAX to stay unique.
		var usedCount, lastNum int
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*)::int, COALESCE(MAX(attempt_number), 0)::int
			FROM assessment_attempts
			WHERE assessment_id = $1 AND enrollment_id = $2
		`, assessmentID, enrollmentID).Scan(&usedCount, &lastNum); err != nil {
			return fmt.Errorf("count prior attempts: %w", err)
		}
		if usedCount >= maxAttempts {
			return ErrMaxAttemptsReached
		}

		const insQ = `
			INSERT INTO assessment_attempts (assessment_id, enrollment_id, course_id, attempt_number, status, started_at, expires_at)
			VALUES ($1, $2, $3, $4, 'in_progress', NOW(), NOW() + make_interval(mins => $5::int))
			RETURNING id
		`
		if err := tx.QueryRow(ctx, insQ, assessmentID, enrollmentID, courseID, lastNum+1, timeLimit).Scan(&attemptID); err != nil {
			return fmt.Errorf("insert assessment attempt: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "assessment.attempt_started",
			EntityType:  "assessment_attempt",
			EntityID:    &attemptID,
			Metadata:    map[string]any{"assessment_id": assessmentID, "enrollment_id": enrollmentID, "attempt_number": lastNum + 1},
			IPAddress:   ip,
		})
	})

	return attemptID, err
}

// GetAttemptForTaking loads an active attempt's questions WITHOUT answer keys (strictly no is_correct column selected).
func (s *Service) GetAttemptForTaking(ctx context.Context, userID, attemptID int64) (LearnerAttemptView, error) {
	var (
		view            LearnerAttemptView
		ownerUserID     int64
		enrollStatus    string
		courseStatus    string
		status          string
		isExpired       bool
		audienceAllowed bool
	)
	q := `
		SELECT aa.id, aa.assessment_id, e.course_id, c.title,
		       a.title, a.description, aa.attempt_number, a.max_attempts, a.passing_score::float8,
		       aa.started_at, aa.expires_at, aa.status, (NOW() > aa.expires_at) AS is_expired,
		       e.user_id, e.status, c.status, ` + web.AudienceAccessSQL("c", "u") + `
		FROM assessment_attempts aa
		JOIN assessments a ON a.id = aa.assessment_id
		JOIN enrollments e ON e.id = aa.enrollment_id
		JOIN courses c ON c.id = e.course_id
		JOIN users u ON u.id = e.user_id
		WHERE aa.id = $1
	`
	err := s.pool.QueryRow(ctx, q, attemptID).Scan(
		&view.AttemptID, &view.AssessmentID, &view.CourseID, &view.CourseTitle,
		&view.Title, &view.Description, &view.AttemptNumber, &view.MaxAttempts, &view.PassingScore,
		&view.StartedAt, &view.ExpiresAt, &status, &isExpired,
		&ownerUserID, &enrollStatus, &courseStatus, &audienceAllowed,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return LearnerAttemptView{}, ErrNotFound
	}
	if err != nil {
		return LearnerAttemptView{}, fmt.Errorf("load attempt for taking: %w", err)
	}
	if ownerUserID != userID || (enrollStatus != "active" && enrollStatus != "completed") || !audienceAllowed {
		return LearnerAttemptView{}, ErrForbidden
	}
	if (status == "in_progress" && isExpired) || status == "expired" {
		// Server-side auto-submit from the autosaved draft.
		if _, err := s.finalizeExpiredAttempt(ctx, attemptID, ""); err != nil {
			return LearnerAttemptView{}, err
		}
		return LearnerAttemptView{}, ErrAttemptExpired
	}
	if status != "in_progress" {
		return LearnerAttemptView{}, ErrAttemptClosed
	}
	if courseStatus != "published" {
		return LearnerAttemptView{}, ErrForbidden
	}

	// Strictly omit is_correct from the SQL query and DTOs.
	const qRowsSQL = `
		SELECT id, question_type, prompt, points::float8, sort_order
		FROM questions
		WHERE assessment_id = $1
		ORDER BY sort_order ASC, id ASC
	`
	qRows, err := s.pool.Query(ctx, qRowsSQL, view.AssessmentID)
	if err != nil {
		return LearnerAttemptView{}, fmt.Errorf("query learner questions: %w", err)
	}
	defer qRows.Close()

	qIdx := make(map[int64]int)
	qIDs := make([]int64, 0)
	for qRows.Next() {
		var lq LearnerQuestion
		if err := qRows.Scan(&lq.ID, &lq.QuestionType, &lq.Prompt, &lq.Points, &lq.SortOrder); err != nil {
			return LearnerAttemptView{}, fmt.Errorf("scan learner question: %w", err)
		}
		qIdx[lq.ID] = len(view.Questions)
		qIDs = append(qIDs, lq.ID)
		view.Questions = append(view.Questions, lq)
	}
	if err := qRows.Err(); err != nil {
		return LearnerAttemptView{}, err
	}

	// Restore autosaved draft answers so a reload or accidental navigation
	// does not lose the learner's progress.
	const draftSQL = `
		SELECT question_id, selected_option_id
		FROM assessment_answer_drafts
		WHERE attempt_id = $1
	`
	dRows, err := s.pool.Query(ctx, draftSQL, attemptID)
	if err != nil {
		return LearnerAttemptView{}, fmt.Errorf("query draft answers: %w", err)
	}
	defer dRows.Close()
	for dRows.Next() {
		var qID, optID int64
		if err := dRows.Scan(&qID, &optID); err != nil {
			return LearnerAttemptView{}, fmt.Errorf("scan draft answer: %w", err)
		}
		if idx, ok := qIdx[qID]; ok {
			view.Questions[idx].SelectedOptionID = optID
		}
	}
	if err := dRows.Err(); err != nil {
		return LearnerAttemptView{}, err
	}

	if len(qIDs) > 0 {
		const oRowsSQL = `
			SELECT id, question_id, option_text, sort_order
			FROM question_options
			WHERE question_id = ANY($1)
			ORDER BY sort_order ASC, id ASC
		`
		oRows, err := s.pool.Query(ctx, oRowsSQL, qIDs)
		if err != nil {
			return LearnerAttemptView{}, fmt.Errorf("query learner options: %w", err)
		}
		defer oRows.Close()

		for oRows.Next() {
			var (
				opt LearnerOption
				qID int64
			)
			if err := oRows.Scan(&opt.ID, &qID, &opt.OptionText, &opt.SortOrder); err != nil {
				return LearnerAttemptView{}, fmt.Errorf("scan learner option: %w", err)
			}
			if idx, ok := qIdx[qID]; ok {
				view.Questions[idx].Options = append(view.Questions[idx].Options, opt)
			}
		}
		if err := oRows.Err(); err != nil {
			return LearnerAttemptView{}, err
		}
	}

	return view, nil
}

// SubmitAttempt locks enrollment -> attempt, persists expiration if overdue, or grades answers on the server and triggers completion evaluation.
func (s *Service) SubmitAttempt(ctx context.Context, userID, attemptID int64, selected map[int64]int64, ip string) (courseID int64, err error) {
	var expired, passed bool
	var enrollmentID int64

	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT enrollment_id FROM assessment_attempts WHERE id = $1`, attemptID).Scan(&enrollmentID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup attempt enrollment: %w", err)
		}

		// Canonical lock order: enrollments -> assessment_attempts.
		var (
			ownerUserID     int64
			enrollStatus    string
			audienceAllowed bool
		)
		lockEnrollQ := `
			SELECT e.user_id, e.course_id, e.status, ` + web.AudienceAccessSQL("c", "u") + `
			FROM enrollments e
			JOIN courses c ON c.id = e.course_id
			JOIN users u ON u.id = e.user_id
			WHERE e.id = $1
			FOR UPDATE OF e
		`
		if err := tx.QueryRow(ctx, lockEnrollQ, enrollmentID).Scan(&ownerUserID, &courseID, &enrollStatus, &audienceAllowed); err != nil {
			return fmt.Errorf("lock enrollment for submit: %w", err)
		}
		if ownerUserID != userID || (enrollStatus != "active" && enrollStatus != "completed") || !audienceAllowed {
			return ErrForbidden
		}

		var (
			assessmentID int64
			status       string
			isExpired    bool
		)
		const lockAttQ = `
			SELECT assessment_id, status, (NOW() > expires_at) AS is_expired
			FROM assessment_attempts
			WHERE id = $1
			FOR UPDATE
		`
		if err := tx.QueryRow(ctx, lockAttQ, attemptID).Scan(&assessmentID, &status, &isExpired); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock attempt for submit: %w", err)
		}

		if status == "expired" || (status == "in_progress" && isExpired) {
			// Late submit: only the autosaved draft counts, graded now.
			var ferr error
			passed, ferr = s.finalizeExpiredTx(ctx, tx, attemptID, assessmentID, enrollmentID, userID, ip)
			if ferr != nil {
				return ferr
			}
			expired = true
			return nil
		}
		if status != "in_progress" {
			return ErrAttemptClosed
		}

		var gerr error
		passed, gerr = s.gradeAndStoreTx(ctx, tx, attemptID, assessmentID, enrollmentID, userID, selected, ip, false)
		if gerr != nil {
			return gerr
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if expired {
		return courseID, ErrAttemptExpired
	}
	if passed && s.completionEval != nil {
		s.completionEval.AfterCompletionCommit(ctx, enrollmentID)
	}
	return courseID, nil
}

// SaveDraftAnswers replaces the autosaved draft answers of an in-progress
// attempt owned by userID. Drafts are ungraded and never expose answer keys;
// they exist only so a reload, crash, or accidental navigation does not lose
// progress. The server stays the deadline authority: saving after expires_at
// marks the attempt expired and returns ErrAttemptExpired, exactly like a
// late submit. The full selected set replaces the previous draft set, so the
// client always sends its complete current state.
func (s *Service) SaveDraftAnswers(ctx context.Context, userID, attemptID int64, selected map[int64]int64) error {
	var expired bool
	err := database.WithNonAuditTx(ctx, s.pool, func(tx pgx.Tx) error {
		var enrollmentID int64
		if err := tx.QueryRow(ctx, `SELECT enrollment_id FROM assessment_attempts WHERE id = $1`, attemptID).Scan(&enrollmentID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup attempt enrollment: %w", err)
		}

		// Canonical lock order: enrollments -> assessment_attempts (as Submit).
		var (
			ownerUserID     int64
			courseID        int64
			enrollStatus    string
			audienceAllowed bool
		)
		lockEnrollQ := `
			SELECT e.user_id, e.course_id, e.status, ` + web.AudienceAccessSQL("c", "u") + `
			FROM enrollments e
			JOIN courses c ON c.id = e.course_id
			JOIN users u ON u.id = e.user_id
			WHERE e.id = $1
			FOR UPDATE OF e
		`
		if err := tx.QueryRow(ctx, lockEnrollQ, enrollmentID).Scan(&ownerUserID, &courseID, &enrollStatus, &audienceAllowed); err != nil {
			return fmt.Errorf("lock enrollment for autosave: %w", err)
		}
		if ownerUserID != userID || (enrollStatus != "active" && enrollStatus != "completed") || !audienceAllowed {
			return ErrForbidden
		}

		var (
			assessmentID int64
			status       string
			isExpired    bool
		)
		const lockAttQ = `
			SELECT assessment_id, status, (NOW() > expires_at) AS is_expired
			FROM assessment_attempts
			WHERE id = $1
			FOR UPDATE
		`
		if err := tx.QueryRow(ctx, lockAttQ, attemptID).Scan(&assessmentID, &status, &isExpired); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock attempt for autosave: %w", err)
		}
		if status == "expired" || (status == "in_progress" && isExpired) {
			// Expiry auto-submit writes audit_logs, so it must run inside a
			// canonical WithTx (acquiring ChainLock before any row locks)
			// rather than inside this non-audit transaction.
			expired = true
			return nil
		}
		if status != "in_progress" {
			return ErrAttemptClosed
		}

		// Validate and persist drafts in a constant number of SQL statements
		// (instead of 2*N queries per autosave).
		qIDs := make([]int64, 0, len(selected))
		optIDs := make([]int64, 0, len(selected))
		for qID, optID := range selected {
			qIDs = append(qIDs, qID)
			optIDs = append(optIDs, optID)
		}

		if len(qIDs) == 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM assessment_answer_drafts WHERE attempt_id = $1`, attemptID); err != nil {
				return fmt.Errorf("clear draft answers: %w", err)
			}
			return nil
		}

		var validCount int
		const validQ = `
			SELECT COUNT(*)::int
			FROM UNNEST($2::bigint[], $3::bigint[]) AS inp(question_id, option_id)
			JOIN questions q ON q.id = inp.question_id AND q.assessment_id = $1
			JOIN question_options o ON o.id = inp.option_id AND o.question_id = q.id
		`
		if err := tx.QueryRow(ctx, validQ, assessmentID, qIDs, optIDs).Scan(&validCount); err != nil {
			return fmt.Errorf("validate draft answers: %w", err)
		}
		if validCount != len(qIDs) {
			return ErrInvalidAnswer
		}

		if _, err := tx.Exec(ctx, `
			DELETE FROM assessment_answer_drafts
			WHERE attempt_id = $1 AND NOT (question_id = ANY($2::bigint[]))
		`, attemptID, qIDs); err != nil {
			return fmt.Errorf("prune removed draft answers: %w", err)
		}

		const upsertDraftsQ = `
			INSERT INTO assessment_answer_drafts (attempt_id, question_id, assessment_id, selected_option_id)
			SELECT $1, inp.question_id, $2, inp.option_id
			FROM UNNEST($3::bigint[], $4::bigint[]) AS inp(question_id, option_id)
			ON CONFLICT (attempt_id, question_id)
			DO UPDATE SET selected_option_id = EXCLUDED.selected_option_id, updated_at = NOW()
			WHERE assessment_answer_drafts.selected_option_id IS DISTINCT FROM EXCLUDED.selected_option_id
		`
		if _, err := tx.Exec(ctx, upsertDraftsQ, attemptID, assessmentID, qIDs, optIDs); err != nil {
			return fmt.Errorf("upsert draft answers: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if expired {
		// Grade the previously autosaved draft under ChainLock -> row lock order;
		// the late payload is ignored.
		if _, ferr := s.finalizeExpiredAttempt(ctx, attemptID, ""); ferr != nil {
			return ferr
		}
		return ErrAttemptExpired
	}
	return nil
}
