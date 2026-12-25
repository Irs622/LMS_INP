package user

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/role"
	"inpartner-lms/internal/storage"
	"inpartner-lms/internal/validate"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrUserNotFound        = errors.New("pengguna tidak ditemukan")
	ErrEmailTaken          = errors.New("email sudah digunakan oleh pengguna lain")
	ErrForbiddenEscalation = errors.New("hanya Super Admin yang dapat mengelola akun atau role Super Admin")
	ErrCannotSuspendSelf   = errors.New("tidak dapat menonaktifkan atau menangguhkan akun Anda sendiri")
	ErrLastSuperAdmin      = errors.New("tidak dapat menonaktifkan Super Admin terakhir yang aktif")
	ErrValidation          = errors.New("data pengguna tidak valid")
)

// UserItem represents a user record along with assigned role codes.
type UserItem struct {
	ID                 int64
	Email              string
	FullName           string
	Category           string
	Status             string
	OrganizationName   string
	Phone              string
	AvatarStorageKey   string
	MustChangePassword bool
	MFAEnabled         bool
	Roles              []string
	CreatedAt          time.Time
}

// ListFilter specifies filtering and pagination parameters for user listings.
type ListFilter struct {
	Search   string
	Category string
	Status   string
	Page     int
	PageSize int
}

// CreateInternalInput holds input for creating an internal account.
type CreateInternalInput struct {
	Email            string
	FullName         string
	Phone            string
	OrganizationName string
	TempPassword     string
	Roles            []string
	// ActorPassword re-authenticates the acting admin when the new
	// account receives an admin role (super/learning admin).
	ActorPassword string
}

// UpdateInput holds admin-editable profile and role fields.
type UpdateInput struct {
	FullName         string
	Phone            string
	OrganizationName string
	Roles            []string
	// ActorPassword re-authenticates the acting admin when admin roles
	// are granted or revoked by this update.
	ActorPassword string
}

// Service manages internal user creation, admin user updates, status/session control, and profile edits.
type Service struct {
	pool    *pgxpool.Pool
	roleSvc *role.Service
	store   *storage.LocalStore
}

// NewService constructs a user Service.
func NewService(pool *pgxpool.Pool, roleSvc *role.Service) *Service {
	return &Service{
		pool:    pool,
		roleSvc: roleSvc,
	}
}

