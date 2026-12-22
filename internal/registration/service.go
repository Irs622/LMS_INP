package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/validate"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrEmailAlreadyRegistered  = errors.New("email sudah terdaftar pada akun aktif atau internal")
	ErrPendingRequestExists    = errors.New("permohonan registrasi untuk email ini masih menunggu persetujuan administrator")
	ErrRequestNotFound         = errors.New("permohonan registrasi tidak ditemukan")
	ErrRequestAlreadyProcessed = errors.New("permohonan registrasi ini sudah diproses sebelumnya")
	ErrReviewNotesRequired     = errors.New("alasan penolakan wajib diisi")
	ErrValidation              = errors.New("data pendaftaran tidak valid")
)

// RegisterInput holds user-submitted external registration fields.
type RegisterInput struct {
	FullName         string
	Email            string
	Phone            string
	OrganizationName string
	Password         string
	PasswordConfirm  string
	ApplicantNotes   string
}

// RequestRow represents a registration request joined with applicant and reviewer details.
// For a reapplication (IsReapplication), FullName/OrganizationName/Phone hold the
// newly submitted values that are still pending approval, while the Previous*
// fields hold the values currently stored on the existing account.
type RequestRow struct {
	ID                       int64
	UserID                   int64
	Email                    string
	FullName                 string
	OrganizationName         string
	Phone                    string
	IsReapplication          bool
	PreviousFullName         string
	PreviousOrganizationName string
	PreviousPhone            string
	UserStatus               string
	Status                   string
	ApplicantNotes           string
	ReviewerName             string
	ReviewedAt               *time.Time
	ReviewNotes              string
	CreatedAt                time.Time
}

// Service manages external registration intake and administrator approval workflows.
type Service struct {
	pool *pgxpool.Pool
}

