package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"unicode"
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
	sidebarCollapsedKey   contextKey = "inpartner_sidebar_collapsed"
	baseURLContextKey     contextKey = "inpartner_base_url"
)

// Principal represents the authenticated, active user attached to a request context.
type Principal struct {
	UserID             int64
	Email              string
	FullName           string
	Category           string
	Status             string
	AvatarStorageKey   string
	MustChangePassword bool
	Roles              []string
	SessionID          int64
	CSRFToken          string
}

// AvatarVersion returns the short content-hash version token for a user avatar storage key.
func AvatarVersion(storageKey string) string {
	key := strings.TrimSpace(storageKey)
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:6])
}

// AvatarURL builds a versioned avatar URL for a user, or returns empty string when none is set.
func AvatarURL(userID int64, storageKey string) string {
	v := AvatarVersion(storageKey)
	if userID <= 0 || v == "" {
		return ""
	}
	return fmt.Sprintf("/users/%d/avatar?v=%s", userID, v)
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

// IsInstructor reports whether the principal holds the instructor role.
func (p *Principal) IsInstructor() bool { return p.HasRole(RoleInstructor) }

// PrimaryRoleLabel returns the highest-privilege Indonesian display label for the principal.
func (p *Principal) PrimaryRoleLabel() string {
	switch {
	case p.HasRole(RoleSuperAdmin):
		return "Super Admin"
	case p.HasRole(RoleLearningAdmin):
		return "Admin Pembelajaran"
	case p.HasRole(RoleInstructor):
		return "Instruktur"
	default:
		return "Peserta"
	}
}

// FirstName returns the first whitespace-delimited token of the user's full name.
func (p *Principal) FirstName() string {
	if p == nil {
		return "Pengguna"
	}
	words := strings.Fields(strings.TrimSpace(p.FullName))
	if len(words) == 0 {
		return "Pengguna"
	}
	return words[0]
}

// UserInitials returns 1-2 uppercase ASCII initials derived from fullName for avatar badges.
func UserInitials(fullName string) string {
	words := strings.Fields(strings.TrimSpace(fullName))
	if len(words) == 0 {
		return "U"
	}
	var b strings.Builder
	for _, w := range words {
		for _, r := range w {
			if r <= unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
				b.WriteRune(unicode.ToUpper(r))
				break
			}
		}
		if b.Len() == 2 {
			break
		}
	}
	if b.Len() == 1 && len(words) == 1 {
		runes := []rune(words[0])
		if len(runes) > 1 && runes[1] <= unicode.MaxASCII && (unicode.IsLetter(runes[1]) || unicode.IsDigit(runes[1])) {
			b.WriteRune(unicode.ToUpper(runes[1]))
		}
	}
	if b.Len() == 0 {
		return "U"
	}
	return b.String()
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

// WithBaseURL stores the configured public base URL (APP_BASE_URL) so
// templates can emit absolute URLs (og:image) without trusting Host.
func WithBaseURL(ctx context.Context, base string) context.Context {
	return context.WithValue(ctx, baseURLContextKey, strings.TrimRight(strings.TrimSpace(base), "/"))
}

// BaseURLFromContext returns the configured public base URL or "".
func BaseURLFromContext(ctx context.Context) string {
	base, _ := ctx.Value(baseURLContextKey).(string)
	return base
}

// SidebarCollapsedCookie persists the desktop sidebar state so the
// server renders it collapsed/expanded on first paint; reading it from
// localStorage in JS caused a visible flash on every page load.
const SidebarCollapsedCookie = "inpartner_sidebar_collapsed"

// WithSidebarCollapsed stores the cookie-derived sidebar state in ctx.
func WithSidebarCollapsed(ctx context.Context, collapsed bool) context.Context {
	return context.WithValue(ctx, sidebarCollapsedKey, collapsed)
}

// SidebarCollapsedFromContext reports the server-rendered sidebar state.
func SidebarCollapsedFromContext(ctx context.Context) bool {
	collapsed, _ := ctx.Value(sidebarCollapsedKey).(bool)
	return collapsed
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

// IsHistoryRestore reports whether HTMX is restoring a history entry
// whose cached snapshot missed. HTMX then swaps the response into the
// whole body, so handlers must answer with the full page, never a
// partial fragment.
func IsHistoryRestore(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("HX-History-Restore-Request"), "true")
}

// IsHTMX reports whether the request originated from HTMX and expects a
// partial fragment. History-restore requests also carry HX-Request but
// need the full page (see IsHistoryRestore), so they report false here:
// every partial handler then falls through to its full-page render.
func IsHTMX(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("HX-Request"), "true") && !IsHistoryRestore(r)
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
