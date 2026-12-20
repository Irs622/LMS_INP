package certificate

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/validate"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound               = errors.New("sertifikat atau enrollment tidak ditemukan")
	ErrEnrollmentNotCompleted = errors.New("sertifikat hanya dapat diterbitkan untuk enrollment yang sudah selesai")
	// ErrAlreadyRevoked is returned when an operation needs an active
	// certificate but it has been revoked. Re-issuing a revoked certificate
	// is a product decision that this code deliberately does not make:
	// issuance and PDF retry refuse instead of resurrecting it.
	ErrAlreadyRevoked  = errors.New("sertifikat ini sudah dicabut dan tidak dapat diterbitkan ulang melalui jalur ini")
	ErrReasonRequired  = errors.New("alasan pencabutan sertifikat wajib diisi")
	ErrValidation      = errors.New("data sertifikat tidak valid")
	ErrForbidden       = errors.New("Anda tidak memiliki izin untuk mengelola sertifikat ini")
	ErrPDFNotAvailable = errors.New("berkas PDF sertifikat belum tersedia")
	// ErrPDFInProgress means another renderer holds the PDF claim lease.
	ErrPDFInProgress = errors.New("pembuatan PDF sertifikat sedang berjalan, silakan coba lagi sebentar lagi")
	// ErrPDFAlreadyGenerated means the PDF already exists; retrying would
	// only replace a good file, so it is refused.
	ErrPDFAlreadyGenerated = errors.New("PDF sertifikat sudah tersedia")
	// ErrPDFNotDue means the next automatic attempt is scheduled in the
	// future or the automatic retry budget is exhausted.
	ErrPDFNotDue = errors.New("pembuatan PDF sertifikat belum jatuh tempo untuk dicoba lagi")
)

// IssueOutcome describes what IssueManual actually did, so callers can
// report it honestly instead of always claiming a fresh issuance.
type IssueOutcome string

const (
	// IssueOutcomeIssued: a new certificate was created by this call.
	IssueOutcomeIssued IssueOutcome = "issued"
	// IssueOutcomeAlreadyActive: an active certificate already existed and
	// was returned unchanged; nothing was re-issued.
	IssueOutcomeAlreadyActive IssueOutcome = "already_active"
	// IssueOutcomeRevoked: a revoked certificate already existed. It is
	// never resurrected; IssueManual also returns ErrAlreadyRevoked.
	IssueOutcomeRevoked IssueOutcome = "revoked"
)

// IssueResult is the outcome of IssueManual. PDFError is set when the
// certificate was issued but its first PDF render failed; the certificate
// itself is valid and the render will be retried automatically, so this is
// reported separately from a hard issuance error.
type IssueResult struct {
	CertificateID int64
	Outcome       IssueOutcome
	PDFError      error
	// VerificationToken is the raw token, set ONLY when this call newly
	// issued the certificate. Only its hash is stored, so this is the
	// one moment it can be shown; owners can later regenerate it from
	// /my-certificates (RegenerateVerificationToken).
	VerificationToken string
}

