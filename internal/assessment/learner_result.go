package assessment

import (
	"context"
	"errors"
	"fmt"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
)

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
		enrollStatus    string
		attemptExpired  bool
	)
	q := `
		SELECT aa.id, aa.assessment_id, e.course_id, c.title, a.title,
		       aa.attempt_number, a.passing_score::float8, aa.status,
		       aa.score::float8, aa.max_score::float8, aa.percentage::float8, aa.passed,
		       aa.started_at, aa.submitted_at, e.user_id, a.max_attempts,
		       (SELECT COUNT(*)::int FROM assessment_attempts used
		        WHERE used.assessment_id = aa.assessment_id AND used.enrollment_id = aa.enrollment_id),
		       ` + web.AudienceAccessSQL("c", "u") + `, e.status, (NOW() > aa.expires_at)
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
		&res.StartedAt, &submittedAt, &ownerUserID, &maxAttempts, &attemptsUsed, &audienceAllowed, &enrollStatus, &attemptExpired,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return AttemptResultView{}, ErrNotFound
	}
	if err != nil {
		return AttemptResultView{}, fmt.Errorf("load attempt result: %w", err)
	}
	if ownerUserID != userID || !audienceAllowed || (enrollStatus != "active" && enrollStatus != "completed") {
		return AttemptResultView{}, ErrForbidden
	}
	if status == "expired" || (status == "in_progress" && attemptExpired) {
		if _, err := s.finalizeExpiredAttempt(ctx, attemptID, ""); err != nil {
			return AttemptResultView{}, err
		}
		return s.GetAttemptResult(ctx, userID, attemptID)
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
			// No per-question verdict either: for true/false IsCorrect is
			// the key itself, and points awarded are an oracle across
			// retakes. Only the learner's own answer stays visible.
			r.CorrectOptionText = ""
			r.IsCorrect = false
			r.PointsAwarded = 0
		}
		res.Reviews = append(res.Reviews, r)
	}
	return res, rows.Err()
}

// gradeAndStoreTx grades selected answers and stores them as the attempt's
// submitted result. Caller must hold enrollment -> attempt locks and have
// verified ownership/status. auto marks a server-side auto-submit at expiry:
// submitted_at is pinned to expires_at and the audit action differs.
func (s *Service) gradeAndStoreTx(ctx context.Context, tx pgx.Tx, attemptID, assessmentID, enrollmentID, userID int64, selected map[int64]int64, ip string, auto bool) (bool, error) {
	var passingScore float64
	if err := tx.QueryRow(ctx, `SELECT passing_score::float8 FROM assessments WHERE id = $1`, assessmentID).Scan(&passingScore); err != nil {
		return false, fmt.Errorf("load passing score: %w", err)
	}
	questions, err := loadQuestionsWithKeys(ctx, tx, assessmentID)
	if err != nil {
		return false, err
	}
	// Drafts may reference questions/options deleted before the freeze
	// rules existed; drop unknown selections instead of failing grading.
	if auto {
		valid := make(map[int64]map[int64]bool, len(questions))
		for _, q := range questions {
			opts := make(map[int64]bool, len(q.Options))
			for _, o := range q.Options {
				opts[o.ID] = true
			}
			valid[q.ID] = opts
		}
		for qID, optID := range selected {
			if !valid[qID][optID] {
				delete(selected, qID)
			}
		}
	}
	outcome, err := GradeAnswers(questions, selected, passingScore)
	if err != nil {
		return false, err
	}
	// Replace any pre-existing (partial/legacy) answers: ON CONFLICT DO
	// NOTHING silently kept stale rows while the stored score came from
	// the new grading, so answers and score disagreed. The attempt row
	// lock held by callers makes delete+insert atomic here.
	if _, err := tx.Exec(ctx, `DELETE FROM assessment_answers WHERE attempt_id = $1`, attemptID); err != nil {
		return false, fmt.Errorf("clear prior assessment answers: %w", err)
	}
	if len(outcome.Answers) > 0 {
		qIDs := make([]int64, len(outcome.Answers))
		optIDs := make([]int64, len(outcome.Answers))
		corrects := make([]bool, len(outcome.Answers))
		points := make([]float64, len(outcome.Answers))
		for i, ans := range outcome.Answers {
			qIDs[i] = ans.QuestionID
			optIDs[i] = ans.SelectedOptionID
			corrects[i] = ans.IsCorrect
			points[i] = ans.PointsAwarded
		}
		const insAnsQ = `
			INSERT INTO assessment_answers (attempt_id, question_id, assessment_id, selected_option_id, is_correct, points_awarded)
			SELECT $1, inp.question_id, $2, inp.selected_option_id, inp.is_correct, inp.points_awarded
			FROM UNNEST($3::bigint[], $4::bigint[], $5::boolean[], $6::float8[]) AS inp(question_id, selected_option_id, is_correct, points_awarded)
		`
		if _, err := tx.Exec(ctx, insAnsQ, attemptID, assessmentID, qIDs, optIDs, corrects, points); err != nil {
			return false, fmt.Errorf("insert assessment answers: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM assessment_answer_drafts WHERE attempt_id = $1`, attemptID); err != nil {
		return false, fmt.Errorf("delete draft answers: %w", err)
	}
	submittedAt := "NOW()"
	action := "assessment.attempt_submitted"
	if auto {
		submittedAt = "expires_at"
		action = "assessment.attempt_auto_submitted"
	}
	updAttQ := `
		UPDATE assessment_attempts
		SET status = 'submitted', score = $1, max_score = $2, percentage = $3,
		    passed = $4, submitted_at = ` + submittedAt + `
		WHERE id = $5
	`
	if _, err := tx.Exec(ctx, updAttQ, outcome.Score, outcome.MaxScore, outcome.Percentage, outcome.Passed, attemptID); err != nil {
		return false, fmt.Errorf("update submitted attempt: %w", err)
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: &userID,
		Action:      action,
		EntityType:  "assessment_attempt",
		EntityID:    &attemptID,
		Metadata:    map[string]any{"assessment_id": assessmentID, "percentage": outcome.Percentage, "passed": outcome.Passed},
		IPAddress:   ip,
	}); err != nil {
		return false, err
	}
	if outcome.Passed && s.completionEval != nil {
		if err := s.completionEval.EvaluateCompletionTx(ctx, tx, enrollmentID, ip); err != nil {
			return false, err
		}
	}
	return outcome.Passed, nil
}

