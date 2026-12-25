package config

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // embed zoneinfo so APP_TIMEZONE works on minimal VPS images
	"unicode"

	"inpartner-lms/internal/buildinfo"
	"inpartner-lms/internal/validate"

	"github.com/joho/godotenv"
)

// DefaultTimezone is used when APP_TIMEZONE is unset. The LMS operates in
// Western Indonesia Time regardless of the host clock timezone.
const DefaultTimezone = "Asia/Jakarta"

// DefaultLocation returns the default application location (Asia/Jakarta).
func DefaultLocation() *time.Location {
	loc, err := time.LoadLocation(DefaultTimezone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// SeedAccount describes an initial user account configured via environment variables.
type SeedAccount struct {
	Role             string
	Category         string
	OrganizationName string
	Email            string
	FullName         string
	Password         string
}

// Config holds typed runtime settings loaded from environment variables.
type Config struct {
	AppEnv             string
	AppTimezone        string
	Location           *time.Location
	AppAddr            string
	BaseURL            string
	DatabaseURL        string
	DBMaxConns         int
	DBMinConns         int
	StorageDir         string
	SessionCookieName  string
	SessionTTL         time.Duration
	SessionIdleTimeout time.Duration
	LogLevel           string
	APIDocsEnabled     bool
	// AppVersion identifies the deployed release (healthz identity).
	AppVersion                  string
	TrustedProxies              []netip.Prefix
	MFAEncryptionKey            []byte
	SeedAdminEmail              string
	SeedAdminName               string
	SeedAdminPassword           string
	SeedLearningAdminEmail      string
	SeedLearningAdminName       string
	SeedLearningAdminPassword   string
	SeedInstructorEmail         string
	SeedInstructorName          string
	SeedInstructorPassword      string
	SeedLearnerEmail            string
	SeedLearnerName             string
	SeedLearnerPassword         string
	SeedExternalLearnerEmail    string
	SeedExternalLearnerName     string
	SeedExternalLearnerPassword string
	SeedExternalLearnerOrg      string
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
		AppEnv:                      envOrDefault(getenv, "APP_ENV", "development"),
		AppTimezone:                 envOrDefault(getenv, "APP_TIMEZONE", DefaultTimezone),
		AppAddr:                     envOrDefault(getenv, "APP_ADDR", "127.0.0.1:8080"),
		BaseURL:                     strings.TrimRight(envOrDefault(getenv, "APP_BASE_URL", "http://127.0.0.1:8080"), "/"),
		DatabaseURL:                 strings.TrimSpace(getenv("DATABASE_URL")),
		StorageDir:                  envOrDefault(getenv, "STORAGE_DIR", "./storage"),
		SessionCookieName:           envOrDefault(getenv, "SESSION_COOKIE_NAME", "inpartner_session"),
		LogLevel:                    strings.ToLower(envOrDefault(getenv, "LOG_LEVEL", "info")),
		SeedAdminEmail:              strings.ToLower(strings.TrimSpace(getenv("SEED_ADMIN_EMAIL"))),
		SeedAdminName:               strings.TrimSpace(getenv("SEED_ADMIN_NAME")),
		SeedAdminPassword:           getenv("SEED_ADMIN_PASSWORD"),
		SeedLearningAdminEmail:      strings.ToLower(strings.TrimSpace(getenv("SEED_LEARNING_ADMIN_EMAIL"))),
		SeedLearningAdminName:       strings.TrimSpace(getenv("SEED_LEARNING_ADMIN_NAME")),
		SeedLearningAdminPassword:   getenv("SEED_LEARNING_ADMIN_PASSWORD"),
		SeedInstructorEmail:         strings.ToLower(strings.TrimSpace(getenv("SEED_INSTRUCTOR_EMAIL"))),
		SeedInstructorName:          strings.TrimSpace(getenv("SEED_INSTRUCTOR_NAME")),
		SeedInstructorPassword:      getenv("SEED_INSTRUCTOR_PASSWORD"),
		SeedLearnerEmail:            strings.ToLower(strings.TrimSpace(getenv("SEED_LEARNER_EMAIL"))),
		SeedLearnerName:             strings.TrimSpace(getenv("SEED_LEARNER_NAME")),
		SeedLearnerPassword:         getenv("SEED_LEARNER_PASSWORD"),
		SeedExternalLearnerEmail:    strings.ToLower(strings.TrimSpace(getenv("SEED_EXTERNAL_LEARNER_EMAIL"))),
		SeedExternalLearnerName:     strings.TrimSpace(getenv("SEED_EXTERNAL_LEARNER_NAME")),
		SeedExternalLearnerPassword: getenv("SEED_EXTERNAL_LEARNER_PASSWORD"),
		SeedExternalLearnerOrg:      strings.TrimSpace(getenv("SEED_EXTERNAL_LEARNER_ORG")),
	}

	loc, err := time.LoadLocation(cfg.AppTimezone)
	if err != nil {
		return Config{}, fmt.Errorf("invalid APP_TIMEZONE %q: must be an IANA timezone name such as Asia/Jakarta", cfg.AppTimezone)
	}
	cfg.Location = loc

	ttlHoursStr := envOrDefault(getenv, "SESSION_TTL_HOURS", "24")
	ttlHours, err := strconv.Atoi(ttlHoursStr)
	if err != nil || ttlHours <= 0 {
		return Config{}, fmt.Errorf("invalid SESSION_TTL_HOURS %q: must be positive integer", ttlHoursStr)
	}
	if ttlHours > 72 {
		return Config{}, fmt.Errorf("invalid SESSION_TTL_HOURS %q: must be at most 72", ttlHoursStr)
	}
	cfg.SessionTTL = time.Duration(ttlHours) * time.Hour
	idleMinutesStr := envOrDefault(getenv, "SESSION_IDLE_TIMEOUT_MINUTES", "120")
	idleMinutes, err := strconv.Atoi(idleMinutesStr)
	if err != nil || idleMinutes <= 0 || idleMinutes > 24*60 {
		return Config{}, fmt.Errorf("invalid SESSION_IDLE_TIMEOUT_MINUTES %q: must be 1..1440", idleMinutesStr)
	}
	cfg.SessionIdleTimeout = time.Duration(idleMinutes) * time.Minute

	dbMaxStr := envOrDefault(getenv, "DB_MAX_CONNS", "10")
	dbMax, err := strconv.Atoi(dbMaxStr)
	if err != nil || dbMax < 1 || dbMax > 200 {
		return Config{}, fmt.Errorf("invalid DB_MAX_CONNS %q: must be 1..200", dbMaxStr)
	}
	dbMinStr := envOrDefault(getenv, "DB_MIN_CONNS", "2")
	dbMin, err := strconv.Atoi(dbMinStr)
	if err != nil || dbMin < 0 || dbMin > dbMax {
		return Config{}, fmt.Errorf("invalid DB_MIN_CONNS %q: must be 0..%d", dbMinStr, dbMax)
	}
	cfg.DBMaxConns = dbMax
	cfg.DBMinConns = dbMin

	// API docs default: enabled outside production, disabled in
	// production unless explicitly turned on.
	cfg.APIDocsEnabled = cfg.AppEnv != "production"
	if raw := strings.TrimSpace(getenv("API_DOCS_ENABLED")); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, fmt.Errorf("invalid API_DOCS_ENABLED %q: must be true or false", raw)
		}
		cfg.APIDocsEnabled = parsed
	}

	// Release identity for /healthz: explicit APP_VERSION wins (restore
	// drill), then the build-time stamp baked into the binary. The VERSION
	// file is only a fallback for unstamped ("dev") builds: a file in the
	// release directory can be stale or edited and must never override the
	// identity of the binary that is actually running.
	cfg.AppVersion = strings.TrimSpace(getenv("APP_VERSION"))
	if cfg.AppVersion == "" && buildinfo.Version != "" && buildinfo.Version != "dev" {
		cfg.AppVersion = buildinfo.Version
	}
	if cfg.AppVersion == "" {
		versionFile := strings.TrimSpace(getenv("APP_VERSION_FILE"))
		if versionFile == "" {
			versionFile = "/opt/inpartner-lms/current/VERSION"
		}
		if raw, err := os.ReadFile(versionFile); err == nil {
			cfg.AppVersion = strings.TrimSpace(string(raw))
		}
	}
	if cfg.AppVersion == "" {
		cfg.AppVersion = buildinfo.Version
	}
	if len(cfg.AppVersion) > 128 || strings.ContainsAny(cfg.AppVersion, " \t\r\n\"") {
		return Config{}, fmt.Errorf("invalid APP_VERSION %q", cfg.AppVersion)
	}

	trustedRaw := envOrDefault(getenv, "TRUSTED_PROXIES", "127.0.0.1,::1")
	trustedProxies, err := parseTrustedProxies(trustedRaw)
	if err != nil {
		return Config{}, err
	}
	cfg.TrustedProxies = trustedProxies

	mfaKey, err := parseMFAEncryptionKey(getenv("MFA_ENCRYPTION_KEY"))
	if err != nil {
		return Config{}, err
	}
	cfg.MFAEncryptionKey = mfaKey

	if cfg.IsProduction() && !strings.HasPrefix(cfg.SessionCookieName, "__Host-") {
		// __Host- prefix: browser enforces Secure + Path=/ + no Domain.
		// Deploying this renames the cookie, so existing browser sessions
		// are logged out once.
		cfg.SessionCookieName = "__Host-" + cfg.SessionCookieName
	}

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
	if c.AppTimezone != "" {
		if _, err := time.LoadLocation(c.AppTimezone); err != nil {
			return fmt.Errorf("invalid APP_TIMEZONE %q: must be an IANA timezone name such as Asia/Jakarta", c.AppTimezone)
		}
	}
	if c.SessionTTL <= 0 {
		return errors.New("SESSION_TTL must be positive")
	}
	if c.IsProduction() {
		// The app must only be reachable through the local nginx
		// reverse proxy (TLS, rate limits, security headers); a
		// non-loopback bind would expose plain HTTP directly.
		host, _, err := net.SplitHostPort(strings.TrimSpace(c.AppAddr))
		if err != nil {
			return fmt.Errorf("invalid APP_ADDR %q: %w", c.AppAddr, err)
		}
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return fmt.Errorf("APP_ADDR must bind a loopback address in production (got %q); expose the app only through the local reverse proxy", c.AppAddr)
		}
	}
	if c.IsProduction() && !strings.HasPrefix(c.BaseURL, "https://") {
		return fmt.Errorf("APP_BASE_URL must start with https:// in production (got %q)", c.BaseURL)
	}
	if c.IsProduction() {
		// Refuse to boot production with example/placeholder credentials
		// copied verbatim from .env.example or deploy/env/*.example.
		if isPlaceholderCredential(c.DatabaseURL) {
			return errors.New("DATABASE_URL still contains a placeholder credential; set a real database password in production")
		}
		seedPasswords := []struct {
			envName  string
			password string
		}{
			{"SEED_ADMIN_PASSWORD", c.SeedAdminPassword},
			{"SEED_LEARNING_ADMIN_PASSWORD", c.SeedLearningAdminPassword},
			{"SEED_INSTRUCTOR_PASSWORD", c.SeedInstructorPassword},
			{"SEED_LEARNER_PASSWORD", c.SeedLearnerPassword},
			{"SEED_EXTERNAL_LEARNER_PASSWORD", c.SeedExternalLearnerPassword},
		}
		for _, sp := range seedPasswords {
			if sp.password != "" && isPlaceholderCredential(sp.password) {
				return fmt.Errorf("%s still contains a placeholder/example value; set a real password in production", sp.envName)
			}
		}
	}
	return nil
}

