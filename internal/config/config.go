package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config holds typed runtime settings loaded from environment variables.
type Config struct {
	AppEnv            string
	AppAddr           string
	BaseURL           string
	DatabaseURL       string
	StorageDir        string
	SessionCookieName string
	SessionTTL        time.Duration
	LogLevel          string
	TrustedProxies    []netip.Prefix
	SeedAdminEmail    string
	SeedAdminName     string
	SeedAdminPassword string
}

// Load reads optional .env in the working directory and parses validated configuration.
func Load() (Config, error) {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{}, fmt.Errorf("load .env: %w", err)
	}
	return LoadFromEnv(os.Getenv)
}

// LoadFromEnv parses and validates Config using the provided lookup function.
func LoadFromEnv(getenv func(string) string) (Config, error) {
	cfg := Config{
		AppEnv:            envOrDefault(getenv, "APP_ENV", "development"),
		AppAddr:           envOrDefault(getenv, "APP_ADDR", "127.0.0.1:8080"),
		BaseURL:           strings.TrimRight(envOrDefault(getenv, "APP_BASE_URL", "http://127.0.0.1:8080"), "/"),
		DatabaseURL:       strings.TrimSpace(getenv("DATABASE_URL")),
		StorageDir:        envOrDefault(getenv, "STORAGE_DIR", "./storage"),
		SessionCookieName: envOrDefault(getenv, "SESSION_COOKIE_NAME", "inpartner_session"),
		LogLevel:          strings.ToLower(envOrDefault(getenv, "LOG_LEVEL", "info")),
		SeedAdminEmail:    strings.ToLower(strings.TrimSpace(getenv("SEED_ADMIN_EMAIL"))),
		SeedAdminName:     strings.TrimSpace(getenv("SEED_ADMIN_NAME")),
		SeedAdminPassword: getenv("SEED_ADMIN_PASSWORD"),
	}

	ttlHoursStr := envOrDefault(getenv, "SESSION_TTL_HOURS", "24")
	ttlHours, err := strconv.Atoi(ttlHoursStr)
	if err != nil || ttlHours <= 0 {
		return Config{}, fmt.Errorf("invalid SESSION_TTL_HOURS %q: must be positive integer", ttlHoursStr)
	}
	cfg.SessionTTL = time.Duration(ttlHours) * time.Hour

	trustedRaw := envOrDefault(getenv, "TRUSTED_PROXIES", "127.0.0.1,::1")
	trustedProxies, err := parseTrustedProxies(trustedRaw)
	if err != nil {
		return Config{}, err
	}
	cfg.TrustedProxies = trustedProxies

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate enforces required environment invariants fail-fast at startup.
func (c Config) Validate() error {
	switch c.AppEnv {
	case "development", "test", "production":
	default:
		return fmt.Errorf("invalid APP_ENV %q: must be development, test, or production", c.AppEnv)
	}

	if c.DatabaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	if strings.TrimSpace(c.AppAddr) == "" {
		return errors.New("APP_ADDR must not be empty")
	}
	if strings.TrimSpace(c.StorageDir) == "" {
		return errors.New("STORAGE_DIR must not be empty")
	}
	if strings.TrimSpace(c.SessionCookieName) == "" {
		return errors.New("SESSION_COOKIE_NAME must not be empty")
	}
	if c.SessionTTL <= 0 {
		return errors.New("SESSION_TTL must be positive")
	}
	if c.IsProduction() && !strings.HasPrefix(c.BaseURL, "https://") {
		return fmt.Errorf("APP_BASE_URL must start with https:// in production (got %q)", c.BaseURL)
	}
	return nil
}

// IsProduction reports whether the application runs in production mode.
func (c Config) IsProduction() bool {
	return c.AppEnv == "production"
}

// NewLogger constructs a structured slog.Logger configured for the runtime environment.
func (c Config) NewLogger() *slog.Logger {
	var level slog.Level
	switch c.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: level}
	if c.IsProduction() {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}

func envOrDefault(getenv func(string) string, key, fallback string) string {
	val := strings.TrimSpace(getenv(key))
	if val == "" {
		return fallback
	}
	return val
}

func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "none") {
		return nil, nil
	}

	parts := strings.Split(trimmed, ",")
	prefixes := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		tok := strings.TrimSpace(part)
		if tok == "" {
			return nil, fmt.Errorf("invalid TRUSTED_PROXIES %q: empty entry", raw)
		}
		if strings.Contains(tok, "/") {
			pfx, err := netip.ParsePrefix(tok)
			if err != nil {
				return nil, fmt.Errorf("invalid TRUSTED_PROXIES CIDR %q: %w", tok, err)
			}
			prefixes = append(prefixes, pfx.Masked())
			continue
		}
		addr, err := netip.ParseAddr(tok)
		if err != nil {
			return nil, fmt.Errorf("invalid TRUSTED_PROXIES IP %q: %w", tok, err)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}