const (
	// pdfMaxAttempts bounds consecutive automatic render failures before
	// only a manual RetryPDF (which resets the budget) can try again.
	pdfMaxAttempts = 5
	// pdfClaimLease bounds how long one renderer may hold the claim before
	// another renderer may take over.
	pdfClaimLease = 2 * time.Minute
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
// GenerateCertificatePDF (pdf.go).
var generatePDF = GenerateCertificatePDF

// pdfStore is the slice of storage the certificate service needs. It is an
// interface so tests can observe saved/deleted files without a real disk.
type pdfStore interface {
	Save(bucket, ext string, r io.Reader) (string, int64, error)
	Open(storageKey string) (*os.File, error)
	Delete(storageKey string) error
}

// Certificate represents a certificates row joined with learner/course context.
type Certificate struct {
	ID                     int64
	EnrollmentID           int64
	UserID                 int64
	CourseID               int64
	CertificateNumber      string
	RecipientNameSnapshot  string
	RecipientOrgSnapshot   string
	CourseTitleSnapshot    string
	SignatoryNameSnapshot  string
	SignatoryTitleSnapshot string
	Status                 string
	PDFStatus              string
	PDFStorageKey          string
	PDFError               string
	IssuedAt               time.Time
	RevokedAt              *time.Time
	RevocationReason       string
}

// CompletedEnrollmentOption represents a completed enrollment eligible for manual certificate issuance.
type CompletedEnrollmentOption struct {
	EnrollmentID int64
	FullName     string
	Email        string
	CourseTitle  string
	CompletedAt  time.Time
}

// Service manages certificate issuance, PDF rendering/retry, public verification, and revocation.
type Service struct {
	pool    *pgxpool.Pool
	store   pdfStore
	baseURL string
	loc     *time.Location
}

// NewService constructs a certificate Service. loc is the application
// timezone used for the certificate year sequence and PDF issue date;
// nil means Asia/Jakarta.
func NewService(pool *pgxpool.Pool, store *storage.LocalStore, baseURL string, loc *time.Location) *Service {
	if loc == nil {
		loc = config.DefaultLocation()
	}
	// Keep a nil *LocalStore as a nil interface so s.store == nil checks
	// keep working.
	var ps pdfStore
	if store != nil {
		ps = store
	}
	return &Service{
		pool:    pool,
		store:   ps,
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		loc:     loc,
	}
}

// Location returns the application timezone used by this service.
func (s *Service) Location() *time.Location {
	if s.loc == nil {
		return config.DefaultLocation()
	}
	return s.loc
}

// pdfIssuedDate converts an issue timestamp to a noon timestamp on the
// application-timezone calendar date. GenerateCertificatePDF renders the
// date via FormatDateID (process-local), so anchoring at noon local time
// keeps the printed date equal to the application-timezone date on any host.
func pdfIssuedDate(t time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = config.DefaultLocation()
	}
	local := t.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 12, 0, 0, 0, time.Local)
}

// IssueOnCompletionTx implements progress.CertificateIssuer idempotently inside an open completion transaction.
// An existing certificate is returned as-is: a revoked one is never
// resurrected by course completion either.
func (s *Service) IssueOnCompletionTx(ctx context.Context, tx pgx.Tx, enrollmentID int64) (int64, bool, error) {
	certID, isNew, _, _, err := s.issueTx(ctx, tx, enrollmentID, nil, "")
	return certID, isNew, err
}

