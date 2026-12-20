package assessment

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// recomputeTx re-evaluates course completion after content/policy changes.
func (s *Service) recomputeTx(ctx context.Context, tx pgx.Tx, courseID int64, ip string) ([]int64, error) {
	if s.completionEval == nil {
		return nil, nil
	}
	newly, _, err := s.completionEval.RecomputeCourseTx(ctx, tx, courseID, ip)
	return newly, err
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