// NewService constructs a registration Service.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// RegisterExternal validates input and opens a pending request. A brand-new email
// creates an inactive external account. For an existing inactive external account
// (reapplication after rejection) the account row is left untouched: the newly
// submitted profile and password hash are stored on the pending request only and
// are applied to the account if and when an administrator approves it. This keeps
// anyone who merely knows the email from resetting the account credentials.
func (s *Service) RegisterExternal(ctx context.Context, in RegisterInput, ip string) (int64, error) {
	fullName := strings.TrimSpace(in.FullName)
	phone := strings.TrimSpace(in.Phone)
	orgName := strings.TrimSpace(in.OrganizationName)
	notes := strings.TrimSpace(in.ApplicantNotes)

	if fullName == "" {
		return 0, fmt.Errorf("%w: nama lengkap wajib diisi", ErrValidation)
	}
	email, err := validate.Email(in.Email)
	if err != nil {
		return 0, fmt.Errorf("%w: format email tidak valid", ErrValidation)
	}
	for _, chk := range []error{
		validate.MaxLen("nama lengkap", fullName, 150),
		validate.MaxLen("nomor telepon", phone, 32),
		validate.MaxLen("nama instansi", orgName, 200),
		validate.MaxLen("catatan pemohon", notes, 2000),
		validate.MaxLen("kata sandi", in.Password, 128),
	} {
		if chk != nil {
			return 0, fmt.Errorf("%w: %s", ErrValidation, chk.Error())
		}
	}
	if len(in.Password) < 8 {
		return 0, fmt.Errorf("%w: kata sandi minimal 8 karakter", ErrValidation)
	}
	if in.Password != in.PasswordConfirm {
		return 0, fmt.Errorf("%w: konfirmasi kata sandi tidak cocok", ErrValidation)
	}

	// Compute Argon2id hash before opening the DB transaction.
	passwordHash, err := auth.HashPassword(ctx, in.Password)
	if err != nil {
		return 0, fmt.Errorf("hash registration password: %w", err)
	}

	var requestID int64
	isReapplication := false
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			userID   int64
			category string
			status   string
		)
		const findUserQ = `SELECT id, category, status FROM users WHERE email = $1 FOR UPDATE`
		err := tx.QueryRow(ctx, findUserQ, email).Scan(&userID, &category, &status)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			const insertUserQ = `
				INSERT INTO users (email, password_hash, full_name, category, status, organization_name, phone, must_change_password)
				VALUES ($1, $2, $3, 'external', 'inactive', $4, $5, FALSE)
				RETURNING id
			`
			if err := tx.QueryRow(ctx, insertUserQ, email, passwordHash, fullName, orgName, phone).Scan(&userID); err != nil {
				return fmt.Errorf("insert external user: %w", err)
			}

		case err != nil:
			return fmt.Errorf("lock existing user: %w", err)

		default:
			if category != "external" || status != "inactive" {
				return ErrEmailAlreadyRegistered
			}

			var lastStatus string
			const lastReqQ = `
				SELECT status
				FROM registration_requests
				WHERE user_id = $1
				ORDER BY created_at DESC, id DESC
				LIMIT 1
			`
			reqErr := tx.QueryRow(ctx, lastReqQ, userID).Scan(&lastStatus)
			if reqErr != nil && !errors.Is(reqErr, pgx.ErrNoRows) {
				return fmt.Errorf("check last registration request: %w", reqErr)
			}
			if reqErr == nil {
				if lastStatus == "pending" {
					return ErrPendingRequestExists
				}
				if lastStatus == "approved" {
					return ErrEmailAlreadyRegistered
				}
			}

			// Reapplication: do NOT touch the existing account. The submitted
			// values are staged on the pending request below and only applied
			// on approval (see Approve).
			isReapplication = true
		}

		pendingFullName, pendingOrgName, pendingPhone, pendingPasswordHash := "", "", "", ""
		if isReapplication {
			pendingFullName, pendingOrgName, pendingPhone, pendingPasswordHash = fullName, orgName, phone, passwordHash
		}
		const insertReqQ = `
			INSERT INTO registration_requests (
				user_id, status, applicant_notes, is_reapplication,
				pending_full_name, pending_organization_name, pending_phone, pending_password_hash
			)
			VALUES ($1, 'pending', $2, $3, $4, $5, $6, $7)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, insertReqQ, userID, notes, isReapplication,
			pendingFullName, pendingOrgName, pendingPhone, pendingPasswordHash).Scan(&requestID); err != nil {
			if database.IsUniqueViolation(err) {
				return ErrPendingRequestExists
			}
			return fmt.Errorf("insert registration request: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: nil,
			Action:      "registration.submitted",
			EntityType:  "registration_request",
			EntityID:    &requestID,
			Metadata:    map[string]any{"user_id": userID, "is_reapplication": isReapplication},
			IPAddress:   ip,
		})
	})
	if err != nil {
		return 0, err
	}
	return requestID, nil
}

// ListRequests queries registration requests filtered by status and search term with pagination.
func (s *Service) ListRequests(ctx context.Context, statusFilter, search string, page, pageSize int) ([]RequestRow, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}

	statusNorm := strings.TrimSpace(statusFilter)
	if statusNorm != "" && statusNorm != "pending" && statusNorm != "approved" && statusNorm != "rejected" && statusNorm != "all" {
		statusNorm = "pending"
	}
	if statusNorm == "" {
		statusNorm = "pending"
	}

	searchLike := validate.LikePattern(search)

	const countQ = `
		SELECT COUNT(*)::int
		FROM registration_requests rr
		JOIN users u ON u.id = rr.user_id
		WHERE ($1 = 'all' OR rr.status = $1)
		  AND ($2 = '' OR LOWER(u.full_name) LIKE $2 OR LOWER(u.email) LIKE $2 OR LOWER(u.organization_name) LIKE $2)
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, statusNorm, searchLike).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count registration requests: %w", err)
	}

	const listQ = `
		SELECT rr.id, rr.user_id, u.email,
		       CASE WHEN rr.is_reapplication AND rr.pending_full_name <> '' THEN rr.pending_full_name ELSE u.full_name END,
		       CASE WHEN rr.is_reapplication THEN rr.pending_organization_name ELSE u.organization_name END,
		       CASE WHEN rr.is_reapplication THEN rr.pending_phone ELSE u.phone END,
		       rr.is_reapplication, u.full_name, u.organization_name, u.phone, u.status,
		       rr.status, rr.applicant_notes, COALESCE(rev.full_name, ''), rr.reviewed_at, rr.review_notes, rr.created_at
		FROM registration_requests rr
		JOIN users u ON u.id = rr.user_id
		LEFT JOIN users rev ON rev.id = rr.reviewed_by
		WHERE ($1 = 'all' OR rr.status = $1)
		  AND ($2 = '' OR LOWER(u.full_name) LIKE $2 OR LOWER(u.email) LIKE $2 OR LOWER(u.organization_name) LIKE $2)
		ORDER BY
		  CASE WHEN rr.status = 'pending' THEN 0 ELSE 1 END ASC,
		  rr.created_at DESC,
		  rr.id DESC
		LIMIT $3 OFFSET $4
	`
	offset := (page - 1) * pageSize
	rows, err := s.pool.Query(ctx, listQ, statusNorm, searchLike, pageSize, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list registration requests: %w", err)
	}
	defer rows.Close()

	var items []RequestRow
	for rows.Next() {
		var r RequestRow
		if err := rows.Scan(
			&r.ID, &r.UserID, &r.Email, &r.FullName, &r.OrganizationName, &r.Phone,
			&r.IsReapplication, &r.PreviousFullName, &r.PreviousOrganizationName, &r.PreviousPhone, &r.UserStatus,
			&r.Status, &r.ApplicantNotes, &r.ReviewerName, &r.ReviewedAt, &r.ReviewNotes, &r.CreatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("scan registration request: %w", err)
		}
		items = append(items, r)
	}
	return items, total, rows.Err()
}