// List returns filtered, paginated users with their roles loaded in a single batch query.
func (s *Service) List(ctx context.Context, f ListFilter) ([]UserItem, int, error) {
	f.Page = web.ClampPage(f.Page)
	if f.PageSize <= 0 || f.PageSize > 100 {
		f.PageSize = 20
	}

	cat := strings.TrimSpace(f.Category)
	if cat != "internal" && cat != "external" {
		cat = "all"
	}
	status := strings.TrimSpace(f.Status)
	if status != "active" && status != "inactive" && status != "suspended" {
		status = "all"
	}

	searchLike := validate.LikePattern(f.Search)

	const countQ = `
		SELECT COUNT(*)::int
		FROM users
		WHERE ($1 = 'all' OR category = $1)
		  AND ($2 = 'all' OR status = $2)
		  AND ($3 = '' OR LOWER(full_name) LIKE $3 OR LOWER(email) LIKE $3 OR LOWER(organization_name) LIKE $3)
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, cat, status, searchLike).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count users: %w", err)
	}

	const listQ = `
		SELECT id, email, full_name, category, status, organization_name, phone, must_change_password, created_at
		FROM users
		WHERE ($1 = 'all' OR category = $1)
		  AND ($2 = 'all' OR status = $2)
		  AND ($3 = '' OR LOWER(full_name) LIKE $3 OR LOWER(email) LIKE $3 OR LOWER(organization_name) LIKE $3)
		ORDER BY created_at DESC, id DESC
		LIMIT $4 OFFSET $5
	`
	offset := (f.Page - 1) * f.PageSize
	rows, err := s.pool.Query(ctx, listQ, cat, status, searchLike, f.PageSize, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()

	var items []UserItem
	userIDs := make([]int64, 0)
	for rows.Next() {
		var u UserItem
		if err := rows.Scan(
			&u.ID, &u.Email, &u.FullName, &u.Category, &u.Status,
			&u.OrganizationName, &u.Phone, &u.MustChangePassword, &u.CreatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("scan user: %w", err)
		}
		items = append(items, u)
		userIDs = append(userIDs, u.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	if len(userIDs) > 0 {
		rolesMap, err := s.loadRolesByUserIDs(ctx, userIDs)
		if err != nil {
			return nil, 0, err
		}
		for i := range items {
			items[i].Roles = rolesMap[items[i].ID]
		}
	}

	return items, total, nil
}

// GetByID fetches a single user and their assigned role codes.
func (s *Service) GetByID(ctx context.Context, id int64) (UserItem, error) {
	const q = `
		SELECT u.id, u.email, u.full_name, u.category, u.status, u.organization_name, u.phone,
		       COALESCE(u.avatar_storage_key, ''), u.must_change_password,
		       COALESCE((SELECT m.enabled FROM user_mfa m WHERE m.user_id = u.id), FALSE),
		       u.created_at
		FROM users u
		WHERE u.id = $1
	`
	var u UserItem
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&u.ID, &u.Email, &u.FullName, &u.Category, &u.Status,
		&u.OrganizationName, &u.Phone, &u.AvatarStorageKey, &u.MustChangePassword, &u.MFAEnabled, &u.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserItem{}, ErrUserNotFound
	}
	if err != nil {
		return UserItem{}, fmt.Errorf("get user by id: %w", err)
	}

	rolesMap, err := s.loadRolesByUserIDs(ctx, []int64{u.ID})
	if err != nil {
		return UserItem{}, err
	}
	u.Roles = rolesMap[u.ID]
	return u, nil
}

// checkProfileLengths caps profile field lengths shared by create/update.
func checkProfileLengths(fullName, phone, orgName string) error {
	for _, chk := range []error{
		validate.MaxLen("nama lengkap", fullName, 150),
		validate.MaxLen("nomor telepon", phone, 32),
		validate.MaxLen("nama instansi", orgName, 200),
	} {
		if chk != nil {
			return fmt.Errorf("%w: %s", ErrValidation, chk.Error())
		}
	}
	return nil
}

// CreateInternal creates an active internal user with must_change_password=true and explicit roles.
func (s *Service) CreateInternal(ctx context.Context, actorID int64, actorIsSuperAdmin bool, in CreateInternalInput, ip string) (int64, error) {
	fullName := strings.TrimSpace(in.FullName)
	phone := strings.TrimSpace(in.Phone)
	orgName := strings.TrimSpace(in.OrganizationName)
	if orgName == "" {
		orgName = "PT Inpartner Optima Integra"
	}

	if fullName == "" {
		return 0, fmt.Errorf("%w: nama lengkap wajib diisi", ErrValidation)
	}
	email, err := validate.Email(in.Email)
	if err != nil {
		return 0, fmt.Errorf("%w: format email tidak valid", ErrValidation)
	}
	if err := checkProfileLengths(fullName, phone, orgName); err != nil {
		return 0, err
	}
	if err := validate.MaxLen("kata sandi sementara", in.TempPassword, 128); err != nil {
		return 0, fmt.Errorf("%w: kata sandi sementara maksimal 128 karakter", ErrValidation)
	}
	if len(in.TempPassword) < 8 {
		return 0, fmt.Errorf("%w: kata sandi sementara minimal 8 karakter", ErrValidation)
	}
	if len(in.Roles) == 0 {
		return 0, fmt.Errorf("%w: minimal satu role wajib dipilih", ErrValidation)
	}
	if slices.Contains(in.Roles, web.RoleSuperAdmin) && !actorIsSuperAdmin {
		return 0, ErrForbiddenEscalation
	}
	// Creating a privileged account (admin or instructor) requires re-authentication:
	// a hijacked admin session alone must not mint new admins or persistent instructors.
	if hasAdminRole(in.Roles) || slices.Contains(in.Roles, web.RoleInstructor) {
		if err := auth.VerifyActorPassword(ctx, s.pool, actorID, in.ActorPassword, ip); err != nil {
			return 0, fmt.Errorf("%w: %s", ErrValidation, auth.ReauthFailureMessage(err, "kata sandi Anda tidak sesuai; akun admin/instruktur tidak dibuat"))
		}
	}

	passwordHash, err := auth.HashPassword(ctx, in.TempPassword)
	if err != nil {
		return 0, fmt.Errorf("hash temp password: %w", err)
	}

	var newUserID int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		// Actor rights are derived from the DB; the bool parameter only
		// ever restricts, it never grants.
		actorSuper, err := ensureActorAdminTx(ctx, tx, actorID)
		if err != nil {
			return err
		}
		actorIsSuperAdmin = actorIsSuperAdmin && actorSuper
		const insertQ = `
			INSERT INTO users (email, password_hash, full_name, category, status, organization_name, phone, must_change_password, created_by)
			VALUES ($1, $2, $3, 'internal', 'active', $4, $5, TRUE, $6)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, insertQ, email, passwordHash, fullName, orgName, phone, actorID).Scan(&newUserID); err != nil {
			if database.IsUniqueViolation(err) {
				return ErrEmailTaken
			}
			return fmt.Errorf("insert internal user: %w", err)
		}

		if err := s.roleSvc.AssignRolesTx(ctx, tx, actorID, actorIsSuperAdmin, newUserID, in.Roles, ip); err != nil {
			return err
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "user.internal_created",
			EntityType:  "user",
			EntityID:    &newUserID,
			Metadata:    map[string]any{"roles": in.Roles},
			IPAddress:   ip,
		})
	})
	if err != nil {
		return 0, err
	}
	return newUserID, nil
}

