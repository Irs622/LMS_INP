package certificate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/storage"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound               = errors.New("sertifikat atau enrollment tidak ditemukan")
	ErrEnrollmentNotCompleted = errors.New("sertifikat hanya dapat diterbitkan untuk enrollment yang sudah selesai")
	ErrAlreadyRevoked         = errors.New("sertifikat ini sudah berstatus dicabut")
	ErrReasonRequired         = errors.New("alasan pencabutan sertifikat wajib diisi")
	ErrPDFNotAvailable        = errors.New("berkas PDF sertifikat belum tersedia")
)

// Certificate represents a certificates row joined with learner/course context.
type Certificate struct {
	ID                     int64
	EnrollmentID           int64
	UserID                 int64
	CourseID               int64
	CertificateNumber      string
	VerificationToken      string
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
	store   *storage.LocalStore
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
	return &Service{
		pool:    pool,
		store:   store,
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
func (s *Service) IssueOnCompletionTx(ctx context.Context, tx pgx.Tx, enrollmentID int64) (int64, bool, error) {
	return s.issueTx(ctx, tx, enrollmentID, nil, "")
}

// IssueManual issues a certificate for an already-completed enrollment and renders its PDF outside the transaction.
func (s *Service) IssueManual(ctx context.Context, actorID, enrollmentID int64, ip string) (int64, error) {
	var (
		certID int64
		isNew  bool
	)
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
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
		certID, isNew, issueErr = s.issueTx(ctx, tx, enrollmentID, &actorID, ip)
		return issueErr
	})
	if err != nil {
		return 0, err
	}
	if isNew {
		_ = s.RenderPDF(ctx, certID)
	}
	return certID, nil
}

func (s *Service) issueTx(ctx context.Context, tx pgx.Tx, enrollmentID int64, issuedBy *int64, ip string) (int64, bool, error) {
	var existingID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM certificates WHERE enrollment_id = $1`, enrollmentID).Scan(&existingID); err == nil {
		return existingID, false, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, fmt.Errorf("check existing certificate: %w", err)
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
			return 0, false, ErrNotFound
		}
		return 0, false, fmt.Errorf("load certificate snapshot source: %w", err)
	}
	if enrollStatus != "completed" {
		return 0, false, ErrEnrollmentNotCompleted
	}

	prefix := loadSettingTx(ctx, tx, "certificate_number_prefix", "INP/CERT")
	sigName := loadSettingTx(ctx, tx, "certificate_signatory_name", "Direktur PT Inpartner Optima Integra")
	sigTitle := loadSettingTx(ctx, tx, "certificate_signatory_title", "Direktur")

	year := time.Now().In(s.Location()).Year()
	var seq int
	const seqQ = `
		INSERT INTO certificate_sequences (year, last_number, updated_at)
		VALUES ($1, 1, NOW())
		ON CONFLICT (year) DO UPDATE
		  SET last_number = certificate_sequences.last_number + 1,
		      updated_at = NOW()
		RETURNING last_number
	`
	if err := tx.QueryRow(ctx, seqQ, year).Scan(&seq); err != nil {
		return 0, false, fmt.Errorf("increment certificate sequence: %w", err)
	}

	certNum := FormatCertificateNumber(prefix, year, seq)
	token, err := generateVerificationToken()
	if err != nil {
		return 0, false, err
	}

	var certID int64
	const insQ = `
		INSERT INTO certificates (
			enrollment_id, certificate_number, verification_token,
			recipient_name_snapshot, recipient_org_snapshot, course_title_snapshot,
			signatory_name_snapshot, signatory_title_snapshot,
			status, pdf_status, issued_by
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'active', 'pending', $9)
		ON CONFLICT (enrollment_id) DO NOTHING
		RETURNING id
	`
	err = tx.QueryRow(ctx, insQ,
		enrollmentID, certNum, token,
		recipientName, recipientOrg, courseTitle,
		sigName, sigTitle, issuedBy,
	).Scan(&certID)
	if errors.Is(err, pgx.ErrNoRows) {
		if err2 := tx.QueryRow(ctx, `SELECT id FROM certificates WHERE enrollment_id = $1`, enrollmentID).Scan(&existingID); err2 != nil {
			return 0, false, fmt.Errorf("reload certificate after conflict: %w", err2)
		}
		return existingID, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("insert certificate: %w", err)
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
		return 0, false, err
	}

	return certID, true, nil
}

// RenderPDF generates and stores the PDF file for certID outside any DB transaction, recording generated or failed status.
func (s *Service) RenderPDF(ctx context.Context, certID int64) error {
	cert, err := s.GetByID(ctx, certID)
	if err != nil {
		return err
	}

	orgName := loadSettingPool(ctx, s.pool, "org_name", "PT Inpartner Optima Integra")
	verifyURL := fmt.Sprintf("%s/verify/%s", s.baseURL, cert.VerificationToken)

	pdfBytes, err := GenerateCertificatePDF(PDFData{
		OrgName:           orgName,
		CertificateNumber: cert.CertificateNumber,
		RecipientName:     cert.RecipientNameSnapshot,
		RecipientOrg:      cert.RecipientOrgSnapshot,
		CourseTitle:       cert.CourseTitleSnapshot,
		IssuedAt:          pdfIssuedDate(cert.IssuedAt, s.Location()),
		SignatoryName:     cert.SignatoryNameSnapshot,
		SignatoryTitle:    cert.SignatoryTitleSnapshot,
		VerifyURL:         verifyURL,
	})
	if err != nil {
		s.markPDFFailed(ctx, certID, err)
		return fmt.Errorf("generate certificate pdf: %w", err)
	}

	if s.store == nil {
		storeErr := errors.New("storage belum terkonfigurasi")
		s.markPDFFailed(ctx, certID, storeErr)
		return storeErr
	}

	newKey, _, err := s.store.Save(storage.BucketCertificates, ".pdf", bytes.NewReader(pdfBytes))
	if err != nil {
		s.markPDFFailed(ctx, certID, err)
		return fmt.Errorf("save certificate pdf: %w", err)
	}

	const updQ = `
		UPDATE certificates
		SET pdf_status = 'generated',
		    pdf_storage_key = $1,
		    pdf_error = ''
		WHERE id = $2
	`
	if _, err := s.pool.Exec(ctx, updQ, newKey, certID); err != nil {
		_ = s.store.Delete(newKey)
		return fmt.Errorf("update certificate pdf_status: %w", err)
	}

	if cert.PDFStorageKey != "" && cert.PDFStorageKey != newKey {
		_ = s.store.Delete(cert.PDFStorageKey)
	}
	return nil
}

func (s *Service) markPDFFailed(ctx context.Context, certID int64, renderErr error) {
	msg := renderErr.Error()
	if len(msg) > 500 {
		msg = msg[:500]
	}
	slog.Error("certificate pdf render failed", "certificate_id", certID, "error", msg)
	_, _ = s.pool.Exec(ctx, `UPDATE certificates SET pdf_status = 'failed', pdf_error = $1 WHERE id = $2`, msg, certID)
}

// ProcessPendingPDFs renders pending certificate PDFs outside DB transactions and returns the count rendered successfully.
func (s *Service) ProcessPendingPDFs(ctx context.Context) int {
	rows, err := s.pool.Query(ctx, `SELECT id FROM certificates WHERE pdf_status = 'pending' ORDER BY issued_at ASC LIMIT 20`)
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

	rendered := 0
	for _, id := range ids {
		if err := s.RenderPDF(ctx, id); err == nil {
			rendered++
		}
	}
	return rendered
}

// RetryPDF re-runs PDF rendering for a certificate and writes an audit log entry.
func (s *Service) RetryPDF(ctx context.Context, actorID, certID int64, ip string) error {
	if _, err := s.GetByID(ctx, certID); err != nil {
		return err
	}
	if err := s.RenderPDF(ctx, certID); err != nil {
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
func (s *Service) Revoke(ctx context.Context, actorID, certID int64, reason, ip string) error {
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		return ErrReasonRequired
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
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

		const updQ = `
			UPDATE certificates
			SET status = 'revoked',
			    revoked_at = NOW(),
			    revoked_by = $1,
			    revocation_reason = $2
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
			Metadata:    map[string]any{"certificate_number": certNumber, "reason": cleanReason},
			IPAddress:   ip,
		})
	})
}

