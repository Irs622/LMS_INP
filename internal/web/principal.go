package web

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strings"
)

const (
	RoleSuperAdmin    = "super_admin"
	RoleLearningAdmin = "learning_admin"
	RoleInstructor    = "instructor"
	RoleLearner       = "learner"
)

type contextKey string

const (
	principalContextKey   contextKey = "inpartner_principal"
	csrfContextKey        contextKey = "inpartner_csrf_token"
	currentPathContextKey contextKey = "inpartner_current_path"
)

// Principal represents the authenticated, active user attached to a request context.
type Principal struct {
	UserID             int64
	Email              string
	FullName           string
	Category           string
	Status             string
	MustChangePassword bool
	Roles              []string
	SessionID          int64
	CSRFToken          string
}

// HasRole reports whether the principal has the specified role code.
func (p *Principal) HasRole(code string) bool {
	if p == nil {
		return false
	}
	return slices.Contains(p.Roles, code)
}

// HasAnyRole reports whether the principal holds at least one of the specified roles.
func (p *Principal) HasAnyRole(codes ...string) bool {
	if p == nil {
		return false
	}
	for _, code := range codes {
		if slices.Contains(p.Roles, code) {
			return true
		}
	}
	return false
}

// IsAdmin reports whether the principal holds super_admin or learning_admin.
func (p *Principal) IsAdmin() bool {
	return p.HasAnyRole(RoleSuperAdmin, RoleLearningAdmin)
}

// SessionResolver resolves an opaque raw session token into an active Principal.
type SessionResolver interface {
	ResolveSession(ctx context.Context, rawToken string) (*Principal, error)
}

// WithPrincipal stores p in ctx.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, principalContextKey, p)
}

// PrincipalFromContext retrieves the authenticated Principal or nil if anonymous.
func PrincipalFromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalContextKey).(*Principal)
	return p
}

// WithCSRFToken stores the request CSRF synchronizer token in ctx.
func WithCSRFToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, csrfContextKey, token)
}

// CSRFTokenFromContext retrieves the CSRF synchronizer token from ctx.
func CSRFTokenFromContext(ctx context.Context) string {
	tok, _ := ctx.Value(csrfContextKey).(string)
	return tok
}

// WithCurrentPath stores the current request URL path in ctx for active navigation rendering.
func WithCurrentPath(ctx context.Context, path string) context.Context {
	return context.WithValue(ctx, currentPathContextKey, path)
}

// CurrentPathFromContext retrieves the current request URL path from ctx.
func CurrentPathFromContext(ctx context.Context) string {
	p, _ := ctx.Value(currentPathContextKey).(string)
	return p
}

// IsActivePath reports whether currentPath matches target route or is nested under it.
func IsActivePath(currentPath, target string) bool {
	if currentPath == "" || target == "" {
		return false
	}
	if target == "/" {
		return currentPath == "/"
	}
	return currentPath == target || strings.HasPrefix(currentPath, target+"/")
}

// IsAdminRouteActive reports whether currentPath falls under /admin/.
func IsAdminRouteActive(currentPath string) bool {
	return strings.HasPrefix(currentPath, "/admin/")
}

// ClientIP extracts a clean client IP string from r.RemoteAddr (after chi RealIP middleware).
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// IsHTMX reports whether the request originated from HTMX.
func IsHTMX(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("HX-Request"), "true")
}

// Redirect issues an HTMX client redirect when HX-Request is present, or HTTP 303 See Other otherwise.
func Redirect(w http.ResponseWriter, r *http.Request, url string) {
	if IsHTMX(r) {
		w.Header().Set("HX-Redirect", url)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, url, http.StatusSeeOther)
}

// RoleLabel returns the Indonesian display label for a role code.
func RoleLabel(code string) string {
	switch code {
	case RoleSuperAdmin:
		return "Super Admin"
	case RoleLearningAdmin:
		return "Admin Pembelajaran"
	case RoleInstructor:
		return "Instruktur"
	case RoleLearner:
		return "Peserta"
	default:
		return code
	}
}

// CategoryLabel returns the Indonesian display label for a user category.
func CategoryLabel(category string) string {
	switch category {
	case "internal":
		return "Internal"
	case "external":
		return "Eksternal"
	default:
		return category
	}
}

// StatusLabel returns the Indonesian display label for an account status.
func StatusLabel(status string) string {
	switch status {
	case "active":
		return "Aktif"
	case "inactive":
		return "Tidak Aktif"
	case "suspended":
		return "Ditangguhkan"
	default:
		return status
	}
}