// UpdateByAdmin updates user details and role assignments while guarding super_admin escalation.
func (s *Service) UpdateByAdmin(ctx context.Context, actorID int64, actorIsSuperAdmin bool, targetID int64, in UpdateInput, ip string) error {
	fullName := strings.TrimSpace(in.FullName)
	phone := strings.TrimSpace(in.Phone)
	orgName := strings.TrimSpace(in.OrganizationName)

	if fullName == "" {
		return fmt.Errorf("%w: nama lengkap wajib diisi", ErrValidation)
	}
	if len(in.Roles) == 0 {
		return fmt.Errorf("%w: minimal satu role wajib dipilih", ErrValidation)
	}
	if err := checkProfileLengths(fullName, phone, orgName); err != nil {
		return err
	}

	// Granting or revoking privileged roles (admin or instructor) requires re-authentication.
	current, err := s.GetByID(ctx, targetID)
	if err != nil {
		return err
	}
	if hasAdminRole(in.Roles) != hasAdminRole(current.Roles) ||
		slices.Contains(in.Roles, web.RoleSuperAdmin) != slices.Contains(current.Roles, web.RoleSuperAdmin) ||
		slices.Contains(in.Roles, web.RoleInstructor) != slices.Contains(current.Roles, web.RoleInstructor) {
		if err := auth.VerifyActorPassword(ctx, s.pool, actorID, in.ActorPassword, ip); err != nil {
			return fmt.Errorf("%w: %s", ErrValidation, auth.ReauthFailureMessage(err, "kata sandi Anda tidak sesuai; perubahan role admin/instruktur tidak dilakukan"))
		}
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		actorSuper, err := ensureActorAdminTx(ctx, tx, actorID)
		if err != nil {
			return err
		}
		actorIsSuperAdmin = actorIsSuperAdmin && actorSuper
		// Take the super-admin guard before any user row lock: role changes
		// here can remove a super admin, and acquiring the guard after the
		// row lock deadlocks against a concurrent admin transaction (audit
		// foreign keys take key-share locks on the actor's user row).
		if err := role.LockSuperAdminGuardTx(ctx, tx); err != nil {
			return err
		}
		var exists int64
		err = tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, targetID).Scan(&exists)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		if err != nil {
			return fmt.Errorf("lock user for update: %w", err)
		}

		const updQ = `
			UPDATE users
			SET full_name = $1, phone = $2, organization_name = $3, updated_at = NOW()
			WHERE id = $4
		`
		if _, err := tx.Exec(ctx, updQ, fullName, phone, orgName, targetID); err != nil {
			return fmt.Errorf("update user fields: %w", err)
		}

		if err := s.roleSvc.AssignRolesTx(ctx, tx, actorID, actorIsSuperAdmin, targetID, in.Roles, ip); err != nil {
			if errors.Is(err, role.ErrSuperAdminRequired) {
				return ErrForbiddenEscalation
			}
			return err
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "user.updated",
			EntityType:  "user",
			EntityID:    &targetID,
			Metadata:    map[string]any{"roles": in.Roles},
			IPAddress:   ip,
		})
	})
}