// Approve atomically marks a pending request approved, activates the user, and assigns the learner role.
func (s *Service) Approve(ctx context.Context, requestID, reviewerID int64, notes, ip string) error {
	cleanNotes := strings.TrimSpace(notes)
	if err := validate.MaxLen("catatan peninjauan", cleanNotes, 2000); err != nil {
		return fmt.Errorf("%w: %s", ErrValidation, err.Error())
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var userID int64
		if err := tx.QueryRow(ctx, `SELECT user_id FROM registration_requests WHERE id = $1`, requestID).Scan(&userID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrRequestNotFound
			}
			return fmt.Errorf("lookup registration request user: %w", err)
		}

		// Follow canonical lock hierarchy (users -> registration_requests) to prevent deadlocks.
		var userCategory, userStatus string
		if err := tx.QueryRow(ctx, `SELECT category, status FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&userCategory, &userStatus); err != nil {
			return fmt.Errorf("lock applicant user: %w", err)
		}
		// Re-check at approval time: the account may have been activated,
		// suspended, or recategorized since the request was submitted.
		// Approving must never silently overwrite/reactivate such an account.
		if userCategory != "external" || userStatus != "inactive" {
			return fmt.Errorf("%w: status/kategori akun berubah sejak permohonan diajukan (kategori %s, status %s); periksa akun sebelum menyetujui", ErrRequestAlreadyProcessed, userCategory, userStatus)
		}

		var (
			reqStatus           string
			isReapplication     bool
			pendingFullName     string
			pendingOrgName      string
			pendingPhone        string
			pendingPasswordHash string
		)
		const lockReqQ = `
			SELECT status, is_reapplication, pending_full_name, pending_organization_name, pending_phone, pending_password_hash
			FROM registration_requests WHERE id = $1 FOR UPDATE`
		err := tx.QueryRow(ctx, lockReqQ, requestID).Scan(&reqStatus, &isReapplication,
			&pendingFullName, &pendingOrgName, &pendingPhone, &pendingPasswordHash)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRequestNotFound
		}
		if err != nil {
			return fmt.Errorf("lock registration request: %w", err)
		}
		if reqStatus != "pending" {
			return ErrRequestAlreadyProcessed
		}

		const updReqQ = `
			UPDATE registration_requests
			SET status = 'approved', reviewed_by = $1, reviewed_at = NOW(), review_notes = $2,
			    pending_password_hash = '', updated_at = NOW()
			WHERE id = $3
		`
		if _, err := tx.Exec(ctx, updReqQ, reviewerID, cleanNotes, requestID); err != nil {
			return fmt.Errorf("approve registration request: %w", err)
		}

		if isReapplication {
			// Only now, after explicit administrator approval, may the staged
			// profile and password replace the existing account values.
			const applyPendingQ = `
				UPDATE users
				SET password_hash = $1,
				    full_name = $2,
				    organization_name = $3,
				    phone = $4,
				    must_change_password = FALSE,
				    status = 'active',
				    updated_at = NOW()
				WHERE id = $5
			`
			if _, err := tx.Exec(ctx, applyPendingQ, pendingPasswordHash, pendingFullName, pendingOrgName, pendingPhone, userID); err != nil {
				return fmt.Errorf("apply approved reapplication: %w", err)
			}
		} else if _, err := tx.Exec(ctx, `UPDATE users SET status = 'active', updated_at = NOW() WHERE id = $1`, userID); err != nil {
			return fmt.Errorf("activate approved user: %w", err)
		}

		const assignLearnerQ = `
			INSERT INTO user_roles (user_id, role_id, assigned_by)
			SELECT $1, id, $2
			FROM roles
			WHERE code = $3
			ON CONFLICT (user_id, role_id) DO NOTHING
		`
		tag, err := tx.Exec(ctx, assignLearnerQ, userID, reviewerID, web.RoleLearner)
		if err != nil {
			return fmt.Errorf("assign learner role: %w", err)
		}
		if tag.RowsAffected() == 0 {
			var hasLearner bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id WHERE ur.user_id = $1 AND r.code = $2)`, userID, web.RoleLearner).Scan(&hasLearner); err != nil || !hasLearner {
				return errors.New("learner role missing")
			}
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &reviewerID,
			Action:      "registration.approved",
			EntityType:  "registration_request",
			EntityID:    &requestID,
			Metadata:    map[string]any{"user_id": userID, "is_reapplication": isReapplication},
			IPAddress:   ip,
		})
	})
}

