package web

import (
	"context"
	"net/http"
	"strings"
	"unicode"
)

const (
	DefaultAppName = "INPARTNER LMS"
	DefaultOrgName = "PT Inpartner Optima Integra"
)

const brandingContextKey contextKey = "inpartner_site_branding"

// SiteBranding holds configurable UI branding values sourced from system_settings.
type SiteBranding struct {
	AppName string
	OrgName string
}

// BrandingProvider loads site branding without coupling internal/web to business modules.
type BrandingProvider interface {
	GetSiteBranding(ctx context.Context) SiteBranding
}

// WithBranding stores normalized site branding in ctx.
func WithBranding(ctx context.Context, b SiteBranding) context.Context {
	return context.WithValue(ctx, brandingContextKey, normalizeBranding(b))
}

// BrandingFromContext retrieves site branding from ctx, falling back to default names.
func BrandingFromContext(ctx context.Context) SiteBranding {
	b, _ := ctx.Value(brandingContextKey).(SiteBranding)
	return normalizeBranding(b)
}

// LoadBranding injects dynamic site branding into the request context when a provider is configured.
func LoadBranding(provider BrandingProvider) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if provider != nil {
				ctx := WithBranding(r.Context(), provider.GetSiteBranding(r.Context()))
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// BrandNameParts splits appName into a lead part and trailing accent word for two-tone wordmarks.
func BrandNameParts(appName string) (lead, accent string) {
	trimmed := strings.TrimSpace(appName)
	if trimmed == "" {
		return "INPARTNER", "LMS"
	}
	words := strings.Fields(trimmed)
	if len(words) >= 2 {
		return strings.Join(words[:len(words)-1], " "), words[len(words)-1]
	}
	return trimmed, ""
}

// BrandInitials derives a short 2-3 letter navbar monogram from appName.
func BrandInitials(appName string) string {
	trimmed := strings.TrimSpace(appName)
	if trimmed == "" {
		return "INP"
	}
	if strings.HasPrefix(strings.ToUpper(trimmed), "INPARTNER") {
		return "INP"
	}

	words := strings.Fields(trimmed)
	var initials strings.Builder
	for _, w := range words {
		for _, r := range w {
			if r <= unicode.MaxASCII && unicode.IsLetter(r) {
				initials.WriteRune(unicode.ToUpper(r))
				break
			}
		}
		if initials.Len() == 3 {
			break
		}
	}
	if initials.Len() >= 2 {
		return initials.String()
	}

	initials.Reset()
	for _, r := range trimmed {
		if r <= unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			initials.WriteRune(unicode.ToUpper(r))
			if initials.Len() == 3 {
				break
			}
		}
	}
	if initials.Len() > 0 {
		return initials.String()
	}
	return "LMS"
}

func normalizeBranding(b SiteBranding) SiteBranding {
	if strings.TrimSpace(b.AppName) == "" {
		b.AppName = DefaultAppName
	} else {
		b.AppName = strings.TrimSpace(b.AppName)
	}
	if strings.TrimSpace(b.OrgName) == "" {
		b.OrgName = DefaultOrgName
	} else {
		b.OrgName = strings.TrimSpace(b.OrgName)
	}
	return b
}