// placeholderMarkers are substrings that identify example credentials from
// .env.example and deploy/env/production.env.example.
var placeholderMarkers = []string{
	"CHANGE_ME",
	"inpartner_dev_password",
	"ChangeMe123!",
	"LearningAdmin123!",
	"Instructor123!",
	"Learner123!",
	"Eksternal123!",
}

func isPlaceholderCredential(value string) bool {
	for _, marker := range placeholderMarkers {
		if strings.Contains(value, marker) {
			return true
		}
	}
	return false
}

// isHardPlaceholderCredential matches the CHANGE_ME-style placeholders from the
// production example; these are never valid in any environment. Known
// development example passwords are only rejected in production, so the
// documented local seed flow keeps working.
func isHardPlaceholderCredential(value string) bool {
	return strings.Contains(value, "CHANGE_ME")
}

// validateSeedPassword enforces seed-password rules: placeholder values are
// always rejected, and in production every seed password (super_admin above
// all) must be at least 12 characters with upper, lower, digit, and symbol.
func validateSeedPassword(envPrefix, password string, production bool) error {
	if isHardPlaceholderCredential(password) || (production && isPlaceholderCredential(password)) {
		return fmt.Errorf("%s_PASSWORD still contains a placeholder/example value; set a real password", envPrefix)
	}
	if !production {
		return nil
	}
	var hasUpper, hasLower, hasDigit, hasSymbol bool
	for _, r := range password {
		switch {
		case unicode.IsUpper(r):
			hasUpper = true
		case unicode.IsLower(r):
			hasLower = true
		case unicode.IsDigit(r):
			hasDigit = true
		default:
			hasSymbol = true
		}
	}
	if len([]rune(password)) < 12 || !hasUpper || !hasLower || !hasDigit || !hasSymbol {
		return fmt.Errorf("%s_PASSWORD is too weak for production: use at least 12 characters with upper, lower, digit, and symbol", envPrefix)
	}
	return nil
}

