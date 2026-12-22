package assessment

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"time"
)

var (
	ErrNotFound              = errors.New("asesmen, soal, atau percobaan tidak ditemukan")
	ErrForbidden             = errors.New("Anda tidak memiliki akses ke asesmen atau percobaan ini")
	ErrValidation            = errors.New("data asesmen atau soal tidak valid")
	ErrInUse                 = errors.New("asesmen atau soal tidak dapat dihapus karena sudah memiliki riwayat percobaan peserta")
	ErrAssessmentNotReady    = errors.New("asesmen belum siap dipublikasikan (wajib memiliki minimal 1 soal dengan tepat 1 jawaban benar)")
	ErrLastQuestionPublished = errors.New("tidak dapat menghapus soal terakhir pada asesmen yang sedang dipublikasikan")
	ErrMaxAttemptsReached    = errors.New("batas maksimal percobaan asesmen telah tercapai")
	ErrPrerequisitesNotMet   = errors.New("selesaikan seluruh materi wajib terlebih dahulu sebelum memulai evaluasi")
	ErrAttemptExpired        = errors.New("waktu pengerjaan asesmen telah habis")
	ErrAttemptClosed         = errors.New("percobaan asesmen sudah dikirim atau tidak lagi aktif")
	ErrAttemptNotSubmitted   = errors.New("hasil belum tersedia karena percobaan belum dikirim")
	ErrInvalidAnswer         = errors.New("jawaban yang dikirim tidak valid untuk asesmen ini")
	ErrAssessmentFrozen      = errors.New("asesmen tidak dapat diubah karena sudah memiliki percobaan peserta yang aktif atau terkirim; buat asesmen baru untuk mengubah soal atau pengaturan penilaian")
)

// CompletionEvaluator re-evaluates course completion policies.
type CompletionEvaluator interface {
	EvaluateCompletionTx(ctx context.Context, tx pgx.Tx, enrollmentID int64, ip string) error
	AfterCompletionCommit(ctx context.Context, enrollmentIDs ...int64)
	RecomputeCourse(ctx context.Context, courseID int64, ip string) ([]int64, int, error)
	RecomputeCourseTx(ctx context.Context, tx pgx.Tx, courseID int64, ip string) ([]int64, int, error)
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
	CourseID                  int64
	CourseTitle               string
	EnrollmentID              int64
	Assessment                Assessment
	Attempts                  []LearnerAttemptSummary
	InProgressID              int64
	AttemptsUsed              int
	CanStartNew               bool
	RemainingTries            int
	PrerequisitesMet          bool
	RemainingMandatoryLessons int
	TotalMandatoryLessons     int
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
