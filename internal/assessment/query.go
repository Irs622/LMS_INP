package assessment

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"inpartner-lms/internal/validate"
	"math"
	"strings"
)

type queryable interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func loadQuestionsWithKeys(ctx context.Context, q queryable, assessmentID int64) ([]Question, error) {
	const qSQL = `
		SELECT id, assessment_id, question_type, prompt, points::float8, sort_order
		FROM questions
		WHERE assessment_id = $1
		ORDER BY sort_order ASC, id ASC
	`
	rows, err := q.Query(ctx, qSQL, assessmentID)
	if err != nil {
		return nil, fmt.Errorf("query assessment questions: %w", err)
	}

	var questions []Question
	qIdx := make(map[int64]int)
	qIDs := make([]int64, 0)
	for rows.Next() {
		var item Question
		if err := rows.Scan(&item.ID, &item.AssessmentID, &item.QuestionType, &item.Prompt, &item.Points, &item.SortOrder); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan question: %w", err)
		}
		qIdx[item.ID] = len(questions)
		qIDs = append(qIDs, item.ID)
		questions = append(questions, item)
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		return nil, rowsErr
	}
	if len(qIDs) == 0 {
		return questions, nil
	}

	const optSQL = `
		SELECT id, question_id, option_text, is_correct, sort_order
		FROM question_options
		WHERE question_id = ANY($1)
		ORDER BY sort_order ASC, id ASC
	`
	optRows, err := q.Query(ctx, optSQL, qIDs)
	if err != nil {
		return nil, fmt.Errorf("query question options: %w", err)
	}

	for optRows.Next() {
		var opt QuestionOption
		if err := optRows.Scan(&opt.ID, &opt.QuestionID, &opt.OptionText, &opt.IsCorrect, &opt.SortOrder); err != nil {
			optRows.Close()
			return nil, fmt.Errorf("scan question option: %w", err)
		}
		if idx, ok := qIdx[opt.QuestionID]; ok {
			questions[idx].Options = append(questions[idx].Options, opt)
		}
	}
	optErr := optRows.Err()
	optRows.Close()
	if optErr != nil {
		return nil, optErr
	}
	return questions, nil
}

func verifyAssessmentReadyTx(ctx context.Context, tx pgx.Tx, assessmentID int64) error {
	var totalQ, validQ int
	const q = `
		SELECT COUNT(*)::int,
		       COUNT(*) FILTER (
		           WHERE (SELECT COUNT(*) FROM question_options qo WHERE qo.question_id = questions.id) >= 2
		             AND (SELECT COUNT(*) FROM question_options qo WHERE qo.question_id = questions.id AND qo.is_correct = TRUE) = 1
		       )::int
		FROM questions
		WHERE assessment_id = $1
	`
	if err := tx.QueryRow(ctx, q, assessmentID).Scan(&totalQ, &validQ); err != nil {
		return fmt.Errorf("check assessment readiness: %w", err)
	}
	if totalQ == 0 || validQ != totalQ {
		return ErrAssessmentNotReady
	}
	return nil
}

func validateModuleBelongsToCourseTx(ctx context.Context, tx pgx.Tx, courseID int64, moduleID *int64) error {
	if moduleID == nil || *moduleID <= 0 {
		return nil
	}
	var belongs bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM course_modules WHERE id = $1 AND course_id = $2)`, *moduleID, courseID).Scan(&belongs); err != nil {
		return fmt.Errorf("check assessment module: %w", err)
	}
	if !belongs {
		return fmt.Errorf("%w: modul yang dipilih bukan milik kursus ini", ErrValidation)
	}
	return nil
}

func validateAssessmentInput(in SaveAssessmentInput) (SaveAssessmentInput, error) {
	out := in
	out.Title = strings.TrimSpace(in.Title)
	out.Description = strings.TrimSpace(in.Description)
	if out.ModuleID != nil && *out.ModuleID <= 0 {
		return out, fmt.Errorf("%w: modul yang dipilih tidak valid", ErrValidation)
	}

	if out.Title == "" {
		return out, fmt.Errorf("%w: judul asesmen wajib diisi", ErrValidation)
	}
	if out.TimeLimitMinutes <= 0 || out.TimeLimitMinutes > 480 {
		return out, fmt.Errorf("%w: durasi pengerjaan harus antara 1 hingga 480 menit", ErrValidation)
	}
	if out.MaxAttempts <= 0 || out.MaxAttempts > 50 {
		return out, fmt.Errorf("%w: batas percobaan harus antara 1 hingga 50", ErrValidation)
	}
	if math.IsNaN(out.PassingScore) || math.IsInf(out.PassingScore, 0) || out.PassingScore < 0 || out.PassingScore > 100 {
		return out, fmt.Errorf("%w: nilai minimum kelulusan harus antara 0 hingga 100", ErrValidation)
	}
	// A required assessment with passing_score 0 would pass even a blank
	// submission, which is meaningless as a completion requirement. Zero
	// stays allowed for optional/practice assessments (is_required=false),
	// matching the database CHECK (0..100).
	if out.IsRequired && out.PassingScore == 0 {
		return out, fmt.Errorf("%w: nilai minimum kelulusan asesmen wajib harus lebih dari 0", ErrValidation)
	}
	for _, chk := range []error{
		validate.MaxLen("judul asesmen", out.Title, 200),
		validate.MaxLen("deskripsi asesmen", out.Description, 5000),
	} {
		if chk != nil {
			return out, fmt.Errorf("%w: %s", ErrValidation, chk.Error())
		}
	}
	return out, nil
}
