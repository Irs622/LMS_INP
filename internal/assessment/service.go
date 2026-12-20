package assessment

import (
	"github.com/jackc/pgx/v5/pgxpool"
)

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
