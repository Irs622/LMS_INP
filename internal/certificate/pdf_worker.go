package certificate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/storage"

	"github.com/jackc/pgx/v5"
)

const (
	// pdfMaxAttempts bounds consecutive automatic render failures before
	// only a manual RetryPDF (which resets the budget) can try again.
	pdfMaxAttempts = 5
	// pdfClaimLease bounds how long one renderer may hold the claim before
	// another renderer may take over.
	pdfClaimLease = 2 * time.Minute
	// pdfWorkerConcurrency bounds parallel PDF renders per worker tick.
	pdfWorkerConcurrency = 4
)

// pdfRetryBackoff returns the delay before the next automatic attempt after
// the given consecutive failure count (1-based). The final allowed failure
// returns 0, meaning no automatic retry is scheduled.
func pdfRetryBackoff(attempt int) time.Duration {
	switch attempt {
	case 1:
		return time.Minute
	case 2:
		return 5 * time.Minute
	case 3:
		return 15 * time.Minute
	case 4:
		return 60 * time.Minute
	default:
		return 0
	}
}

// generatePDF is a seam for tests; production rendering is
// fencing token and attempt number recorded by the atomic claim UPDATE.
type pdfClaim struct {
	token      string
	attempt    int
	oldKey     string
	number     string
	recipient  string
	recipientO string
	course     string
	sigName    string
	sigTitle   string
	issuedAt   time.Time
}

// RenderPDF renders the PDF for certID if it is due for an automatic
// attempt: active, pending/failed, retry budget left, next retry due, and
// no live claim lease. Exactly one concurrent caller wins the claim; the
// others get ErrPDFInProgress / ErrPDFAlreadyGenerated / ErrAlreadyRevoked /
// ErrPDFNotDue and must not render (so no orphan files). A failed render
// records pdf_status='failed' with exponential backoff; after
// pdfMaxAttempts consecutive failures no automatic retry is scheduled.
func (s *Service) RenderPDF(ctx context.Context, certID int64) error {
	return s.renderPDF(ctx, certID, false)
}