// IsProduction reports whether the application runs in production mode.
func (c Config) IsProduction() bool {
	return c.AppEnv == "production"
}

// SeedAccounts returns the required super_admin seed account followed by any configured optional role accounts.
func (c Config) SeedAccounts() ([]SeedAccount, error) {
	if c.SeedAdminEmail == "" || c.SeedAdminName == "" || c.SeedAdminPassword == "" {
		return nil, errors.New("SEED_ADMIN_EMAIL, SEED_ADMIN_NAME, and SEED_ADMIN_PASSWORD are required")
	}
	if err := validateSeedPassword("SEED_ADMIN", c.SeedAdminPassword, c.IsProduction()); err != nil {
		return nil, err
	}
	adminEmail, err := validate.Email(c.SeedAdminEmail)
	if err != nil {
		return nil, errors.New("SEED_ADMIN_EMAIL format is invalid")
	}
	if err := validate.MaxLen("SEED_ADMIN_NAME", c.SeedAdminName, 150); err != nil {
		return nil, err
	}

	accounts := []SeedAccount{
		{
			Role:             "super_admin",
			Category:         "internal",
			OrganizationName: "PT Inpartner Optima Integra",
			Email:            adminEmail,
			FullName:         c.SeedAdminName,
			Password:         c.SeedAdminPassword,
		},
	}

	extOrg := c.SeedExternalLearnerOrg
	if extOrg == "" {
		extOrg = "PT Mitra Eksternal"
	}

	optional := []struct {
		prefix   string
		role     string
		category string
		org      string
		email    string
		name     string
		password string
	}{
		{
			prefix:   "SEED_LEARNING_ADMIN",
			role:     "learning_admin",
			category: "internal",
			org:      "PT Inpartner Optima Integra",
			email:    c.SeedLearningAdminEmail,
			name:     c.SeedLearningAdminName,
			password: c.SeedLearningAdminPassword,
		},
		{
			prefix:   "SEED_INSTRUCTOR",
			role:     "instructor",
			category: "internal",
			org:      "PT Inpartner Optima Integra",
			email:    c.SeedInstructorEmail,
			name:     c.SeedInstructorName,
			password: c.SeedInstructorPassword,
		},
		{
			prefix:   "SEED_LEARNER",
			role:     "learner",
			category: "internal",
			org:      "PT Inpartner Optima Integra",
			email:    c.SeedLearnerEmail,
			name:     c.SeedLearnerName,
			password: c.SeedLearnerPassword,
		},
		{
			prefix:   "SEED_EXTERNAL_LEARNER",
			role:     "learner",
			category: "external",
			org:      extOrg,
			email:    c.SeedExternalLearnerEmail,
			name:     c.SeedExternalLearnerName,
			password: c.SeedExternalLearnerPassword,
		},
	}

	for _, opt := range optional {
		if opt.email == "" && opt.name == "" && opt.password == "" {
			continue
		}
		if opt.email == "" || opt.name == "" || opt.password == "" {
			return nil, fmt.Errorf("%s_EMAIL, %s_NAME, and %s_PASSWORD must all be set together", opt.prefix, opt.prefix, opt.prefix)
		}
		if err := validateSeedPassword(opt.prefix, opt.password, c.IsProduction()); err != nil {
			return nil, err
		}
		optEmail, err := validate.Email(opt.email)
		if err != nil {
			return nil, fmt.Errorf("%s_EMAIL format is invalid", opt.prefix)
		}
		opt.email = optEmail
		if err := validate.MaxLen(opt.prefix+"_NAME", opt.name, 150); err != nil {
			return nil, err
		}
		if err := validate.MaxLen(opt.prefix+"_ORG", opt.org, 200); err != nil {
			return nil, err
		}
		accounts = append(accounts, SeedAccount{
			Role:             opt.role,
			Category:         opt.category,
			OrganizationName: opt.org,
			Email:            opt.email,
			FullName:         opt.name,
			Password:         opt.password,
		})
	}

	return accounts, nil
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

// parseMFAEncryptionKey decodes an optional 32-byte AES-256-GCM key from
// either 64 hex characters or standard/raw base64. Empty disables TOTP MFA
// enrollment cleanly.
func parseMFAEncryptionKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, errors.New("invalid MFA_ENCRYPTION_KEY: must decode to 32 bytes (64 hex chars or 32-byte base64)")
}