// finalizeExpiredTx auto-submits an expired attempt from its autosaved
// draft. Caller holds enrollment -> attempt locks; status must be
// in_progress past expiry or legacy 'expired' without graded answers.
func (s *Service) finalizeExpiredTx(ctx context.Context, tx pgx.Tx, attemptID, assessmentID, enrollmentID, userID int64, ip string) (bool, error) {
	selected := make(map[int64]int64)
	rows, err := tx.Query(ctx, `SELECT question_id, selected_option_id FROM assessment_answer_drafts WHERE attempt_id = $1`, attemptID)
	if err != nil {
		return false, fmt.Errorf("load draft for auto-submit: %w", err)
	}
	for rows.Next() {
		var qID, optID int64
		if err := rows.Scan(&qID, &optID); err != nil {
			rows.Close()
			return false, fmt.Errorf("scan draft for auto-submit: %w", err)
		}
		selected[qID] = optID
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	return s.gradeAndStoreTx(ctx, tx, attemptID, assessmentID, enrollmentID, userID, selected, ip, true)
}

// finalizeExpiredAttempt auto-submits one attempt in its own transaction
// after re-checking ownership and expiry under lock. Returns false when the
// attempt was not (or no longer) expired-ungraded.
func (s *Service) finalizeExpiredAttempt(ctx context.Context, attemptID int64, ip string) (bool, error) {
	finalized := false
	passed := false
	var enrollmentID int64
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT enrollment_id FROM assessment_attempts WHERE id = $1`, attemptID).Scan(&enrollmentID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup attempt enrollment: %w", err)
		}
		var userID int64
		if err := tx.QueryRow(ctx, `SELECT user_id FROM enrollments WHERE id = $1 FOR UPDATE`, enrollmentID).Scan(&userID); err != nil {
			return fmt.Errorf("lock enrollment for auto-submit: %w", err)
		}
		var assessmentID int64
		var status string
		var isExpired bool
		const lockQ = `
			SELECT assessment_id, status, (NOW() > expires_at)
			FROM assessment_attempts WHERE id = $1 FOR UPDATE
		`
		if err := tx.QueryRow(ctx, lockQ, attemptID).Scan(&assessmentID, &status, &isExpired); err != nil {
			return fmt.Errorf("lock attempt for auto-submit: %w", err)
		}
		// Partial pre-existing answers must not block auto-submit forever;
		// gradeAndStoreTx replaces them from the draft. Completion is
		// separately guarded (dropped enrollment / archived course /
		// audience) in progress.evaluateCompletionTx, so grading here
		// records the truth without issuing anything.
		if !((status == "in_progress" && isExpired) || status == "expired") {
			return nil
		}
		var err error
		passed, err = s.finalizeExpiredTx(ctx, tx, attemptID, assessmentID, enrollmentID, userID, ip)
		if err != nil {
			return err
		}
		finalized = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if finalized && passed && s.completionEval != nil {
		s.completionEval.AfterCompletionCommit(ctx, enrollmentID)
	}
	return finalized, nil
}

// finalizeExpiredFor auto-submits expired attempts of one enrollment on one
// assessment (overview lazy path).
func (s *Service) finalizeExpiredFor(ctx context.Context, enrollmentID, assessmentID int64) error {
	rows, err := s.pool.Query(ctx, `
		SELECT aa.id FROM assessment_attempts aa
		WHERE aa.enrollment_id = $1 AND aa.assessment_id = $2
		  AND ((aa.status = 'in_progress' AND aa.expires_at <= NOW()) OR aa.status = 'expired')
		ORDER BY aa.id ASC
	`, enrollmentID, assessmentID)
	if err != nil {
		return fmt.Errorf("list expired attempts for overview: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.finalizeExpiredAttempt(ctx, id, ""); err != nil {
			return err
		}
	}
	return nil
}

// FinalizeExpiredAttempts auto-submits up to limit expired attempts from
// their drafts and cleans drafts of already-submitted attempts. It is the
// background safety net for learners who never return after expiry; the
// same finalization also happens lazily on overview/start/taking/result.
func (s *Service) FinalizeExpiredAttempts(ctx context.Context, limit int) (int, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT aa.id FROM assessment_attempts aa
		WHERE ((aa.status = 'in_progress' AND aa.expires_at <= NOW()) OR aa.status = 'expired')
		ORDER BY aa.expires_at ASC, aa.id ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return 0, fmt.Errorf("list expired attempts: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	finalized := 0
	for _, id := range ids {
		done, err := s.finalizeExpiredAttempt(ctx, id, "")
		if err != nil {
			return finalized, err
		}
		if done {
			finalized++
		}
	}
	// Drafts of submitted attempts are dead weight (legacy rows); bound the
	// delete per tick so a large backlog never holds a long write lock.
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM assessment_answer_drafts
		WHERE id IN (
			SELECT d.id
			FROM assessment_answer_drafts d
			JOIN assessment_attempts aa ON aa.id = d.attempt_id
			WHERE aa.status = 'submitted'
			LIMIT 500
		)
	`); err != nil {
		return finalized, fmt.Errorf("clean submitted drafts: %w", err)
	}
	return finalized, nil
}
