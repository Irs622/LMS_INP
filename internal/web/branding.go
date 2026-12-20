package web

import (
	"context"
	"net/http"
	"strings"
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
