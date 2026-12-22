package assessment

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// recomputeAfterCommit re-evaluates course completion in separate short
// transactions after the mutation transaction has committed.
func (s *Service) recomputeAfterCommit(ctx context.Context, courseID int64, ip string) error {
	if s.completionEval == nil {
		return nil
	}
	newly, _, err := s.completionEval.RecomputeCourse(ctx, courseID, ip)
	if err != nil {
		return err
	}
	if len(newly) > 0 {
		s.completionEval.AfterCompletionCommit(ctx, newly...)
	}
	return nil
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