// IssueManual issues a certificate for an already-completed enrollment and
// renders its PDF outside the transaction. The outcome is honest about what
// happened: an already-active certificate is reported as such (not as a
// fresh issuance), a revoked certificate is refused with ErrAlreadyRevoked
// instead of being silently returned as success, and a failed first PDF
// render is surfaced in IssueResult.PDFError while the certificate itself
// stands and the render is retried automatically.
func (s *Service) IssueManual(ctx context.Context, actorID, enrollmentID int64, ip string) (IssueResult, error) {
	var (
		certID     int64
		isNew      bool
		certStatus string
		token      string
	)
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := ensureAdminTx(ctx, tx, actorID); err != nil {
			return err
		}
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM enrollments WHERE id = $1 FOR UPDATE`, enrollmentID).Scan(&status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock enrollment for manual certificate: %w", err)
		}
		if status != "completed" {
			return ErrEnrollmentNotCompleted
		}

		var issueErr error
		certID, isNew, certStatus, token, issueErr = s.issueTx(ctx, tx, enrollmentID, &actorID, ip)
		return issueErr
	})
	if err != nil {
		return IssueResult{}, err
	}
	if !isNew && certStatus == "revoked" {
		return IssueResult{CertificateID: certID, Outcome: IssueOutcomeRevoked}, ErrAlreadyRevoked
	}
	if !isNew {
		return IssueResult{CertificateID: certID, Outcome: IssueOutcomeAlreadyActive}, nil
	}
	result := IssueResult{CertificateID: certID, Outcome: IssueOutcomeIssued, VerificationToken: token}
	if renderErr := s.RenderPDF(ctx, certID); renderErr != nil {
		// The certificate is issued; only its PDF failed. Report it
		// instead of swallowing it — the retry schedule recorded by
		// RenderPDF will try again automatically.
		slog.Warn("certificate issued but initial pdf render failed; automatic retry scheduled",
			"certificate_id", certID, "error", renderErr)
		result.PDFError = renderErr
	}
	return result, nil
}

// issueTx returns the certificate id, whether this call created it, and the
// certificate status ("active" for a fresh issuance, otherwise the existing
// row's status). The existing row is locked FOR UPDATE so a concurrent
// revoke cannot change the reported status mid-transaction; lock order is
// enrollment (held by callers) before certificate, matching Revoke which
// only ever locks the certificate.
func (s *Service) issueTx(ctx context.Context, tx pgx.Tx, enrollmentID int64, issuedBy *int64, ip string) (int64, bool, string, string, error) {
	var (
		existingID     int64
		existingStatus string
	)
	if err := tx.QueryRow(ctx, `SELECT id, status FROM certificates WHERE enrollment_id = $1 FOR UPDATE`, enrollmentID).Scan(&existingID, &existingStatus); err == nil {
		return existingID, false, existingStatus, "", nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, "", "", fmt.Errorf("check existing certificate: %w", err)
	}

	var (
		userID        int64
		enrollStatus  string
		recipientName string
		recipientOrg  string
		courseTitle   string
	)
	const infoQ = `
		SELECT e.user_id, e.status, u.full_name, u.organization_name, c.title
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		JOIN courses c ON c.id = e.course_id
		WHERE e.id = $1
	`
	if err := tx.QueryRow(ctx, infoQ, enrollmentID).Scan(&userID, &enrollStatus, &recipientName, &recipientOrg, &courseTitle); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, "", "", ErrNotFound
		}
		return 0, false, "", "", fmt.Errorf("load certificate snapshot source: %w", err)
	}
	if enrollStatus != "completed" {
		return 0, false, "", "", ErrEnrollmentNotCompleted
	}

	prefix := loadSettingTx(ctx, tx, "certificate_number_prefix", "INP/CERT")
	sigName := loadSettingTx(ctx, tx, "certificate_signatory_name", "Direktur PT Inpartner Optima Integra")
	sigTitle := loadSettingTx(ctx, tx, "certificate_signatory_title", "Direktur")

	year := time.Now().In(s.Location()).Year()
	const seqQ = `
		INSERT INTO certificate_sequences (year, last_number, updated_at)
		VALUES ($1, 1, NOW())
		ON CONFLICT (year) DO UPDATE
		  SET last_number = certificate_sequences.last_number + 1,
		      updated_at = NOW()
		RETURNING last_number
	`
	// Certificate-number collisions (prefix changed, sequence reset by
	// hand, restored data) must never block course completion: ON
	// CONFLICT DO NOTHING without a target absorbs ANY unique violation
	// (enrollment, number, token hash) without aborting the transaction,
	// and we retry with the next sequence number. Only a genuine
	// existing certificate for this enrollment stops the loop.
	var certID int64
	var certNum, token string
	for attempt := 0; attempt < 100; attempt++ {
		var seq int
		if err := tx.QueryRow(ctx, seqQ, year).Scan(&seq); err != nil {
			return 0, false, "", "", fmt.Errorf("increment certificate sequence: %w", err)
		}
		certNum = FormatCertificateNumber(prefix, year, seq)
		var err error
		token, err = generateVerificationToken()
		if err != nil {
			return 0, false, "", "", err
		}
		const insQ = `
			INSERT INTO certificates (
				enrollment_id, certificate_number, verification_token_hash,
				recipient_name_snapshot, recipient_org_snapshot, course_title_snapshot,
				signatory_name_snapshot, signatory_title_snapshot,
				status, pdf_status, issued_by
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'active', 'pending', $9)
			ON CONFLICT DO NOTHING
			RETURNING id
		`
		err = tx.QueryRow(ctx, insQ,
			enrollmentID, certNum, HashVerificationToken(token),
			recipientName, recipientOrg, courseTitle,
			sigName, sigTitle, issuedBy,
		).Scan(&certID)
		if err == nil {
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, false, "", "", fmt.Errorf("insert certificate: %w", err)
		}
		// Conflict: either this enrollment already has a certificate
		// (concurrent issuance) or the number/token collided.
		if err2 := tx.QueryRow(ctx, `SELECT id, status FROM certificates WHERE enrollment_id = $1 FOR UPDATE`, enrollmentID).Scan(&existingID, &existingStatus); err2 == nil {
			return existingID, false, existingStatus, "", nil
		} else if !errors.Is(err2, pgx.ErrNoRows) {
			return 0, false, "", "", fmt.Errorf("reload certificate after conflict: %w", err2)
		}
		certID = 0
	}
	if certID == 0 {
		return 0, false, "", "", fmt.Errorf("insert certificate: certificate number kept colliding after retries")
	}

	actorPtr := issuedBy
	if actorPtr == nil {
		actorPtr = &userID
	}
	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: actorPtr,
		Action:      "certificate.issued",
		EntityType:  "certificate",
		EntityID:    &certID,
		Metadata:    map[string]any{"enrollment_id": enrollmentID, "certificate_number": certNum},
		IPAddress:   ip,
	}); err != nil {
		return 0, false, "", "", err
	}

	return certID, true, "active", token, nil
}

// RegenerateVerificationToken replaces the verification token of an active
// certificate and returns the raw token exactly once (only its hash is
// stored). The owner or an admin may regenerate; the previous link stops
// working immediately. This is how an owner learns a usable verification
// link for a certificate issued automatically on completion, where nobody
// ever saw the original token.
func (s *Service) RegenerateVerificationToken(ctx context.Context, actorID, certID int64, ip string) (string, error) {
	token, err := generateVerificationToken()
	if err != nil {
		return "", err
	}
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var ownerID int64
		var status string
		if err := tx.QueryRow(ctx, `
			SELECT e.user_id, cert.status FROM certificates cert
			JOIN enrollments e ON e.id = cert.enrollment_id
			WHERE cert.id = $1 FOR UPDATE OF cert
		`, certID).Scan(&ownerID, &status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock certificate for token regeneration: %w", err)
		}
		if status != "active" {
			return ErrAlreadyRevoked
		}
		if ownerID != actorID {
			if err := ensureAdminTx(ctx, tx, actorID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE certificates SET verification_token_hash = $1 WHERE id = $2`,
			HashVerificationToken(token), certID); err != nil {
			return fmt.Errorf("regenerate verification token: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "certificate.verification_token_regenerated",
			EntityType:  "certificate",
			EntityID:    &certID,
			IPAddress:   ip,
		})
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// pdfClaim is a won render lease: the snapshot fields to render plus the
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
		LIMIT 20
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

	rendered := 0
	for _, id := range ids {
		err := s.RenderPDF(ctx, id)
		switch {
		case err == nil:
			rendered++
		case errors.Is(err, ErrPDFInProgress), errors.Is(err, ErrPDFNotDue),
			errors.Is(err, ErrPDFAlreadyGenerated), errors.Is(err, ErrAlreadyRevoked):
			// Lost the claim race or state changed since the SELECT;
			// whoever owns it now is responsible for it.
		default:
			slog.Warn("render pending certificate pdf failed", "certificate_id", id, "error", err)
		}
	}
	return rendered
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