// GetByID fetches a certificate joined with its enrollment user_id and course_id.
func (s *Service) GetByID(ctx context.Context, certID int64) (Certificate, error) {
	const q = `
		SELECT cert.id, cert.enrollment_id, e.user_id, e.course_id,
		       cert.certificate_number, cert.verification_token,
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
		&c.CertificateNumber, &c.VerificationToken,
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

// GetByVerificationToken fetches a certificate for public verification by token.
func (s *Service) GetByVerificationToken(ctx context.Context, token string) (Certificate, error) {
	clean := strings.TrimSpace(token)
	if clean == "" {
		return Certificate{}, ErrNotFound
	}
	const q = `
		SELECT cert.id, cert.enrollment_id, e.user_id, e.course_id,
		       cert.certificate_number, cert.verification_token,
		       cert.recipient_name_snapshot, cert.recipient_org_snapshot, cert.course_title_snapshot,
		       cert.signatory_name_snapshot, cert.signatory_title_snapshot,
		       cert.status, cert.pdf_status, COALESCE(cert.pdf_storage_key, ''), cert.pdf_error,
		       cert.issued_at, cert.revoked_at, cert.revocation_reason
		FROM certificates cert
		JOIN enrollments e ON e.id = cert.enrollment_id
		WHERE cert.verification_token = $1
	`
	var c Certificate
	err := s.pool.QueryRow(ctx, q, clean).Scan(
		&c.ID, &c.EnrollmentID, &c.UserID, &c.CourseID,
		&c.CertificateNumber, &c.VerificationToken,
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
		       cert.certificate_number, cert.verification_token,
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
		       cert.certificate_number, cert.verification_token,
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
	searchLike := ""
	if trimmed := strings.TrimSpace(search); trimmed != "" {
		searchLike = "%" + strings.ToLower(trimmed) + "%"
	}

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
		       cert.certificate_number, cert.verification_token,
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
			&c.CertificateNumber, &c.VerificationToken,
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
