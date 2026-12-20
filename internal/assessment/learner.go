package assessment

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/web"
	"time"
)

// ListLearnerAssessments implements enrollment.AssessmentReader for the learning player sidebar.
func (s *Service) ListLearnerAssessments(ctx context.Context, enrollmentID, courseID int64) ([]enrollment.CourseAssessmentItem, error) {
	const q = `
		SELECT a.id, a.title, a.is_required, a.time_limit_minutes, a.max_attempts, a.passing_score::float8,
		       COUNT(aa.id)::int AS attempts_used,
		       MAX(aa.percentage) FILTER (WHERE aa.status = 'submitted')::float8 AS best_pct,
		       BOOL_OR(COALESCE(aa.passed, FALSE)) FILTER (WHERE aa.status = 'submitted') AS has_passed,
		       COALESCE(MAX(aa.id) FILTER (WHERE aa.status = 'in_progress' AND aa.expires_at > NOW()), 0)::bigint AS in_progress_id
		FROM assessments a
		LEFT JOIN assessment_attempts aa ON aa.assessment_id = a.id AND aa.enrollment_id = $1
		WHERE a.course_id = $2 AND a.is_published = TRUE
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
			&it.ID, &it.Title, &it.IsRequired, &it.TimeLimitMinutes, &it.MaxAttempts, &it.PassingScore,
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

	const aQ = `
		SELECT a.id, a.course_id, a.module_id, COALESCE(cm.title, ''), a.title, a.description,
		       a.is_required, a.time_limit_minutes, a.max_attempts, a.passing_score::float8,
		       a.is_published,
		       (SELECT COUNT(*)::int FROM questions q WHERE q.assessment_id = a.id) AS question_count,
		       0, a.created_at, a.updated_at
		FROM assessments a
		LEFT JOIN course_modules cm ON cm.id = a.module_id
		WHERE a.id = $1 AND a.course_id = $2 AND a.is_published = TRUE
	`
	var a Assessment
	if err := s.pool.QueryRow(ctx, aQ, assessmentID, courseID).Scan(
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

	return LearnerAssessmentOverview{
		CourseID:       courseID,
		CourseTitle:    courseTitle,
		EnrollmentID:   enrollmentID,
		Assessment:     a,
		Attempts:       attempts,
		InProgressID:   inProgressID,
		AttemptsUsed:   used,
		CanStartNew:    inProgressID == 0 && used < a.MaxAttempts && a.QuestionCount > 0,
		RemainingTries: remaining,
	}, nil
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
		)
		const assessQ = `
			SELECT time_limit_minutes, max_attempts, is_published
			FROM assessments
			WHERE id = $1 AND course_id = $2
		`
		if err := tx.QueryRow(ctx, assessQ, assessmentID, courseID).Scan(&timeLimit, &maxAttempts, &isPublished); err != nil {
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

		// Expire any stale in_progress attempts before checking active resume or max_attempts.
		if _, err := tx.Exec(ctx, `
			UPDATE assessment_attempts
			SET status = 'expired'
			WHERE assessment_id = $1 AND enrollment_id = $2 AND status = 'in_progress' AND expires_at <= NOW()
		`, assessmentID, enrollmentID); err != nil {
			return fmt.Errorf("expire stale attempts: %w", err)
		}

		// Resume active attempt if one exists.
		err := tx.QueryRow(ctx, `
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

		var lastNum int
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(MAX(attempt_number), 0)::int
			FROM assessment_attempts
			WHERE assessment_id = $1 AND enrollment_id = $2
		`, assessmentID, enrollmentID).Scan(&lastNum); err != nil {
			return fmt.Errorf("count prior attempts: %w", err)
		}
		if lastNum >= maxAttempts {
			return ErrMaxAttemptsReached
		}

		const insQ = `
			INSERT INTO assessment_attempts (assessment_id, enrollment_id, attempt_number, status, started_at, expires_at)
			VALUES ($1, $2, $3, 'in_progress', NOW(), NOW() + make_interval(mins => $4::int))
			RETURNING id
		`
		if err := tx.QueryRow(ctx, insQ, assessmentID, enrollmentID, lastNum+1, timeLimit).Scan(&attemptID); err != nil {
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
		status          string
		isExpired       bool
		audienceAllowed bool
	)
	q := `
		SELECT aa.id, aa.assessment_id, e.course_id, c.title,
		       a.title, a.description, aa.attempt_number, a.max_attempts, a.passing_score::float8,
		       aa.started_at, aa.expires_at, aa.status, (NOW() > aa.expires_at) AS is_expired,
		       e.user_id, e.status, ` + web.AudienceAccessSQL("c", "u") + `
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
		&ownerUserID, &enrollStatus, &audienceAllowed,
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
	if status == "in_progress" && isExpired {
		_, _ = s.pool.Exec(ctx, `UPDATE assessment_attempts SET status = 'expired' WHERE id = $1 AND status = 'in_progress'`, attemptID)
		return LearnerAttemptView{}, ErrAttemptExpired
	}
	if status != "in_progress" {
		if status == "expired" {
			return LearnerAttemptView{}, ErrAttemptExpired
		}
		return LearnerAttemptView{}, ErrAttemptClosed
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

	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var enrollmentID int64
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

		if status != "in_progress" {
			if status == "expired" {
				return ErrAttemptExpired
			}
			return ErrAttemptClosed
		}

		if isExpired {
			if _, err := tx.Exec(ctx, `UPDATE assessment_attempts SET status = 'expired' WHERE id = $1`, attemptID); err != nil {
				return fmt.Errorf("mark attempt expired: %w", err)
			}
			expired = true
			return nil // commit expired status before returning ErrAttemptExpired
		}

		var passingScore float64
		if err := tx.QueryRow(ctx, `SELECT passing_score::float8 FROM assessments WHERE id = $1`, assessmentID).Scan(&passingScore); err != nil {
			return fmt.Errorf("load passing score: %w", err)
		}

		questions, err := loadQuestionsWithKeys(ctx, tx, assessmentID)
		if err != nil {
			return err
		}

		outcome, err := GradeAnswers(questions, selected, passingScore)
		if err != nil {
			return err
		}

		const insAnsQ = `
			INSERT INTO assessment_answers (attempt_id, question_id, selected_option_id, is_correct, points_awarded)
			VALUES ($1, $2, $3, $4, $5)
		`
		for _, ans := range outcome.Answers {
			if _, err := tx.Exec(ctx, insAnsQ, attemptID, ans.QuestionID, ans.SelectedOptionID, ans.IsCorrect, ans.PointsAwarded); err != nil {
				return fmt.Errorf("insert assessment answer: %w", err)
			}
		}

		if _, err := tx.Exec(ctx, `DELETE FROM assessment_answer_drafts WHERE attempt_id = $1`, attemptID); err != nil {
			return fmt.Errorf("delete draft answers: %w", err)
		}

		const updAttQ = `
			UPDATE assessment_attempts
			SET status = 'submitted',
			    score = $1,
			    max_score = $2,
			    percentage = $3,
			    passed = $4,
			    submitted_at = NOW()
			WHERE id = $5
		`
		if _, err := tx.Exec(ctx, updAttQ, outcome.Score, outcome.MaxScore, outcome.Percentage, outcome.Passed, attemptID); err != nil {
			return fmt.Errorf("update submitted attempt: %w", err)
		}

		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "assessment.attempt_submitted",
			EntityType:  "assessment_attempt",
			EntityID:    &attemptID,
			Metadata: map[string]any{
				"assessment_id": assessmentID,
				"percentage":    outcome.Percentage,
				"passed":        outcome.Passed,
			},
			IPAddress: ip,
		}); err != nil {
			return err
		}

		passed = outcome.Passed
		if outcome.Passed && s.completionEval != nil {
			if err := s.completionEval.EvaluateCompletionTx(ctx, tx, enrollmentID, ip); err != nil {
				return err
			}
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
		s.completionEval.AfterCompletionCommit(ctx)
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
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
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
		if status != "in_progress" {
			if status == "expired" {
				return ErrAttemptExpired
			}
			return ErrAttemptClosed
		}
		if isExpired {
			if _, err := tx.Exec(ctx, `UPDATE assessment_attempts SET status = 'expired' WHERE id = $1`, attemptID); err != nil {
				return fmt.Errorf("mark attempt expired: %w", err)
			}
			expired = true
			return nil // commit expired status before returning ErrAttemptExpired
		}

		// Every selected question/option must belong to this assessment.
		for qID, optID := range selected {
			var ok bool
			const validQ = `
				SELECT EXISTS (
					SELECT 1 FROM questions q
					JOIN question_options o ON o.question_id = q.id
					WHERE q.id = $1 AND q.assessment_id = $2 AND o.id = $3
				)
			`
			if err := tx.QueryRow(ctx, validQ, qID, assessmentID, optID).Scan(&ok); err != nil {
				return fmt.Errorf("validate draft answer: %w", err)
			}
			if !ok {
				return ErrInvalidAnswer
			}
		}

		if _, err := tx.Exec(ctx, `DELETE FROM assessment_answer_drafts WHERE attempt_id = $1`, attemptID); err != nil {
			return fmt.Errorf("clear draft answers: %w", err)
		}
		const insDraftQ = `
			INSERT INTO assessment_answer_drafts (attempt_id, question_id, selected_option_id)
			VALUES ($1, $2, $3)
		`
		for qID, optID := range selected {
			if _, err := tx.Exec(ctx, insDraftQ, attemptID, qID, optID); err != nil {
				return fmt.Errorf("insert draft answer: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if expired {
		return ErrAttemptExpired
	}
	return nil
}

// GetAttemptResult returns the graded summary and answer review for a submitted attempt owned by userID.
func (s *Service) GetAttemptResult(ctx context.Context, userID, attemptID int64) (AttemptResultView, error) {
	var (
		res         AttemptResultView
		ownerUserID int64
		status      string
		score       *float64
		maxScore    *float64
		percentage  *float64
		passed      *bool
		submittedAt *time.Time
	)
	var (
		maxAttempts     int
		attemptsUsed    int
		audienceAllowed bool
	)
	q := `
		SELECT aa.id, aa.assessment_id, e.course_id, c.title, a.title,
		       aa.attempt_number, a.passing_score::float8, aa.status,
		       aa.score::float8, aa.max_score::float8, aa.percentage::float8, aa.passed,
		       aa.started_at, aa.submitted_at, e.user_id, a.max_attempts,
		       (SELECT COUNT(*)::int FROM assessment_attempts used
		        WHERE used.assessment_id = aa.assessment_id AND used.enrollment_id = aa.enrollment_id),
		       ` + web.AudienceAccessSQL("c", "u") + `
		FROM assessment_attempts aa
		JOIN assessments a ON a.id = aa.assessment_id
		JOIN enrollments e ON e.id = aa.enrollment_id
		JOIN courses c ON c.id = e.course_id
		JOIN users u ON u.id = e.user_id
		WHERE aa.id = $1
	`
	err := s.pool.QueryRow(ctx, q, attemptID).Scan(
		&res.AttemptID, &res.AssessmentID, &res.CourseID, &res.CourseTitle, &res.Title,
		&res.AttemptNumber, &res.PassingScore, &status,
		&score, &maxScore, &percentage, &passed,
		&res.StartedAt, &submittedAt, &ownerUserID, &maxAttempts, &attemptsUsed, &audienceAllowed,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return AttemptResultView{}, ErrNotFound
	}
	if err != nil {
		return AttemptResultView{}, fmt.Errorf("load attempt result: %w", err)
	}
	if ownerUserID != userID || !audienceAllowed {
		return AttemptResultView{}, ErrForbidden
	}
	if status != "submitted" || score == nil || maxScore == nil || percentage == nil || passed == nil || submittedAt == nil {
		return AttemptResultView{}, ErrAttemptNotSubmitted
	}

	// Withhold the answer key while a retake is still available, so the
	// review cannot be used to memorize correct answers for the next try.
	res.AnswerKeyHidden = attemptsUsed < maxAttempts

	res.Score = *score
	res.MaxScore = *maxScore
	res.Percentage = *percentage
	res.Passed = *passed
	res.SubmittedAt = *submittedAt

	const revQ = `
		SELECT q.id, q.prompt, q.points::float8,
		       COALESCE(ans.points_awarded::float8, 0),
		       COALESCE(ans.is_correct, FALSE),
		       ans.selected_option_id,
		       COALESCE(sel.option_text, ''),
		       COALESCE(cor.option_text, '')
		FROM questions q
		LEFT JOIN assessment_answers ans ON ans.question_id = q.id AND ans.attempt_id = $1
		LEFT JOIN question_options sel ON sel.id = ans.selected_option_id
		LEFT JOIN question_options cor ON cor.question_id = q.id AND cor.is_correct = TRUE
		WHERE q.assessment_id = $2
		ORDER BY q.sort_order ASC, q.id ASC
	`
	rows, err := s.pool.Query(ctx, revQ, attemptID, res.AssessmentID)
	if err != nil {
		return AttemptResultView{}, fmt.Errorf("query attempt answer review: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var r AnswerReview
		if err := rows.Scan(
			&r.QuestionID, &r.Prompt, &r.Points, &r.PointsAwarded,
			&r.IsCorrect, &r.SelectedOptionID, &r.SelectedText, &r.CorrectOptionText,
		); err != nil {
			return AttemptResultView{}, fmt.Errorf("scan answer review: %w", err)
		}
		if res.AnswerKeyHidden {
			r.CorrectOptionText = ""
		}
		res.Reviews = append(res.Reviews, r)
	}
	return res, rows.Err()
}