// UpdateStatus changes a user's account status and revokes all active sessions when not active.
func (s *Service) UpdateStatus(ctx context.Context, actorID int64, actorIsSuperAdmin bool, targetID int64, newStatus, ip string) error {
	if newStatus != "active" && newStatus != "inactive" && newStatus != "suspended" {
		return fmt.Errorf("%w: status akun tidak valid", ErrValidation)
	}
	if targetID == actorID && newStatus != "active" {
		return ErrCannotSuspendSelf
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		actorSuper, err := ensureActorAdminTx(ctx, tx, actorID)
		if err != nil {
			return err
		}
		actorIsSuperAdmin = actorIsSuperAdmin && actorSuper
		if newStatus != "active" {
			// Guard first, before the user row lock, for the same
			// deadlock-avoidance reason as UpdateByAdmin.
			if err := role.LockSuperAdminGuardTx(ctx, tx); err != nil {
				return err
			}
		}
		var oldStatus string
		err = tx.QueryRow(ctx, `SELECT status FROM users WHERE id = $1 FOR UPDATE`, targetID).Scan(&oldStatus)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		if err != nil {
			return fmt.Errorf("lock user for status change: %w", err)
		}

		isTargetSuperAdmin, err := userHasRoleTx(ctx, tx, targetID, web.RoleSuperAdmin)
		if err != nil {
			return err
		}
		if isTargetSuperAdmin && !actorIsSuperAdmin {
			return ErrForbiddenEscalation
		}

		if isTargetSuperAdmin && oldStatus == "active" && newStatus != "active" {
			// Guard lock is already held from before the user row lock above.
			var otherActive int
			const cntQ = `
				SELECT COUNT(*)::int
				FROM user_roles ur
				JOIN users u ON u.id = ur.user_id
				JOIN roles r ON r.id = ur.role_id
				WHERE r.code = $1 AND u.status = 'active' AND u.id <> $2
			`
			if err := tx.QueryRow(ctx, cntQ, web.RoleSuperAdmin, targetID).Scan(&otherActive); err != nil {
				return fmt.Errorf("check remaining active super admins: %w", err)
			}
			if otherActive == 0 {
				return ErrLastSuperAdmin
			}
		}

		if _, err := tx.Exec(ctx, `UPDATE users SET status = $1, updated_at = NOW() WHERE id = $2`, newStatus, targetID); err != nil {
			return fmt.Errorf("update user status: %w", err)
		}

		if newStatus != "active" {
			if _, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at = NOW() WHERE user_id = $1 AND revoked_at IS NULL`, targetID); err != nil {
				return fmt.Errorf("revoke target sessions: %w", err)
			}
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "user.status_changed",
			EntityType:  "user",
			EntityID:    &targetID,
			Metadata:    map[string]any{"old_status": oldStatus, "new_status": newStatus},
			IPAddress:   ip,
		})
	})
}

// ResetPasswordByAdmin sets a temporary password, forces change on next login, and revokes active sessions.
func (s *Service) ResetPasswordByAdmin(ctx context.Context, actorID int64, actorIsSuperAdmin bool, targetID int64, tempPassword, ip, actorPassword string) error {
	if err := validate.MaxLen("kata sandi sementara", tempPassword, 128); err != nil {
		return fmt.Errorf("%w: kata sandi sementara maksimal 128 karakter", ErrValidation)
	}
	if len(tempPassword) < 8 {
		return fmt.Errorf("%w: kata sandi sementara minimal 8 karakter", ErrValidation)
	}
	// Re-authentication is mandatory at the service boundary: a hijacked
	// admin session alone must not reset other accounts' passwords.
	if err := auth.VerifyActorPassword(ctx, s.pool, actorID, actorPassword, ip); err != nil {
		return fmt.Errorf("%w: %s", ErrValidation, auth.ReauthFailureMessage(err, "kata sandi Anda tidak sesuai; reset tidak dilakukan"))
	}

	target, err := s.GetByID(ctx, targetID)
	if err != nil {
		return err
	}
	if slices.Contains(target.Roles, web.RoleSuperAdmin) && !actorIsSuperAdmin {
		return ErrForbiddenEscalation
	}

	passwordHash, err := auth.HashPassword(ctx, tempPassword)
	if err != nil {
		return fmt.Errorf("hash reset password: %w", err)
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		actorSuper, err := ensureActorAdminTx(ctx, tx, actorID)
		if err != nil {
			return err
		}
		actorIsSuperAdmin = actorIsSuperAdmin && actorSuper
		var lockID int64
		err = tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, targetID).Scan(&lockID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		if err != nil {
			return fmt.Errorf("lock user for password reset: %w", err)
		}

		isTargetSuperAdmin, err := userHasRoleTx(ctx, tx, targetID, web.RoleSuperAdmin)
		if err != nil {
			return err
		}
		if isTargetSuperAdmin && !actorIsSuperAdmin {
			return ErrForbiddenEscalation
		}

		const updQ = `
			UPDATE users
			SET password_hash = $1, must_change_password = TRUE, updated_at = NOW()
			WHERE id = $2
		`
		if _, err := tx.Exec(ctx, updQ, passwordHash, targetID); err != nil {
			return fmt.Errorf("reset user password: %w", err)
		}
		// A login still waiting for its MFA code was started with the old password.
		if _, err := tx.Exec(ctx, `DELETE FROM mfa_challenges WHERE user_id = $1`, targetID); err != nil {
			return fmt.Errorf("delete mfa challenges: %w", err)
		}

		if _, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at = NOW() WHERE user_id = $1 AND revoked_at IS NULL`, targetID); err != nil {
			return fmt.Errorf("revoke user sessions: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "user.password_reset_by_admin",
			EntityType:  "user",
			EntityID:    &targetID,
			IPAddress:   ip,
		})
	})
}

