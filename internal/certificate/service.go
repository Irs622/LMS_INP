package certificate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/storage"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound               = errors.New("sertifikat atau pendaftaran tidak ditemukan")
	ErrEnrollmentNotCompleted = errors.New("sertifikat hanya dapat diterbitkan untuk pendaftaran yang sudah selesai")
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
// Revoke marks an active certificate revoked with a mandatory reason and audit entry (transactions.md §8).
func (s *Service) Revoke(ctx context.Context, actorID, certID int64, reason, ip, actorPassword string) error {
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		return ErrReasonRequired
	}
	// Re-authentication is mandatory at the service boundary: a hijacked
	// admin session alone must not revoke certificates, whoever calls.
	if err := auth.VerifyActorPassword(ctx, s.pool, actorID, actorPassword, ip); err != nil {
		return fmt.Errorf("%w: %s", ErrValidation, auth.ReauthFailureMessage(err, "kata sandi Anda tidak sesuai; sertifikat tidak dicabut"))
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