// Reject atomically marks a pending request rejected while keeping the user account inactive.
func (s *Service) Reject(ctx context.Context, requestID, reviewerID int64, notes, ip string) error {
	cleanNotes := strings.TrimSpace(notes)
	if cleanNotes == "" {
		return ErrReviewNotesRequired
	}
	if err := validate.MaxLen("catatan peninjauan", cleanNotes, 2000); err != nil {
		return fmt.Errorf("%w: %s", ErrValidation, err.Error())
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var userID int64
		if err := tx.QueryRow(ctx, `SELECT user_id FROM registration_requests WHERE id = $1`, requestID).Scan(&userID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrRequestNotFound
			}
			return fmt.Errorf("lookup registration request user: %w", err)
		}
		// Same lock hierarchy as Approve (users -> registration_requests).
		var userCategory, userStatus string
		if err := tx.QueryRow(ctx, `SELECT category, status FROM users WHERE id = $1 FOR UPDATE`, userID).Scan(&userCategory, &userStatus); err != nil {
			return fmt.Errorf("lock applicant user: %w", err)
		}
		if userCategory != "external" || userStatus != "inactive" {
			return fmt.Errorf("%w: status/kategori akun berubah sejak permohonan diajukan (kategori %s, status %s); periksa akun sebelum menolak", ErrRequestAlreadyProcessed, userCategory, userStatus)
		}
		var reqStatus string
		const lockReqQ = `SELECT status FROM registration_requests WHERE id = $1 FOR UPDATE`
		err := tx.QueryRow(ctx, lockReqQ, requestID).Scan(&reqStatus)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRequestNotFound
		}
		if err != nil {
			return fmt.Errorf("lock registration request: %w", err)
		}
		if reqStatus != "pending" {
			return ErrRequestAlreadyProcessed
		}

		const updReqQ = `
			UPDATE registration_requests
			SET status = 'rejected', reviewed_by = $1, reviewed_at = NOW(), review_notes = $2,
			    pending_password_hash = '', updated_at = NOW()
			WHERE id = $3
		`
		if _, err := tx.Exec(ctx, updReqQ, reviewerID, cleanNotes, requestID); err != nil {
			return fmt.Errorf("reject registration request: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &reviewerID,
			Action:      "registration.rejected",
			EntityType:  "registration_request",
			EntityID:    &requestID,
			Metadata:    map[string]any{"user_id": userID},
			IPAddress:   ip,
		})
	})
}

// AuditListView records an admin viewing the registration queue (PII list).
// Callers must fail closed when this returns an error.
func (s *Service) AuditListView(ctx context.Context, actorID int64, statusFilter, ip string) error {
	return audit.Write(ctx, s.pool, audit.Entry{
		ActorUserID: &actorID,
		Action:      "registration.list_viewed",
		EntityType:  "registration_request",
		Metadata:    map[string]any{"status_filter": statusFilter},
		IPAddress:   ip,
	})
}