// renderPDF is RenderPDF with an optional force flag for manual retry:
// force ignores the schedule and resets the attempt budget, but still
// respects a live claim lease and refuses generated/revoked certificates.
func (s *Service) renderPDF(ctx context.Context, certID int64, force bool) error {
	claim, err := s.claimPDF(ctx, certID, force)
	if err != nil {
		return err
	}

	orgName := loadSettingPool(ctx, s.pool, "org_name", "PT Inpartner Optima Integra")
	// QR points at the number+name verification form: the raw token is
	// never stored (only its hash), so it cannot be re-rendered.
	verifyURL := fmt.Sprintf("%s/verify?number=%s", s.baseURL, url.QueryEscape(claim.number))

	pdfBytes, err := generatePDF(PDFData{
		OrgName:           orgName,
		CertificateNumber: claim.number,
		RecipientName:     claim.recipient,
		RecipientOrg:      claim.recipientO,
		CourseTitle:       claim.course,
		IssuedAt:          pdfIssuedDate(claim.issuedAt, s.Location()),
		SignatoryName:     claim.sigName,
		SignatoryTitle:    claim.sigTitle,
		VerifyURL:         verifyURL,
	})
	if err != nil {
		return s.failPDFClaim(ctx, certID, claim, fmt.Errorf("generate certificate pdf: %w", err))
	}

	if s.store == nil {
		return s.failPDFClaim(ctx, certID, claim, errors.New("storage belum terkonfigurasi"))
	}

	newKey, _, err := s.store.Save(storage.BucketCertificates, ".pdf", bytes.NewReader(pdfBytes))
	if err != nil {
		return s.failPDFClaim(ctx, certID, claim, fmt.Errorf("save certificate pdf: %w", err))
	}

	// Finalize only if we still own the claim and the certificate is still
	// active. If the lease expired and another renderer took over, or the
	// certificate was revoked mid-render, this updates zero rows and the
	// file we just wrote is removed instead of becoming an orphan or,
	// worse, the live PDF of a revoked certificate.
	const updQ = `
		UPDATE certificates
		SET pdf_status = 'generated',
		    pdf_storage_key = $1,
		    pdf_error = '',
		    pdf_attempt_count = 0,
		    pdf_next_retry_at = NULL,
		    pdf_claim_token = '',
		    pdf_claimed_at = NULL
		WHERE id = $2 AND status = 'active' AND pdf_claim_token = $3
	`
	tag, err := s.pool.Exec(ctx, updQ, newKey, certID, claim.token)
	if err != nil {
		s.deletePDFFile(certID, newKey)
		return fmt.Errorf("update certificate pdf_status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		s.deletePDFFile(certID, newKey)
		return s.diagnosePDFClaim(ctx, certID)
	}

	if claim.oldKey != "" && claim.oldKey != newKey {
		s.deletePDFFile(certID, claim.oldKey)
	}
	return nil
}

// claimPDF atomically takes the render lease for certID. The single
// conditional UPDATE is the synchronization point: concurrent claimants
// serialize on the row, and only the first still matches the conditions.
func (s *Service) claimPDF(ctx context.Context, certID int64, force bool) (pdfClaim, error) {
	token, err := generateClaimToken()
	if err != nil {
		return pdfClaim{}, err
	}
	// Force (manual retry) resets the budget before counting this attempt,
	// so a manual retry after exhaustion starts again at attempt 1.
	const claimQ = `
		UPDATE certificates
		SET pdf_claim_token = $2,
		    pdf_claimed_at = NOW(),
		    pdf_attempt_count = CASE WHEN $3 THEN 1 ELSE pdf_attempt_count + 1 END
		WHERE id = $1
		  AND status = 'active'
		  AND pdf_status IN ('pending', 'failed')
		  AND (pdf_claim_token = '' OR pdf_claimed_at IS NULL
		       OR pdf_claimed_at < NOW() - make_interval(secs => $4))
		  AND ($3 OR (pdf_attempt_count < $5
		              AND (pdf_next_retry_at IS NULL OR pdf_next_retry_at <= NOW())))
		RETURNING pdf_attempt_count, COALESCE(pdf_storage_key, ''),
		          certificate_number,
		          recipient_name_snapshot, recipient_org_snapshot,
		          course_title_snapshot, signatory_name_snapshot,
		          signatory_title_snapshot, issued_at
	`
	claim := pdfClaim{token: token}
	err = s.pool.QueryRow(ctx, claimQ, certID, token, force,
		int(pdfClaimLease.Seconds()), pdfMaxAttempts).Scan(
		&claim.attempt, &claim.oldKey,
		&claim.number,
		&claim.recipient, &claim.recipientO,
		&claim.course, &claim.sigName,
		&claim.sigTitle, &claim.issuedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return pdfClaim{}, s.diagnosePDFClaim(ctx, certID)
	}
	if err != nil {
		return pdfClaim{}, fmt.Errorf("claim certificate pdf render: %w", err)
	}
	return claim, nil
}

// diagnosePDFClaim explains why a claim (or a fenced finalize) matched zero
// rows, as a sentinel the handler can map to 409/503.
func (s *Service) diagnosePDFClaim(ctx context.Context, certID int64) error {
	var (
		status    string
		pdfStatus string
		claimedAt *time.Time
		hasClaim  bool
	)
	const q = `
		SELECT status, pdf_status, pdf_claimed_at,
		       pdf_claim_token <> '' AND pdf_claimed_at IS NOT NULL
		           AND pdf_claimed_at >= NOW() - make_interval(secs => $2)
		FROM certificates WHERE id = $1
	`
	err := s.pool.QueryRow(ctx, q, certID, int(pdfClaimLease.Seconds())).
		Scan(&status, &pdfStatus, &claimedAt, &hasClaim)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("diagnose certificate pdf claim: %w", err)
	}
	switch {
	case status == "revoked":
		return ErrAlreadyRevoked
	case pdfStatus == "generated":
		return ErrPDFAlreadyGenerated
	case hasClaim:
		return ErrPDFInProgress
	default:
		// Not due yet, or the automatic budget is exhausted.
		return ErrPDFNotDue
	}
}

// failPDFClaim records a render failure under the claim's fencing token:
// pdf_status='failed', backoff 1m/5m/15m/60m, and no next retry once the
// budget is exhausted. If the update matches zero rows the certificate was
// revoked or the lease was taken over mid-render; that state wins and is
// reported instead of the render error.
func (s *Service) failPDFClaim(ctx context.Context, certID int64, claim pdfClaim, renderErr error) error {
	msg := renderErr.Error()
	if len(msg) > 500 {
		msg = msg[:500]
	}
	slog.Error("certificate pdf render failed",
		"certificate_id", certID, "attempt", claim.attempt, "error", msg)
	const updQ = `
		UPDATE certificates
		SET pdf_status = 'failed',
		    pdf_error = $1,
		    pdf_next_retry_at = CASE
		        WHEN $4 > 0 THEN NOW() + make_interval(secs => $4)
		        ELSE NULL
		    END,
		    pdf_claim_token = '',
		    pdf_claimed_at = NULL
		WHERE id = $2 AND status = 'active' AND pdf_claim_token = $3
	`
	tag, err := s.pool.Exec(ctx, updQ, msg, certID, claim.token,
		int(pdfRetryBackoff(claim.attempt).Seconds()))
	if err != nil {
		return fmt.Errorf("record certificate pdf failure: %w (render error: %v)", err, renderErr)
	}
	if tag.RowsAffected() == 0 {
		return s.diagnosePDFClaim(ctx, certID)
	}
	return renderErr
}