// Revoke marks an active certificate revoked with a mandatory reason and audit entry (transactions.md §8).
func (s *Service) Revoke(ctx context.Context, actorID, certID int64, reason, ip, actorPassword string) error {
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		return ErrReasonRequired
	}
	// Re-authentication is mandatory at the service boundary: a hijacked
	// admin session alone must not revoke certificates, whoever calls.
	if err := auth.VerifyActorPassword(ctx, s.pool, actorID, actorPassword, ip); err != nil {
		return fmt.Errorf("%w: kata sandi Anda tidak sesuai; sertifikat tidak dicabut", ErrValidation)
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := ensureAdminTx(ctx, tx, actorID); err != nil {
			return err
		}
		var (
			status     string
			certNumber string
		)
		if err := tx.QueryRow(ctx, `SELECT status, certificate_number FROM certificates WHERE id = $1 FOR UPDATE`, certID).Scan(&status, &certNumber); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock certificate for revoke: %w", err)
		}
		if status == "revoked" {
			return ErrAlreadyRevoked
		}

		// Clearing the claim/schedule fences out any in-flight render:
		// its finalize/failure update requires status='active' and its
		// claim token, so it can no longer publish a PDF for this
		// certificate, and the worker will not pick it up again.
		const updQ = `
			UPDATE certificates
			SET status = 'revoked',
			    revoked_at = NOW(),
			    revoked_by = $1,
			    revocation_reason = $2,
			    pdf_next_retry_at = NULL,
			    pdf_claim_token = '',
			    pdf_claimed_at = NULL
			WHERE id = $3
		`
		if _, err := tx.Exec(ctx, updQ, actorID, cleanReason, certID); err != nil {
			return fmt.Errorf("revoke certificate: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "certificate.revoked",
			EntityType:  "certificate",
			EntityID:    &certID,
			Metadata:    map[string]any{"certificate_number": certNumber},
			IPAddress:   ip,
		})
	})
}