// ResetMFAByAdmin removes a user's TOTP enrollment, recovery codes and pending
// login challenges and revokes their sessions, for someone who lost both the
// authenticator and the recovery codes. The password is left unchanged. Admins
// cannot use it on themselves: /profile/mfa also asks for the second factor,
// which a hijacked admin session must not be able to skip.
func (s *Service) ResetMFAByAdmin(ctx context.Context, actorID int64, actorIsSuperAdmin bool, targetID int64, ip, actorPassword string) error {
	if actorID == targetID {
		return fmt.Errorf("%w: MFA akun sendiri hanya dapat dinonaktifkan melalui halaman profil", ErrValidation)
	}
	if err := auth.VerifyActorPassword(ctx, s.pool, actorID, actorPassword, ip); err != nil {
		return fmt.Errorf("%w: %s", ErrValidation, auth.ReauthFailureMessage(err, "kata sandi Anda tidak sesuai; MFA tidak direset"))
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		actorSuper, err := ensureActorAdminTx(ctx, tx, actorID)
		if err != nil {
			return err
		}
		var lockID int64
		err = tx.QueryRow(ctx, `SELECT id FROM users WHERE id = $1 FOR UPDATE`, targetID).Scan(&lockID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		if err != nil {
			return fmt.Errorf("lock user for mfa reset: %w", err)
		}
		isTargetSuperAdmin, err := userHasRoleTx(ctx, tx, targetID, web.RoleSuperAdmin)
		if err != nil {
			return err
		}
		if isTargetSuperAdmin && !(actorIsSuperAdmin && actorSuper) {
			return ErrForbiddenEscalation
		}

		tag, err := tx.Exec(ctx, `DELETE FROM user_mfa WHERE user_id = $1 AND enabled`, targetID)
		if err != nil {
			return fmt.Errorf("delete user mfa: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: MFA pengguna ini tidak aktif", ErrValidation)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM user_mfa_recovery_codes WHERE user_id = $1`, targetID); err != nil {
			return fmt.Errorf("delete mfa recovery codes: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM mfa_challenges WHERE user_id = $1`, targetID); err != nil {
			return fmt.Errorf("delete mfa challenges: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at = NOW() WHERE user_id = $1 AND revoked_at IS NULL`, targetID); err != nil {
			return fmt.Errorf("revoke user sessions: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "user.mfa_reset_by_admin",
			EntityType:  "user",
			EntityID:    &targetID,
			IPAddress:   ip,
		})
	})
}

// UpdateOwnProfile updates the authenticated user's own full name, phone, and organization name.
func (s *Service) UpdateOwnProfile(ctx context.Context, userID int64, fullName, phone, orgName, ip string) error {
	cleanName := strings.TrimSpace(fullName)
	cleanPhone := strings.TrimSpace(phone)
	cleanOrg := strings.TrimSpace(orgName)
	if cleanName == "" {
		return fmt.Errorf("%w: nama lengkap wajib diisi", ErrValidation)
	}
	if err := checkProfileLengths(cleanName, cleanPhone, cleanOrg); err != nil {
		return err
	}

	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE users SET full_name = $1, phone = $2, organization_name = $3, updated_at = NOW() WHERE id = $4`,
			cleanName, cleanPhone, cleanOrg, userID)
		if err != nil {
			return fmt.Errorf("update profile: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrUserNotFound
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "user.profile_updated",
			EntityType:  "user",
			EntityID:    &userID,
			IPAddress:   ip,
		})
	})
}

func (s *Service) loadRolesByUserIDs(ctx context.Context, userIDs []int64) (map[int64][]string, error) {
	const q = `
		SELECT ur.user_id, r.code
		FROM user_roles ur
		JOIN roles r ON r.id = ur.role_id
		WHERE ur.user_id = ANY($1)
		ORDER BY r.id ASC
	`
	rows, err := s.pool.Query(ctx, q, userIDs)
	if err != nil {
		return nil, fmt.Errorf("batch load user roles: %w", err)
	}
	defer rows.Close()

	res := make(map[int64][]string, len(userIDs))
	for rows.Next() {
		var uid int64
		var code string
		if err := rows.Scan(&uid, &code); err != nil {
			return nil, fmt.Errorf("scan user role batch: %w", err)
		}
		res[uid] = append(res[uid], code)
	}
	return res, rows.Err()
}

func hasAdminRole(codes []string) bool {
	return slices.Contains(codes, web.RoleSuperAdmin) || slices.Contains(codes, web.RoleLearningAdmin)
}

// ensureActorAdminTx verifies from the database (never a caller bool) that
// the actor is an active admin, returning whether they are a super admin.
func ensureActorAdminTx(ctx context.Context, tx pgx.Tx, actorID int64) (bool, error) {
	var isAdmin, isSuper bool
	err := tx.QueryRow(ctx, `
		SELECT
		  EXISTS (SELECT 1 FROM users u JOIN user_roles ur ON ur.user_id = u.id
		          JOIN roles r ON r.id = ur.role_id
		          WHERE u.id = $1 AND u.status = 'active'
		            AND r.code IN ('super_admin', 'learning_admin')),
		  EXISTS (SELECT 1 FROM users u JOIN user_roles ur ON ur.user_id = u.id
		          JOIN roles r ON r.id = ur.role_id
		          WHERE u.id = $1 AND u.status = 'active' AND r.code = 'super_admin')
	`, actorID).Scan(&isAdmin, &isSuper)
	if err != nil {
		return false, fmt.Errorf("recheck actor admin rights: %w", err)
	}
	if !isAdmin {
		return false, ErrForbiddenEscalation
	}
	return isSuper, nil
}

func userHasRoleTx(ctx context.Context, tx pgx.Tx, userID int64, roleCode string) (bool, error) {
	const q = `
		SELECT EXISTS (
			SELECT 1
			FROM user_roles ur
			JOIN roles r ON r.id = ur.role_id
			WHERE ur.user_id = $1 AND r.code = $2
		)
	`
	var exists bool
	if err := tx.QueryRow(ctx, q, userID, roleCode).Scan(&exists); err != nil {
		return false, fmt.Errorf("check user role: %w", err)
	}
	return exists, nil
}
