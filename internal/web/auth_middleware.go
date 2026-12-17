package web

import (
	"log/slog"
	"net/http"
	"strings"
)

// LoadSession resolves an incoming session cookie into a Principal on the request context.
func LoadSession(cookieName string, resolver SessionResolver) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if resolver == nil || cookieName == "" {
				next.ServeHTTP(w, r)
				return
			}

			cookie, err := r.Cookie(cookieName)
			if err != nil || strings.TrimSpace(cookie.Value) == "" {
				next.ServeHTTP(w, r)
				return
			}

			principal, err := resolver.ResolveSession(r.Context(), cookie.Value)
			if err != nil {
				slog.Warn("resolve session failed", "error", err)
				next.ServeHTTP(w, r)
				return
			}
			if principal == nil || principal.Status != "active" {
				next.ServeHTTP(w, r)
				return
			}

			ctx := WithPrincipal(r.Context(), principal)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireAuth redirects unauthenticated visitors to /login.
func RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal := PrincipalFromContext(r.Context())
		if principal == nil || principal.Status != "active" {
			Redirect(w, r, "/login")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequirePasswordChanged forces users flagged with must_change_password to update their password first.
func RequirePasswordChanged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal := PrincipalFromContext(r.Context())
		if principal != nil && principal.MustChangePassword {
			p := r.URL.Path
			if p != "/profile/change-password" && p != "/logout" {
				Redirect(w, r, "/profile/change-password")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// RequireRole enforces that the authenticated active user holds at least one of allowedRoles.
func RequireRole(allowedRoles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal := PrincipalFromContext(r.Context())
			if principal == nil || principal.Status != "active" {
				Redirect(w, r, "/login")
				return
			}
			if !principal.HasAnyRole(allowedRoles...) {
				Render(w, r, http.StatusForbidden, ErrorPage(
					"403 — Akses Ditolak",
					"Anda tidak memiliki izin untuk mengakses halaman atau tindakan ini.",
					"/dashboard",
				))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