// GetByID fetches a certificate joined with its enrollment user_id and course_id.
func (s *Service) GetByID(ctx context.Context, certID int64) (Certificate, error) {
	const q = `
		SELECT cert.id, cert.enrollment_id, e.user_id, e.course_id,
		       cert.certificate_number,
		       cert.recipient_name_snapshot, cert.recipient_org_snapshot, cert.course_title_snapshot,
		       cert.signatory_name_snapshot, cert.signatory_title_snapshot,
		       cert.status, cert.pdf_status, COALESCE(cert.pdf_storage_key, ''), cert.pdf_error,
		       cert.issued_at, cert.revoked_at, cert.revocation_reason
		FROM certificates cert
		JOIN enrollments e ON e.id = cert.enrollment_id
		WHERE cert.id = $1
	`
	var c Certificate
	err := s.pool.QueryRow(ctx, q, certID).Scan(
		&c.ID, &c.EnrollmentID, &c.UserID, &c.CourseID,
		&c.CertificateNumber,
		&c.RecipientNameSnapshot, &c.RecipientOrgSnapshot, &c.CourseTitleSnapshot,
		&c.SignatoryNameSnapshot, &c.SignatoryTitleSnapshot,
		&c.Status, &c.PDFStatus, &c.PDFStorageKey, &c.PDFError,
		&c.IssuedAt, &c.RevokedAt, &c.RevocationReason,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Certificate{}, ErrNotFound
	}
	if err != nil {
		return Certificate{}, fmt.Errorf("get certificate by id: %w", err)
	}
	return c, nil
}

