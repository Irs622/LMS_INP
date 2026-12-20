package assessment

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/validate"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound              = errors.New("asesmen, soal, atau percobaan tidak ditemukan")
	ErrForbidden             = errors.New("Anda tidak memiliki akses ke asesmen atau percobaan ini")
	ErrValidation            = errors.New("data asesmen atau soal tidak valid")
	ErrInUse                 = errors.New("asesmen atau soal tidak dapat dihapus karena sudah memiliki riwayat percobaan peserta")
	ErrAssessmentNotReady    = errors.New("asesmen belum siap dipublikasikan (wajib memiliki minimal 1 soal dengan tepat 1 jawaban benar)")
	ErrLastQuestionPublished = errors.New("tidak dapat menghapus soal terakhir pada asesmen yang sedang dipublikasikan")
	ErrMaxAttemptsReached    = errors.New("batas maksimal percobaan asesmen telah tercapai")
	ErrAttemptExpired        = errors.New("waktu pengerjaan asesmen telah habis")
	ErrAttemptClosed         = errors.New("percobaan asesmen sudah dikirim atau tidak lagi aktif")
	ErrAttemptNotSubmitted   = errors.New("hasil belum tersedia karena percobaan belum dikirim")
	ErrInvalidAnswer         = errors.New("jawaban yang dikirim tidak valid untuk asesmen ini")
	ErrAssessmentFrozen      = errors.New("asesmen tidak dapat diubah karena sudah memiliki percobaan peserta yang aktif atau terkirim; buat asesmen baru untuk mengubah soal atau pengaturan penilaian")
)

// CompletionEvaluator re-evaluates course completion policies inside an open transaction.
type CompletionEvaluator interface {
	EvaluateCompletionTx(ctx context.Context, tx pgx.Tx, enrollmentID int64, ip string) error
	AfterCompletionCommit(ctx context.Context)
}