// deletePDFFile removes a stored PDF, logging (not hiding) failures: a
// leftover file is an orphan an operator should be able to find in logs.
func (s *Service) deletePDFFile(certID int64, key string) {
	if s.store == nil || key == "" {
		return
	}
	if err := s.store.Delete(key); err != nil {
		slog.Error("delete certificate pdf file failed",
			"certificate_id", certID, "storage_key", key, "error", err)
	}
}

func generateClaimToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate pdf claim token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// ProcessPendingPDFs renders due pending/failed certificate PDFs (budget
// left, next retry due, no live lease), claiming one at a time so a
// concurrent download/manual retry of the same certificate cannot
// double-render. Returns the count rendered successfully.
func (s *Service) ProcessPendingPDFs(ctx context.Context) int {
	const q = `
		SELECT id FROM certificates
		WHERE status = 'active'
		  AND pdf_status IN ('pending', 'failed')
		  AND pdf_attempt_count < $1
		  AND (pdf_next_retry_at IS NULL OR pdf_next_retry_at <= NOW())
		  AND (pdf_claim_token = '' OR pdf_claimed_at IS NULL
		       OR pdf_claimed_at < NOW() - make_interval(secs => $2))
		ORDER BY pdf_next_retry_at ASC NULLS FIRST, issued_at ASC
		LIMIT 60
	`
	rows, err := s.pool.Query(ctx, q, pdfMaxAttempts, int(pdfClaimLease.Seconds()))
	if err != nil {
		slog.Warn("query pending certificate pdfs failed", "error", err)
		return 0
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
		slog.Warn("query pending certificate pdfs failed", "error", err)
	}
	if len(ids) == 0 {
		return 0
	}

	workers := pdfWorkerConcurrency
	if len(ids) < workers {
		workers = len(ids)
	}
	jobs := make(chan int64, len(ids))
	for _, id := range ids {
		jobs <- id
	}
	close(jobs)

	var rendered atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for id := range jobs {
				err := s.RenderPDF(ctx, id)
				switch {
				case err == nil:
					rendered.Add(1)
				case errors.Is(err, ErrPDFInProgress), errors.Is(err, ErrPDFNotDue),
					errors.Is(err, ErrPDFAlreadyGenerated), errors.Is(err, ErrAlreadyRevoked):
					// Lost the claim race or state changed since the SELECT;
					// whoever owns it now is responsible for it.
				default:
					slog.Warn("render pending certificate pdf failed", "certificate_id", id, "error", err)
				}
			}
		}()
	}
	wg.Wait()
	return int(rendered.Load())
}

// ProcessPDFForEnrollment renders the pending PDF of one enrollment's
// certificate only (scoped post-completion work). Returns 1 when rendered.
func (s *Service) ProcessPDFForEnrollment(ctx context.Context, enrollmentID int64) int {
	var certID int64
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM certificates
		WHERE enrollment_id = $1 AND status = 'active' AND pdf_status IN ('pending', 'failed')
	`, enrollmentID).Scan(&certID)
	if err != nil {
		return 0
	}
	if err := s.RenderPDF(ctx, certID); err != nil {
		if !errors.Is(err, ErrPDFInProgress) && !errors.Is(err, ErrPDFNotDue) &&
			!errors.Is(err, ErrPDFAlreadyGenerated) && !errors.Is(err, ErrAlreadyRevoked) {
			slog.Warn("render certificate pdf for enrollment failed", "enrollment_id", enrollmentID, "certificate_id", certID, "error", err)
		}
		return 0
	}
	return 1
}

// RetryPDF force-renders a certificate PDF on manual request: it ignores
// the automatic schedule and resets the attempt budget, but respects a
// live claim lease and refuses generated (ErrPDFAlreadyGenerated) or
// revoked (ErrAlreadyRevoked) certificates. Writes an audit entry on
// success.
func (s *Service) RetryPDF(ctx context.Context, actorID, certID int64, ip string) error {
	if err := s.ensureAdmin(ctx, actorID); err != nil {
		return err
	}
	if err := s.renderPDF(ctx, certID, true); err != nil {
		return err
	}
	return audit.Write(ctx, s.pool, audit.Entry{
		ActorUserID: &actorID,
		Action:      "certificate.pdf_retried",
		EntityType:  "certificate",
		EntityID:    &certID,
		IPAddress:   ip,
	})
}
