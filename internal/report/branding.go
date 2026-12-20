package report

import (
	"context"
	"inpartner-lms/internal/web"
	"log/slog"
	"strings"
	"time"
)

const brandingCacheTTL = 30 * time.Second

// GetSiteBranding implements web.BrandingProvider with a short in-memory TTL cache.
// On a database error it degrades to the last known (or default) branding and
// logs, instead of failing every page; the fallback is negative-cached
// briefly so a database outage does not amplify into a query per request.
func (s *Service) GetSiteBranding(ctx context.Context) web.SiteBranding {
	now := time.Now()
	s.brandingMu.RLock()
	if now.Before(s.brandingExpiry) {
		cached := s.brandingCache
		s.brandingMu.RUnlock()
		return cached
	}
	stale := s.brandingCache
	s.brandingMu.RUnlock()

	fallback := func(err error) web.SiteBranding {
		slog.Warn("load site branding failed, using fallback", "error", err)
		brand := stale
		if brand.AppName == "" {
			brand = web.SiteBranding{AppName: web.DefaultAppName, OrgName: web.DefaultOrgName}
		}
		s.brandingMu.Lock()
		s.brandingCache = brand
		s.brandingExpiry = time.Now().Add(5 * time.Second)
		s.brandingMu.Unlock()
		return brand
	}

	brand := web.SiteBranding{
		AppName: web.DefaultAppName,
		OrgName: web.DefaultOrgName,
	}
	rows, err := s.pool.Query(ctx, `SELECT key, value FROM system_settings WHERE key IN ('app_name', 'org_name')`)
	if err != nil {
		return fallback(err)
	}
	defer rows.Close()

	for rows.Next() {
		var k, v string
		if scanErr := rows.Scan(&k, &v); scanErr != nil {
			return fallback(scanErr)
		}
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			continue
		}
		switch k {
		case "app_name":
			brand.AppName = trimmed
		case "org_name":
			brand.OrgName = trimmed
		}
	}
	if err := rows.Err(); err != nil {
		return fallback(err)
	}

	s.brandingMu.Lock()
	s.brandingCache = brand
	s.brandingExpiry = time.Now().Add(brandingCacheTTL)
	s.brandingMu.Unlock()

	return brand
}