// HashVerificationToken is the at-rest form of a verification token: only
// the SHA-256 hash is stored, so a database leak does not leak usable
// verification links. Legacy tokens keep working because migration 00008
// backfills the hash of each existing token.
func HashVerificationToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// GetByNumberAndRecipient verifies by certificate number + exact recipient
// name (case-insensitive). Number alone would allow enumerating every
// recipient, since numbers are sequential.
func (s *Service) GetByNumberAndRecipient(ctx context.Context, number, recipientName string) (Certificate, error) {
	number = strings.TrimSpace(number)
	recipientName = strings.TrimSpace(recipientName)
	if number == "" || recipientName == "" {
		return Certificate{}, ErrNotFound
	}
	const q = `
		SELECT cert.id, cert.enrollment_id, e.user_id, e.course_id,
		       cert.certificate_number,
		       cert.recipient_name_snapshot, cert.recipient_org_snapshot, cert.course_title_snapshot,
		       cert.signatory_name_snapshot, cert.signatory_title_snapshot,
		       cert.status, cert.pdf_status, COALESCE(cert.pdf_storage_key, ''), cert.pdf_error,
		       cert.issued_at, cert.revoked_at, cert.revocation_reason
		FROM certificates cert
		JOIN enrollments e ON e.id = cert.enrollment_id
		WHERE cert.certificate_number = $1
		  AND LOWER(REGEXP_REPLACE(BTRIM(cert.recipient_name_snapshot), '\s+', ' ', 'g'))
		      = LOWER(REGEXP_REPLACE(BTRIM($2), '\s+', ' ', 'g'))
	`
	var c Certificate
	err := s.pool.QueryRow(ctx, q, number, recipientName).Scan(
		&c.ID, &c.EnrollmentID, &c.UserID, &c.CourseID,
		&c.CertificateNumber,
		&c.RecipientNameSnapshot, &c.RecipientOrgSnapshot, &c.CourseTitleSnapshot,
		&c.SignatoryNameSnapshot, &c.SignatoryTitleSnapshot,
		&c.Status, &c.PDFStatus, &c.PDFStorageKey, &c.PDFError,
		&c.IssuedAt, &c.RevokedAt, &c.RevocationReason,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Certificate{}, ErrNotFound
	}
	if err != nil {
		return Certificate{}, fmt.Errorf("get certificate by number: %w", err)
	}
	return c, nil
}

// GetByVerificationToken fetches a certificate for public verification by token.
func (s *Service) GetByVerificationToken(ctx context.Context, token string) (Certificate, error) {
	clean := strings.TrimSpace(token)
	if clean == "" {
		return Certificate{}, ErrNotFound
	}
	const q = `
		SELECT cert.id, cert.enrollment_id, e.user_id, e.course_id,
		       cert.certificate_number,
		       cert.recipient_name_snapshot, cert.recipient_org_snapshot, cert.course_title_snapshot,
		       cert.signatory_name_snapshot, cert.signatory_title_snapshot,
		       cert.status, cert.pdf_status, COALESCE(cert.pdf_storage_key, ''), cert.pdf_error,
		       cert.issued_at, cert.revoked_at, cert.revocation_reason
		FROM certificates cert
		JOIN enrollments e ON e.id = cert.enrollment_id
		WHERE cert.verification_token_hash = $1
	`
	var c Certificate
	err := s.pool.QueryRow(ctx, q, HashVerificationToken(clean)).Scan(
		&c.ID, &c.EnrollmentID, &c.UserID, &c.CourseID,
		&c.CertificateNumber,
		&c.RecipientNameSnapshot, &c.RecipientOrgSnapshot, &c.CourseTitleSnapshot,
		&c.SignatoryNameSnapshot, &c.SignatoryTitleSnapshot,
		&c.Status, &c.PDFStatus, &c.PDFStorageKey, &c.PDFError,
		&c.IssuedAt, &c.RevokedAt, &c.RevocationReason,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Certificate{}, ErrNotFound
	}
	if err != nil {
		return Certificate{}, fmt.Errorf("get certificate by token: %w", err)
	}
	return c, nil
}

// ListLearnerCertificates returns all certificates belonging to userID.
func (s *Service) ListLearnerCertificates(ctx context.Context, userID int64) ([]Certificate, error) {
	const q = `
		SELECT cert.id, cert.enrollment_id, e.user_id, e.course_id,
		       cert.certificate_number,
		       cert.recipient_name_snapshot, cert.recipient_org_snapshot, cert.course_title_snapshot,
		       cert.signatory_name_snapshot, cert.signatory_title_snapshot,
		       cert.status, cert.pdf_status, COALESCE(cert.pdf_storage_key, ''), cert.pdf_error,
		       cert.issued_at, cert.revoked_at, cert.revocation_reason
		FROM certificates cert
		JOIN enrollments e ON e.id = cert.enrollment_id
		WHERE e.user_id = $1
		ORDER BY cert.issued_at DESC, cert.id DESC
	`
	rows, err := s.pool.Query(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("list learner certificates: %w", err)
	}
	defer rows.Close()
	return scanCertificates(rows)
}

