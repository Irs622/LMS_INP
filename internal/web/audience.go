package web

import "fmt"

// Course audience values stored in courses.audience.
const (
	AudienceInternalOnly = "internal_only"
)

// CanAccessAudience reports whether the principal may access a course with
// the given audience. Internal-only courses are limited to internal users
// and administrators; everyone may access unrestricted courses.
func (p *Principal) CanAccessAudience(audience string) bool {
	if audience != AudienceInternalOnly {
		return true
	}
	return p != nil && (p.Category == "internal" || p.IsAdmin())
}

// CanAccessAudienceAs is CanAccessAudience plus the assigned-instructor
// exception used by AudienceAccessSQL: an instructor assigned to an
// internal-only course may access that course regardless of category.
func (p *Principal) CanAccessAudienceAs(audience string, assignedInstructor bool) bool {
	if assignedInstructor {
		return p != nil && p.Status == "active"
	}
	return p.CanAccessAudience(audience)
}

// ViewerCategory returns the catalog visibility category for the principal:
// administrators see internal courses regardless of their own category, so
// catalog and course detail stay consistent for external admins.
func (p *Principal) ViewerCategory() string {
	if p != nil && (p.Category == "internal" || p.IsAdmin()) {
		return "internal"
	}
	return ""
}

// AudienceAccessSQL returns a SQL predicate enforcing course audience for a
// query that joins courses as courseAlias and users as userAlias. Access is
// granted when the course is unrestricted, the user is internal, the user is
// an administrator, or the user is an ACTIVE instructor (role still held)
// assigned to the course — a stale assignment alone grants nothing.
// Aliases must be fixed identifiers from the calling query, never user input.
func AudienceAccessSQL(courseAlias, userAlias string) string {
	return fmt.Sprintf(`(%[1]s.audience <> 'internal_only'
		OR %[2]s.category = 'internal'
		OR EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
			WHERE ur.user_id = %[2]s.id AND r.code IN ('super_admin', 'learning_admin'))
		OR EXISTS (SELECT 1 FROM course_instructors ci
			JOIN user_roles ur2 ON ur2.user_id = ci.user_id
			JOIN roles r2 ON r2.id = ur2.role_id AND r2.code = 'instructor'
			WHERE ci.course_id = %[1]s.id AND ci.user_id = %[2]s.id
			  AND %[2]s.status = 'active'))`, courseAlias, userAlias)
}
