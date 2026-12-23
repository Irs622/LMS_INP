package certificate

import (
	"context"
	"fmt"
	"time"
)

// PDFQueueStats counts active certificates that still have no PDF.
type PDFQueueStats struct {
	Due       int           // ready for the next worker run
	Waiting   int           // rendering now, or scheduled for a later retry
	Exhausted int           // out of automatic attempts; needs a manual retry
	OldestDue time.Duration // how long the longest-waiting due PDF has been due
}

// PDFQueueStats reads the queue without claiming anything. Due uses the same
// conditions as ProcessPendingPDFs, so a growing Due means the worker is
// falling behind.
func (s *Service) PDFQueueStats(ctx context.Context) (PDFQueueStats, error) {
	const q = `
		SELECT COUNT(*) FILTER (WHERE due),
		       COUNT(*) FILTER (WHERE NOT due AND NOT exhausted),
		       COUNT(*) FILTER (WHERE exhausted),
		       COALESCE(EXTRACT(EPOCH FROM NOW() - MIN(due_since) FILTER (WHERE due)), 0)::float8
		FROM (
			SELECT unclaimed AND pdf_attempt_count >= $1 AS exhausted,
			       unclaimed AND pdf_attempt_count < $1
			           AND (pdf_next_retry_at IS NULL OR pdf_next_retry_at <= NOW()) AS due,
			       COALESCE(pdf_next_retry_at, issued_at) AS due_since
			FROM (
				SELECT pdf_attempt_count, pdf_next_retry_at, issued_at,
				       (pdf_claim_token = '' OR pdf_claimed_at IS NULL
				        OR pdf_claimed_at < NOW() - make_interval(secs => $2)) AS unclaimed
				FROM certificates
				WHERE status = 'active' AND pdf_status IN ('pending', 'failed')
			) c
		) q
	`
	var st PDFQueueStats
	var oldest float64
	if err := s.pool.QueryRow(ctx, q, pdfMaxAttempts, int(pdfClaimLease.Seconds())).
		Scan(&st.Due, &st.Waiting, &st.Exhausted, &oldest); err != nil {
		return PDFQueueStats{}, fmt.Errorf("read certificate pdf queue: %w", err)
	}
	st.OldestDue = time.Duration(max(oldest, 0) * float64(time.Second))
	return st, nil
}