// Assessment represents an assessments row with summary counts for management views.
type Assessment struct {
	ID               int64
	CourseID         int64
	ModuleID         *int64
	ModuleTitle      string
	Title            string
	Description      string
	IsRequired       bool
	TimeLimitMinutes int
	MaxAttempts      int
	PassingScore     float64
	IsPublished      bool
	QuestionCount    int
	AttemptCount     int
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// Question represents a question and its options (including answer keys for management & server grading only).
type Question struct {
	ID           int64
	AssessmentID int64
	QuestionType string
	Prompt       string
	Points       float64
	SortOrder    int
	Options      []QuestionOption
}

// QuestionOption represents a question_options row including IsCorrect (never exposed to unsubmitted learner views).
type QuestionOption struct {
	ID         int64
	QuestionID int64
	OptionText string
	IsCorrect  bool
	SortOrder  int
}

// SaveAssessmentInput holds validated fields for creating or updating an assessment.
type SaveAssessmentInput struct {
	ModuleID         *int64
	Title            string
	Description      string
	IsRequired       bool
	TimeLimitMinutes int
	MaxAttempts      int
	PassingScore     float64
	IsPublished      bool
}

// OptionInput represents a single option submitted when creating a question.
type OptionInput struct {
	Text      string
	IsCorrect bool
}

// SaveQuestionInput holds fields for creating a single_choice or true_false question.
type SaveQuestionInput struct {
	QuestionType string
	Prompt       string
	Points       float64
	SortOrder    int
	Options      []OptionInput
}

// ParticipantAttemptRow displays a learner's attempt in instructor/admin results view.
type ParticipantAttemptRow struct {
	AttemptID     int64
	UserID        int64
	FullName      string
	Email         string
	AttemptNumber int
	Status        string
	Score         *float64
	MaxScore      *float64
	Percentage    *float64
	Passed        *bool
	StartedAt     time.Time
	SubmittedAt   *time.Time
}

// LearnerAttemptSummary summarizes a learner's past or ongoing attempt on the assessment overview page.
type LearnerAttemptSummary struct {
	ID            int64
	AttemptNumber int
	Status        string
	Score         *float64
	MaxScore      *float64
	Percentage    *float64
	Passed        *bool
	StartedAt     time.Time
	ExpiresAt     time.Time
	SubmittedAt   *time.Time
}

// LearnerAssessmentOverview provides assessment metadata and the learner's attempt history.
type LearnerAssessmentOverview struct {
	CourseID       int64
	CourseTitle    string
	EnrollmentID   int64
	Assessment     Assessment
	Attempts       []LearnerAttemptSummary
	InProgressID   int64
	AttemptsUsed   int
	CanStartNew    bool
	RemainingTries int
}

// LearnerOption contains ONLY learner-safe option fields (strictly no IsCorrect).
type LearnerOption struct {
	ID         int64
	OptionText string
	SortOrder  int
}

// LearnerQuestion contains ONLY learner-safe question fields (strictly no answer keys).
type LearnerQuestion struct {
	ID           int64
	QuestionType string
	Prompt       string
	Points       float64
	SortOrder    int
	Options      []LearnerOption
	// SelectedOptionID is the learner's autosaved draft choice (0 = none),
	// restored when the attempt page is reloaded.
	SelectedOptionID int64
}

// LearnerAttemptView provides everything needed to render an active quiz attempt without leaking answer keys.
type LearnerAttemptView struct {
	AttemptID     int64
	AssessmentID  int64
	CourseID      int64
	CourseTitle   string
	Title         string
	Description   string
	AttemptNumber int
	MaxAttempts   int
	PassingScore  float64
	StartedAt     time.Time
	ExpiresAt     time.Time
	Questions     []LearnerQuestion
}

// AnswerReview represents a single graded question shown only after attempt submission.
type AnswerReview struct {
	QuestionID        int64
	Prompt            string
	Points            float64
	PointsAwarded     float64
	IsCorrect         bool
	SelectedOptionID  *int64
	SelectedText      string
	CorrectOptionText string
}

// AttemptResultView provides graded attempt results and answer review for a submitted attempt.
type AttemptResultView struct {
	AttemptID     int64
	AssessmentID  int64
	CourseID      int64
	CourseTitle   string
	Title         string
	AttemptNumber int
	PassingScore  float64
	Score         float64
	MaxScore      float64
	Percentage    float64
	Passed        bool
	StartedAt     time.Time
	SubmittedAt   time.Time
	// AnswerKeyHidden is true while the learner still has attempts left;
	// correct answers are withheld so review cannot be used to ace a retake.
	AnswerKeyHidden bool
	Reviews         []AnswerReview
}

// GradedAnswer stores a single question's server-computed grade.
type GradedAnswer struct {
	QuestionID       int64
	SelectedOptionID int64
	IsCorrect        bool
	PointsAwarded    float64
}

// GradeOutcome summarizes server-side grading across all questions of an assessment.
type GradeOutcome struct {
	Score      float64
	MaxScore   float64
	Percentage float64
	Passed     bool
	Answers    []GradedAnswer
}

// ValidateQuestionInput normalizes and validates single_choice or true_false question inputs.
func ValidateQuestionInput(in SaveQuestionInput) (SaveQuestionInput, error) {
	out := SaveQuestionInput{
		QuestionType: strings.TrimSpace(in.QuestionType),
		Prompt:       strings.TrimSpace(in.Prompt),
		Points:       in.Points,
		SortOrder:    in.SortOrder,
	}
	if out.Prompt == "" {
		return out, fmt.Errorf("%w: teks pertanyaan wajib diisi", ErrValidation)
	}
	if err := validate.MaxLen("teks pertanyaan", out.Prompt, 2000); err != nil {
		return out, fmt.Errorf("%w: %s", ErrValidation, err.Error())
	}
	if math.IsNaN(out.Points) || math.IsInf(out.Points, 0) || out.Points <= 0 {
		return out, fmt.Errorf("%w: poin soal harus lebih dari 0", ErrValidation)
	}
	if out.SortOrder <= 0 {
		out.SortOrder = 1
	}

	switch out.QuestionType {
	case "single_choice":
		var cleanOpts []OptionInput
		correctCount := 0
		for _, opt := range in.Options {
			txt := strings.TrimSpace(opt.Text)
			if txt == "" {
				continue
			}
			if err := validate.MaxLen("pilihan jawaban", txt, 500); err != nil {
				return out, fmt.Errorf("%w: %s", ErrValidation, err.Error())
			}
			cleanOpts = append(cleanOpts, OptionInput{Text: txt, IsCorrect: opt.IsCorrect})
			if opt.IsCorrect {
				correctCount++
			}
		}
		if len(cleanOpts) < 2 || len(cleanOpts) > 6 {
			return out, fmt.Errorf("%w: soal pilihan ganda harus memiliki 2 hingga 6 pilihan jawaban", ErrValidation)
		}
		if correctCount != 1 {
			return out, fmt.Errorf("%w: soal harus memiliki tepat satu pilihan jawaban yang benar", ErrValidation)
		}
		out.Options = cleanOpts

	case "true_false":
		if len(in.Options) != 2 {
			return out, fmt.Errorf("%w: soal benar/salah harus memiliki 2 pilihan (Benar dan Salah)", ErrValidation)
		}
		correctCount := 0
		cleanOpts := make([]OptionInput, 2)
		for i := 0; i < 2; i++ {
			txt := strings.TrimSpace(in.Options[i].Text)
			if txt == "" {
				if i == 0 {
					txt = "Benar"
				} else {
					txt = "Salah"
				}
			}
			cleanOpts[i] = OptionInput{Text: txt, IsCorrect: in.Options[i].IsCorrect}
			if in.Options[i].IsCorrect {
				correctCount++
			}
		}
		if correctCount != 1 {
			return out, fmt.Errorf("%w: soal benar/salah harus memiliki tepat satu jawaban yang benar", ErrValidation)
		}
		out.Options = cleanOpts

	default:
		return out, fmt.Errorf("%w: tipe soal hanya mendukung pilihan ganda tunggal atau benar/salah", ErrValidation)
	}

	return out, nil
}

// GradeAnswers grades selected option IDs strictly on the server against questions.
func GradeAnswers(questions []Question, selected map[int64]int64, passingScore float64) (GradeOutcome, error) {
	if len(questions) == 0 {
		return GradeOutcome{}, ErrAssessmentNotReady
	}

	questionMap := make(map[int64]Question, len(questions))
	for _, q := range questions {
		questionMap[q.ID] = q
	}

	for qID, optID := range selected {
		q, ok := questionMap[qID]
		if !ok {
			return GradeOutcome{}, ErrInvalidAnswer
		}
		validOpt := false
		for _, opt := range q.Options {
			if opt.ID == optID {
				validOpt = true
				break
			}
		}
		if !validOpt {
			return GradeOutcome{}, ErrInvalidAnswer
		}
	}

	var score, maxScore float64
	answers := make([]GradedAnswer, 0, len(selected))

	for _, q := range questions {
		maxScore += q.Points
		chosenID, answered := selected[q.ID]
		if !answered {
			continue
		}

		var correctID int64
		for _, opt := range q.Options {
			if opt.IsCorrect {
				correctID = opt.ID
				break
			}
		}

		isCorrect := correctID > 0 && chosenID == correctID
		awarded := 0.0
		if isCorrect {
			awarded = q.Points
			score += q.Points
		}
		answers = append(answers, GradedAnswer{
			QuestionID:       q.ID,
			SelectedOptionID: chosenID,
			IsCorrect:        isCorrect,
			PointsAwarded:    awarded,
		})
	}

	if maxScore <= 0 {
		return GradeOutcome{}, ErrAssessmentNotReady
	}

	percentage := math.Round((score/maxScore)*10000) / 100
	if percentage > 100 {
		percentage = 100
	}

	return GradeOutcome{
		Score:      math.Round(score*100) / 100,
		MaxScore:   math.Round(maxScore*100) / 100,
		Percentage: percentage,
		Passed:     percentage+1e-9 >= passingScore,
		Answers:    answers,
	}, nil
}

// Service manages assessments, question banks, timed attempts, and server-side grading.
type Service struct {
	pool           *pgxpool.Pool
	completionEval CompletionEvaluator
}

// NewService constructs an assessment Service.
func NewService(pool *pgxpool.Pool, completionEval CompletionEvaluator) *Service {
	return &Service{
		pool:           pool,
		completionEval: completionEval,
	}
}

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
			Metadata:    map[string]any{"course_id": courseID, "title": clean.Title},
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

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			courseID       int64
			curRequired    bool
			curTimeLimit   int
			curMaxAttempts int
			curPassing     float64
		)
		if err := tx.QueryRow(ctx, `
			SELECT course_id, is_required, time_limit_minutes, max_attempts, passing_score::float8
			FROM assessments WHERE id = $1 FOR UPDATE
		`, assessmentID).Scan(&courseID, &curRequired, &curTimeLimit, &curMaxAttempts, &curPassing); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock assessment for update: %w", err)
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

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "assessment.updated",
			EntityType:  "assessment",
			EntityID:    &assessmentID,
			Metadata:    map[string]any{"title": clean.Title, "is_published": clean.IsPublished},
			IPAddress:   ip,
		})
	})
}