// ListByCourse returns certificates issued for courseID (for instructor/admin oversight).
func (s *Service) ListByCourse(ctx context.Context, courseID int64) ([]Certificate, error) {
	const q = `
		SELECT cert.id, cert.enrollment_id, e.user_id, e.course_id,
		       cert.certificate_number,
		       cert.recipient_name_snapshot, cert.recipient_org_snapshot, cert.course_title_snapshot,
		       cert.signatory_name_snapshot, cert.signatory_title_snapshot,
		       cert.status, cert.pdf_status, COALESCE(cert.pdf_storage_key, ''), cert.pdf_error,
		       cert.issued_at, cert.revoked_at, cert.revocation_reason
		FROM certificates cert
		JOIN enrollments e ON e.id = cert.enrollment_id
		WHERE e.course_id = $1
		ORDER BY cert.issued_at DESC, cert.id DESC
	`
	rows, err := s.pool.Query(ctx, q, courseID)
	if err != nil {
		return nil, fmt.Errorf("list course certificates: %w", err)
	}
	defer rows.Close()
	return scanCertificates(rows)
}

// ListAdmin returns filtered, paginated certificates for administrator management.
func (s *Service) ListAdmin(ctx context.Context, statusFilter, pdfStatusFilter, search string, page, pageSize int) ([]Certificate, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	status := strings.TrimSpace(statusFilter)
	if status != "active" && status != "revoked" {
		status = "all"
	}
	pdfStatus := strings.TrimSpace(pdfStatusFilter)
	if pdfStatus != "pending" && pdfStatus != "generated" && pdfStatus != "failed" {
		pdfStatus = "all"
	}
	searchLike := validate.LikePattern(search)

	const countQ = `
		SELECT COUNT(*)::int
		FROM certificates cert
		WHERE ($1 = 'all' OR cert.status = $1)
		  AND ($2 = 'all' OR cert.pdf_status = $2)
		  AND ($3 = '' OR LOWER(cert.certificate_number) LIKE $3 OR LOWER(cert.recipient_name_snapshot) LIKE $3 OR LOWER(cert.course_title_snapshot) LIKE $3)
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, status, pdfStatus, searchLike).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count admin certificates: %w", err)
	}

	const listQ = `
		SELECT cert.id, cert.enrollment_id, e.user_id, e.course_id,
		       cert.certificate_number,
		       cert.recipient_name_snapshot, cert.recipient_org_snapshot, cert.course_title_snapshot,
		       cert.signatory_name_snapshot, cert.signatory_title_snapshot,
		       cert.status, cert.pdf_status, COALESCE(cert.pdf_storage_key, ''), cert.pdf_error,
		       cert.issued_at, cert.revoked_at, cert.revocation_reason
		FROM certificates cert
		JOIN enrollments e ON e.id = cert.enrollment_id
		WHERE ($1 = 'all' OR cert.status = $1)
		  AND ($2 = 'all' OR cert.pdf_status = $2)
		  AND ($3 = '' OR LOWER(cert.certificate_number) LIKE $3 OR LOWER(cert.recipient_name_snapshot) LIKE $3 OR LOWER(cert.course_title_snapshot) LIKE $3)
		ORDER BY cert.issued_at DESC, cert.id DESC
		LIMIT $4 OFFSET $5
	`
	rows, err := s.pool.Query(ctx, listQ, status, pdfStatus, searchLike, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("list admin certificates: %w", err)
	}
	defer rows.Close()

	items, err := scanCertificates(rows)
	return items, total, err
}

// ListCompletedWithoutCertificate returns completed enrollments that do not yet have a certificate.
func (s *Service) ListCompletedWithoutCertificate(ctx context.Context) ([]CompletedEnrollmentOption, error) {
	const q = `
		SELECT e.id, u.full_name, u.email, c.title, e.completed_at
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		JOIN courses c ON c.id = e.course_id
		LEFT JOIN certificates cert ON cert.enrollment_id = e.id
		WHERE e.status = 'completed' AND cert.id IS NULL
		ORDER BY e.completed_at DESC
		LIMIT 100
	`
	rows, err := s.pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list completed enrollments without certificate: %w", err)
	}
	defer rows.Close()

	var list []CompletedEnrollmentOption
	for rows.Next() {
		var opt CompletedEnrollmentOption
		if err := rows.Scan(&opt.EnrollmentID, &opt.FullName, &opt.Email, &opt.CourseTitle, &opt.CompletedAt); err != nil {
			return nil, fmt.Errorf("scan completed enrollment option: %w", err)
		}
		list = append(list, opt)
	}
	return list, rows.Err()
}

// OpenPDF safely opens a stored certificate PDF file from non-public storage.
func (s *Service) OpenPDF(storageKey string) (io.ReadCloser, error) {
	if s.store == nil {
		return nil, ErrPDFNotAvailable
	}
	return s.store.Open(storageKey)
}

func scanCertificates(rows pgx.Rows) ([]Certificate, error) {
	var list []Certificate
	for rows.Next() {
		var c Certificate
		if err := rows.Scan(
			&c.ID, &c.EnrollmentID, &c.UserID, &c.CourseID,
			&c.CertificateNumber,
			&c.RecipientNameSnapshot, &c.RecipientOrgSnapshot, &c.CourseTitleSnapshot,
			&c.SignatoryNameSnapshot, &c.SignatoryTitleSnapshot,
			&c.Status, &c.PDFStatus, &c.PDFStorageKey, &c.PDFError,
			&c.IssuedAt, &c.RevokedAt, &c.RevocationReason,
		); err != nil {
			return nil, fmt.Errorf("scan certificate: %w", err)
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

func loadSettingTx(ctx context.Context, tx pgx.Tx, key, fallback string) string {
	var val string
	if err := tx.QueryRow(ctx, `SELECT value FROM system_settings WHERE key = $1`, key).Scan(&val); err == nil && strings.TrimSpace(val) != "" {
		return strings.TrimSpace(val)
	}
	return fallback
}

func loadSettingPool(ctx context.Context, pool *pgxpool.Pool, key, fallback string) string {
	var val string
	if err := pool.QueryRow(ctx, `SELECT value FROM system_settings WHERE key = $1`, key).Scan(&val); err == nil && strings.TrimSpace(val) != "" {
		return strings.TrimSpace(val)
	}
	return fallback
}

func generateVerificationToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate verification token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// AuditDownload records a certificate PDF download (sensitive read).
func (s *Service) AuditDownload(ctx context.Context, actorID, certID int64, ip string) {
	_ = audit.Write(ctx, s.pool, audit.Entry{
		ActorUserID: &actorID,
		Action:      "certificate.downloaded",
		EntityType:  "certificate",
		EntityID:    &certID,
		IPAddress:   ip,
	})
}

// ensureAdminTx / ensureAdmin enforce the admin-only rule for manual
// issuance, PDF retry, and revocation at the service boundary, for
// every actor — the route guard alone is not the authorization boundary.
func ensureAdminTx(ctx context.Context, tx pgx.Tx, actorID int64) error {
	var ok bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM users u
			JOIN user_roles ur ON ur.user_id = u.id
			JOIN roles r ON r.id = ur.role_id
			WHERE u.id = $1 AND u.status = 'active'
			  AND r.code IN ('super_admin', 'learning_admin')
		)
	`, actorID).Scan(&ok)
	if err != nil {
		return fmt.Errorf("recheck admin rights: %w", err)
	}
	if !ok {
		return ErrForbidden
	}
	return nil
}

func (s *Service) ensureAdmin(ctx context.Context, actorID int64) error {
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM users u
			JOIN user_roles ur ON ur.user_id = u.id
			JOIN roles r ON r.id = ur.role_id
			WHERE u.id = $1 AND u.status = 'active'
			  AND r.code IN ('super_admin', 'learning_admin')
		)
	`, actorID).Scan(&ok)
	if err != nil {
		return fmt.Errorf("recheck admin rights: %w", err)
	}
	if !ok {
		return ErrForbidden
	}
	return nil
}
