package role

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrInvalidRole        = errors.New("role tidak valid")
	ErrEmptyRoles         = errors.New("minimal satu role harus dipilih")
	ErrSuperAdminRequired = errors.New("hanya Super Admin yang dapat mengelola role Super Admin")
	ErrLastSuperAdmin     = errors.New("tidak dapat mencabut role Super Admin terakhir yang aktif")
)

var validRoleCodes = map[string]struct{}{
	web.RoleSuperAdmin:    {},
	web.RoleLearningAdmin: {},
	web.RoleInstructor:    {},
	web.RoleLearner:       {},
}

// Role represents a fixed RBAC role definition with optional active user count.
type Role struct {
	ID          int64
	Code        string
	Name        string
	Description string
	UserCount   int
}

// Service manages RBAC roles and user role assignments.
type Service struct {
	pool *pgxpool.Pool
}

// NewService constructs a role Service.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// ListAll returns all defined RBAC roles ordered by ID.
func (s *Service) ListAll(ctx context.Context) ([]Role, error) {
	const q = `SELECT id, code, name, description FROM roles ORDER BY id ASC`
	rows, err := s.pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list roles: %w", err)
	}
	defer rows.Close()

	var roles []Role
	for rows.Next() {
		var r Role
		if err := rows.Scan(&r.ID, &r.Code, &r.Name, &r.Description); err != nil {
			return nil, fmt.Errorf("scan role: %w", err)
		}
		roles = append(roles, r)
	}
	return roles, rows.Err()
}

// ListWithCounts returns all roles along with assigned user counts.
func (s *Service) ListWithCounts(ctx context.Context) ([]Role, error) {
	const q = `
		SELECT r.id, r.code, r.name, r.description, COUNT(ur.user_id)::int AS user_count
		FROM roles r
		LEFT JOIN user_roles ur ON ur.role_id = r.id
		GROUP BY r.id, r.code, r.name, r.description
		ORDER BY r.id ASC
	`
	rows, err := s.pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list roles with counts: %w", err)
	}
	defer rows.Close()

	var roles []Role
	for rows.Next() {
		var r Role
		if err := rows.Scan(&r.ID, &r.Code, &r.Name, &r.Description, &r.UserCount); err != nil {
			return nil, fmt.Errorf("scan role with count: %w", err)
		}
		roles = append(roles, r)
	}
	return roles, rows.Err()
}

// superAdminGuardLockKey namespaces the advisory lock that serializes every
// transaction able to reduce the number of active super admins. The key is
// arbitrary but must stay stable and unique to this guard.
const superAdminGuardLockKey int64 = 0x494E504152544E52 // "INPARTNR"

// LockSuperAdminGuardTx takes the transaction-scoped advisory lock that
// serializes super-admin removal paths (role revocation in AssignRolesTx and
// account deactivation in user.UpdateStatus). Callers must hold it before
// counting remaining active super admins; without it, two concurrent
// transactions can each observe the other super admin as remaining and both
// commit, leaving zero active super admins. The lock is released
// automatically at transaction end.
func LockSuperAdminGuardTx(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, superAdminGuardLockKey); err != nil {
		return fmt.Errorf("lock super admin guard: %w", err)
	}
	return nil
}