// Delete deletes an assessment unless learner attempts already exist.
func (s *Service) Delete(ctx context.Context, actorID, assessmentID int64, ip string) (courseID int64, err error) {
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `DELETE FROM assessments WHERE id = $1 RETURNING course_id`, assessmentID).Scan(&courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			if database.IsForeignKeyViolation(err) {
				return ErrInUse
			}
			return fmt.Errorf("delete assessment: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "assessment.deleted",
			EntityType:  "assessment",
			EntityID:    &assessmentID,
			Metadata:    map[string]any{"course_id": courseID},
			IPAddress:   ip,
		})
	})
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
		var exists int64
		if err := tx.QueryRow(ctx, `SELECT id FROM assessments WHERE id = $1 FOR UPDATE`, assessmentID).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock assessment for question insert: %w", err)
		}
		if err := ensureAssessmentMutableTx(ctx, tx, assessmentID); err != nil {
			return err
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
		const lockQ = `
			SELECT q.assessment_id, a.is_published
			FROM questions q
			JOIN assessments a ON a.id = q.assessment_id
			WHERE q.id = $1
			FOR UPDATE OF a
		`
		if err := tx.QueryRow(ctx, lockQ, questionID).Scan(&assessmentID, &isPublished); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock question for delete: %w", err)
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
// assessment has a live attempt (in_progress and not yet expired) or any
// submitted attempt. Grading and answer review read the current questions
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
			  AND (status = 'submitted' OR (status = 'in_progress' AND expires_at > NOW()))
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

// ListResultsForManage returns all participant attempts on assessmentID for instructors and admins.
func (s *Service) ListResultsForManage(ctx context.Context, assessmentID int64) (Assessment, []ParticipantAttemptRow, error) {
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
	`
	rows, err := s.pool.Query(ctx, q, assessmentID)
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
