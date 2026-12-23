package certificate

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/validate"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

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
	} else if page > 1000 {
		page = 1000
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

// EligibleOptionLimit bounds the manual-issue dropdown. Issued entries leave
// the list, so older ones become selectable as the backlog is worked off; the
// page says so when the limit is reached.
const EligibleOptionLimit = 500

// ListCompletedWithoutCertificate returns the most recently completed
// enrollments that do not yet have a certificate, at most EligibleOptionLimit.
func (s *Service) ListCompletedWithoutCertificate(ctx context.Context) ([]CompletedEnrollmentOption, error) {
	const q = `
		SELECT e.id, u.full_name, u.email, c.title, e.completed_at
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		JOIN courses c ON c.id = e.course_id
		LEFT JOIN certificates cert ON cert.enrollment_id = e.id
		WHERE e.status = 'completed' AND cert.id IS NULL
		ORDER BY e.completed_at DESC
		LIMIT $1
	`
	rows, err := s.pool.Query(ctx, q, EligibleOptionLimit)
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
// Callers must fail closed when this returns an error so no PDF leaves
// the server without an audit trail.
func (s *Service) AuditDownload(ctx context.Context, actorID, certID int64, ip string) error {
	return audit.Write(ctx, s.pool, audit.Entry{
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