// AssignRolesTx atomically replaces targetUserID's roles inside tx while enforcing RBAC invariants.
func (s *Service) AssignRolesTx(
	ctx context.Context,
	tx pgx.Tx,
	actorID int64,
	actorIsSuperAdmin bool,
	targetUserID int64,
	roleCodes []string,
	ip string,
) error {
	cleanCodes, err := normalizeAndValidateCodes(roleCodes)
	if err != nil {
		return err
	}

	currentCodes, err := loadUserRolesTx(ctx, tx, targetUserID)
	if err != nil {
		return err
	}

	hadSuperAdmin := slices.Contains(currentCodes, web.RoleSuperAdmin)
	willHaveSuperAdmin := slices.Contains(cleanCodes, web.RoleSuperAdmin)

	// The caller-supplied bool is never trusted as proof: a false value
	// restricts (early reject), a true value is verified against the
	// actor's actual active roles inside this transaction.
	if (hadSuperAdmin || willHaveSuperAdmin) && !actorIsSuperAdmin {
		return ErrSuperAdminRequired
	}
	if hadSuperAdmin || willHaveSuperAdmin {
		actorCodes, err := loadUserRolesTx(ctx, tx, actorID)
		if err != nil {
			return err
		}
		var actorActive bool
		if err := tx.QueryRow(ctx, `SELECT status = 'active' FROM users WHERE id = $1`, actorID).Scan(&actorActive); err != nil {
			return ErrSuperAdminRequired
		}
		if !actorActive || !slices.Contains(actorCodes, web.RoleSuperAdmin) {
			return ErrSuperAdminRequired
		}
	}

	if hadSuperAdmin && !willHaveSuperAdmin {
		if err := LockSuperAdminGuardTx(ctx, tx); err != nil {
			return err
		}
		var otherActiveSuperAdmins int
		const countQ = `
			SELECT COUNT(*)::int
			FROM user_roles ur
			JOIN users u ON u.id = ur.user_id
			JOIN roles r ON r.id = ur.role_id
			WHERE r.code = $1 AND u.status = 'active' AND u.id <> $2
		`
		if err := tx.QueryRow(ctx, countQ, web.RoleSuperAdmin, targetUserID).Scan(&otherActiveSuperAdmins); err != nil {
			return fmt.Errorf("check remaining super admins: %w", err)
		}
		if otherActiveSuperAdmins == 0 {
			return ErrLastSuperAdmin
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM user_roles WHERE user_id = $1`, targetUserID); err != nil {
		return fmt.Errorf("clear existing user_roles: %w", err)
	}

	const insertQ = `
		INSERT INTO user_roles (user_id, role_id, assigned_by)
		SELECT $1, id, $2
		FROM roles
		WHERE code = ANY($3)
	`
	tag, err := tx.Exec(ctx, insertQ, targetUserID, actorID, cleanCodes)
	if err != nil {
		return fmt.Errorf("insert user_roles: %w", err)
	}
	if int(tag.RowsAffected()) != len(cleanCodes) {
		return ErrInvalidRole
	}

	// Revoking the instructor role must not leave stale course
	// assignments behind: an ex-instructor kept internal-only course
	// access and meeting links through course_instructors /
	// training_schedules.instructor_id. Remove both in the same tx.
	removedAssignments := int64(0)
	if slices.Contains(currentCodes, web.RoleInstructor) && !slices.Contains(cleanCodes, web.RoleInstructor) {
		tag, err := tx.Exec(ctx, `DELETE FROM course_instructors WHERE user_id = $1`, targetUserID)
		if err != nil {
			return fmt.Errorf("clear stale course instructor assignments: %w", err)
		}
		removedAssignments = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `UPDATE training_schedules SET instructor_id = NULL, updated_at = NOW() WHERE instructor_id = $1`, targetUserID); err != nil {
			return fmt.Errorf("clear stale schedule instructor: %w", err)
		}
	}

	if err := audit.Write(ctx, tx, audit.Entry{
		ActorUserID: &actorID,
		Action:      "role.assigned",
		EntityType:  "user",
		EntityID:    &targetUserID,
		Metadata: map[string]any{
			"previous_roles":             currentCodes,
			"new_roles":                  cleanCodes,
			"removed_course_assignments": removedAssignments,
		},
		IPAddress: ip,
	}); err != nil {
		return err
	}

	return nil
}

func normalizeAndValidateCodes(codes []string) ([]string, error) {
	seen := make(map[string]struct{}, len(codes))
	clean := make([]string, 0, len(codes))
	for _, c := range codes {
		if _, ok := validRoleCodes[c]; !ok {
			return nil, ErrInvalidRole
		}
		if _, dup := seen[c]; !dup {
			seen[c] = struct{}{}
			clean = append(clean, c)
		}
	}
	if len(clean) == 0 {
		return nil, ErrEmptyRoles
	}
	return clean, nil
}

func loadUserRolesTx(ctx context.Context, tx pgx.Tx, userID int64) ([]string, error) {
	const q = `
		SELECT r.code
		FROM user_roles ur
		JOIN roles r ON r.id = ur.role_id
		WHERE ur.user_id = $1
		ORDER BY r.id ASC
	`
	rows, err := tx.Query(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("load user roles: %w", err)
	}
	defer rows.Close()

	var codes []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, fmt.Errorf("scan user role: %w", err)
		}
		codes = append(codes, code)
	}
	return codes, rows.Err()
}
