package config

import (
	"net/netip"
	"testing"
	"time"
)

func TestLoadFromEnv_ValidDevelopmentDefaults(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL": "postgres://inpartner:pass@127.0.0.1:5432/inpartner_lms?sslmode=disable",
	}

	cfg, err := LoadFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.AppEnv != "development" {
		t.Fatalf("expected development, got %q", cfg.AppEnv)
	}
	if cfg.SessionTTL != 24*time.Hour {
		t.Fatalf("expected 24h TTL, got %v", cfg.SessionTTL)
	}
	if cfg.IsProduction() {
		t.Fatal("expected IsProduction() == false")
	}
	if len(cfg.TrustedProxies) != 2 ||
		cfg.TrustedProxies[0] != netip.MustParsePrefix("127.0.0.1/32") ||
		cfg.TrustedProxies[1] != netip.MustParsePrefix("::1/128") {
		t.Fatalf("unexpected default TrustedProxies: %v", cfg.TrustedProxies)
	}
}

func TestLoadFromEnv_MissingDatabaseURL(t *testing.T) {
	_, err := LoadFromEnv(func(string) string { return "" })
	if err == nil {
		t.Fatal("expected error when DATABASE_URL is missing")
	}
}

func TestLoadFromEnv_ProductionRequiresHTTPS(t *testing.T) {
	env := map[string]string{
		"APP_ENV":      "production",
		"APP_BASE_URL": "http://lms.inpartner.co.id",
		"DATABASE_URL": "postgres://u:p@127.0.0.1:5432/db?sslmode=disable",
	}
	if _, err := LoadFromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("expected error when APP_BASE_URL is not https:// in production")
	}

	env["APP_BASE_URL"] = "https://lms.inpartner.co.id/"
	cfg, err := LoadFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("unexpected error with https base URL: %v", err)
	}
	if cfg.BaseURL != "https://lms.inpartner.co.id" {
		t.Fatalf("expected trailing slash trimmed, got %q", cfg.BaseURL)
	}
	if !cfg.IsProduction() {
		t.Fatal("expected IsProduction() == true")
	}
}

func TestLoadFromEnv_InvalidTTLAndEnv(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "invalid app env",
			env: map[string]string{
				"APP_ENV":      "staging",
				"DATABASE_URL": "postgres://u:p@127.0.0.1:5432/db",
			},
		},
		{
			name: "non-positive ttl",
			env: map[string]string{
				"DATABASE_URL":      "postgres://u:p@127.0.0.1:5432/db",
				"SESSION_TTL_HOURS": "0",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadFromEnv(func(k string) string { return tc.env[k] }); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestLoadFromEnv_TrustedProxies(t *testing.T) {
	t.Run("custom CIDR and single IP", func(t *testing.T) {
		env := map[string]string{
			"DATABASE_URL":    "postgres://u:p@127.0.0.1:5432/db",
			"TRUSTED_PROXIES": "10.0.0.0/8, 172.16.0.1",
		}
		cfg, err := LoadFromEnv(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.TrustedProxies) != 2 ||
			cfg.TrustedProxies[0] != netip.MustParsePrefix("10.0.0.0/8") ||
			cfg.TrustedProxies[1] != netip.MustParsePrefix("172.16.0.1/32") {
			t.Fatalf("unexpected TrustedProxies: %v", cfg.TrustedProxies)
		}
	})

	t.Run("none disables trusted proxies", func(t *testing.T) {
		env := map[string]string{
			"DATABASE_URL":    "postgres://u:p@127.0.0.1:5432/db",
			"TRUSTED_PROXIES": "none",
		}
		cfg, err := LoadFromEnv(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(cfg.TrustedProxies) != 0 {
			t.Fatalf("expected empty TrustedProxies for none, got %v", cfg.TrustedProxies)
		}
	})

	t.Run("invalid entry rejected", func(t *testing.T) {
		env := map[string]string{
			"DATABASE_URL":    "postgres://u:p@127.0.0.1:5432/db",
			"TRUSTED_PROXIES": "127.0.0.1,not-an-ip",
		}
		if _, err := LoadFromEnv(func(k string) string { return env[k] }); err == nil {
			t.Fatal("expected error for invalid TRUSTED_PROXIES entry")
		}
	})
}

func TestConfig_SeedAccounts(t *testing.T) {
	t.Run("missing super_admin vars fails", func(t *testing.T) {
		cfg, err := LoadFromEnv(func(k string) string {
			if k == "DATABASE_URL" {
				return "postgres://u:p@127.0.0.1:5432/db"
			}
			return ""
		})
		if err != nil {
			t.Fatalf("LoadFromEnv: %v", err)
		}
		if _, err := cfg.SeedAccounts(); err == nil {
			t.Fatal("expected error when SEED_ADMIN_* is missing")
		}
	})

	t.Run("only super_admin configured returns 1 account", func(t *testing.T) {
		env := map[string]string{
			"DATABASE_URL":        "postgres://u:p@127.0.0.1:5432/db",
			"SEED_ADMIN_EMAIL":    "Admin@Inpartner.co.id",
			"SEED_ADMIN_NAME":     "Super Admin",
			"SEED_ADMIN_PASSWORD": "ChangeMe123!",
		}
		cfg, err := LoadFromEnv(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("LoadFromEnv: %v", err)
		}
		accounts, err := cfg.SeedAccounts()
		if err != nil {
			t.Fatalf("SeedAccounts: %v", err)
		}
		if len(accounts) != 1 || accounts[0].Role != "super_admin" || accounts[0].Email != "admin@inpartner.co.id" {
			t.Fatalf("unexpected accounts: %+v", accounts)
		}
	})

	t.Run("all 5 role and category accounts configured", func(t *testing.T) {
		env := map[string]string{
			"DATABASE_URL":                   "postgres://u:p@127.0.0.1:5432/db",
			"SEED_ADMIN_EMAIL":               "admin@inpartner.co.id",
			"SEED_ADMIN_NAME":                "Super Admin",
			"SEED_ADMIN_PASSWORD":            "Pass1!",
			"SEED_LEARNING_ADMIN_EMAIL":      "learning.admin@inpartner.co.id",
			"SEED_LEARNING_ADMIN_NAME":       "Learning Admin",
			"SEED_LEARNING_ADMIN_PASSWORD":   "Pass2!",
			"SEED_INSTRUCTOR_EMAIL":          "instructor@inpartner.co.id",
			"SEED_INSTRUCTOR_NAME":           "Instruktur",
			"SEED_INSTRUCTOR_PASSWORD":       "Pass3!",
			"SEED_LEARNER_EMAIL":             "learner@inpartner.co.id",
			"SEED_LEARNER_NAME":              "Peserta Internal",
			"SEED_LEARNER_PASSWORD":          "Pass4!",
			"SEED_EXTERNAL_LEARNER_EMAIL":    "eksternal@mitra.co.id",
			"SEED_EXTERNAL_LEARNER_NAME":     "Peserta Eksternal",
			"SEED_EXTERNAL_LEARNER_PASSWORD": "Pass5!",
			"SEED_EXTERNAL_LEARNER_ORG":      "PT Mitra Nusantara",
		}
		cfg, err := LoadFromEnv(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("LoadFromEnv: %v", err)
		}
		accounts, err := cfg.SeedAccounts()
		if err != nil {
			t.Fatalf("SeedAccounts: %v", err)
		}
		if len(accounts) != 5 {
			t.Fatalf("expected 5 accounts, got %d", len(accounts))
		}
		if accounts[4].Role != "learner" || accounts[4].Category != "external" || accounts[4].OrganizationName != "PT Mitra Nusantara" {
			t.Fatalf("unexpected external learner account: %+v", accounts[4])
		}
	})

	t.Run("partial optional account returns validation error", func(t *testing.T) {
		env := map[string]string{
			"DATABASE_URL":          "postgres://u:p@127.0.0.1:5432/db",
			"SEED_ADMIN_EMAIL":      "admin@inpartner.co.id",
			"SEED_ADMIN_NAME":       "Super Admin",
			"SEED_ADMIN_PASSWORD":   "Pass1!",
			"SEED_INSTRUCTOR_EMAIL": "instructor@inpartner.co.id",
		}
		cfg, err := LoadFromEnv(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("LoadFromEnv: %v", err)
		}
		if _, err := cfg.SeedAccounts(); err == nil {
			t.Fatal("expected error for partial SEED_INSTRUCTOR_* config")
		}
	})
}

func TestConfig_ProductionRejectsPlaceholderCredentials(t *testing.T) {
	base := map[string]string{
		"APP_ENV":      "production",
		"APP_BASE_URL": "https://lms.inpartner.co.id",
		"DATABASE_URL": "postgres://inpartner:CHANGE_ME_STRONG_DB_VALUE@127.0.0.1:5432/inpartner_lms?sslmode=disable",
	}
	if _, err := LoadFromEnv(func(k string) string { return base[k] }); err == nil {
		t.Fatal("expected placeholder DATABASE_URL credential to be rejected in production")
	}

	base["DATABASE_URL"] = "postgres://inpartner:S3cureDbPass!2026@127.0.0.1:5432/inpartner_lms?sslmode=disable"
	base["SEED_ADMIN_PASSWORD"] = "CHANGE_ME_ON_FIRST_SEED"
	if _, err := LoadFromEnv(func(k string) string { return base[k] }); err == nil {
		t.Fatal("expected placeholder SEED_ADMIN_PASSWORD to be rejected in production")
	}
}

func TestConfig_SeedPasswordStrengthProduction(t *testing.T) {
	mkEnv := func(adminPassword string) map[string]string {
		return map[string]string{
			"APP_ENV":             "production",
			"APP_BASE_URL":        "https://lms.inpartner.co.id",
			"DATABASE_URL":        "postgres://inpartner:S3cureDbPass!2026@127.0.0.1:5432/inpartner_lms?sslmode=disable",
			"SEED_ADMIN_EMAIL":    "admin@inpartner.co.id",
			"SEED_ADMIN_NAME":     "Super Admin",
			"SEED_ADMIN_PASSWORD": adminPassword,
		}
	}
	for _, weak := range []string{"short", "alllowercase12", "NoDigitsHere!!", "NoSymbol12345", "ChangeMe123!"} {
		env := mkEnv(weak)
		cfg, err := LoadFromEnv(func(k string) string { return env[k] })
		if err != nil {
			// Placeholder rejection at Load time is also acceptable.
			continue
		}
		if _, err := cfg.SeedAccounts(); err == nil {
			t.Fatalf("expected weak/placeholder production seed password %q to be rejected", weak)
		}
	}

	env := mkEnv("Str0ng!SeedPass2026")
	cfg, err := LoadFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("LoadFromEnv strong password: %v", err)
	}
	if _, err := cfg.SeedAccounts(); err != nil {
		t.Fatalf("expected strong production seed password to be accepted: %v", err)
	}
}

func TestConfig_SeedPlaceholderRejectedInDevelopment(t *testing.T) {
	env := map[string]string{
		"DATABASE_URL":        "postgres://u:p@127.0.0.1:5432/db",
		"SEED_ADMIN_EMAIL":    "admin@inpartner.co.id",
		"SEED_ADMIN_NAME":     "Super Admin",
		"SEED_ADMIN_PASSWORD": "CHANGE_ME_ON_FIRST_SEED",
	}
	cfg, err := LoadFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("LoadFromEnv: %v", err)
	}
	if _, err := cfg.SeedAccounts(); err == nil {
		t.Fatal("expected CHANGE_ME placeholder seed password to be rejected even in development")
	}
}

func TestLoadFromEnv_AppTimezone(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "postgres://u:p@127.0.0.1:5432/db"}
	cfg, err := LoadFromEnv(func(k string) string { return base[k] })
	if err != nil {
		t.Fatalf("default timezone: %v", err)
	}
	if cfg.AppTimezone != "Asia/Jakarta" || cfg.Location == nil || cfg.Location.String() != "Asia/Jakarta" {
		t.Fatalf("expected Asia/Jakarta default, got %q / %v", cfg.AppTimezone, cfg.Location)
	}

	env := map[string]string{"DATABASE_URL": "postgres://u:p@127.0.0.1:5432/db", "APP_TIMEZONE": "UTC"}
	cfg, err = LoadFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("UTC timezone: %v", err)
	}
	if cfg.Location.String() != "UTC" {
		t.Fatalf("expected UTC location, got %v", cfg.Location)
	}

	env["APP_TIMEZONE"] = "Mars/Olympus"
	if _, err := LoadFromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("expected error for invalid APP_TIMEZONE")
	}
}

func TestSeedAccountsRejectsDisplayNameEmail(t *testing.T) {
	cfg := Config{
		AppEnv:            "development",
		SeedAdminEmail:    "Admin <admin@example.com>",
		SeedAdminName:     "Admin",
		SeedAdminPassword: "password123",
	}
	if _, err := cfg.SeedAccounts(); err == nil {
		t.Fatal("SeedAccounts accepted display-name email, want error")
	}
	cfg.SeedAdminEmail = "Admin@Example.COM"
	accounts, err := cfg.SeedAccounts()
	if err != nil {
		t.Fatalf("SeedAccounts valid email: %v", err)
	}
	if len(accounts) == 0 || accounts[0].Email != "admin@example.com" {
		t.Errorf("accounts = %+v, want normalized admin email", accounts)
	}
}

func TestLoadFromEnv_APIDocsEnabledDefaults(t *testing.T) {
	base := map[string]string{"DATABASE_URL": "postgres://u:p@127.0.0.1:5432/db"}
	load := func(env map[string]string) (Config, error) {
		return LoadFromEnv(func(k string) string { return env[k] })
	}
	cfg, err := load(base)
	if err != nil || !cfg.APIDocsEnabled {
		t.Fatalf("development: docs harus aktif default, cfg=%+v err=%v", cfg, err)
	}
	prod := map[string]string{
		"APP_ENV": "production", "APP_BASE_URL": "https://lms.inpartner.co.id",
		"DATABASE_URL": "postgres://u:p@127.0.0.1:5432/db",
	}
	cfg, err = load(prod)
	if err != nil || cfg.APIDocsEnabled {
		t.Fatalf("production: docs harus nonaktif default, cfg=%+v err=%v", cfg, err)
	}
	prod["API_DOCS_ENABLED"] = "true"
	cfg, err = load(prod)
	if err != nil || !cfg.APIDocsEnabled {
		t.Fatalf("production API_DOCS_ENABLED=true harus mengaktifkan, err=%v", err)
	}
	prod["API_DOCS_ENABLED"] = "bukan-bool"
	if _, err = load(prod); err == nil {
		t.Fatal("API_DOCS_ENABLED invalid harus error")
	}
}

func TestProductionRequiresLoopbackBind(t *testing.T) {
	base := map[string]string{
		"APP_ENV":      "production",
		"APP_BASE_URL": "https://lms.inpartner.co.id",
		"DATABASE_URL": "postgres://inpartner:rahasia-kuat-123@127.0.0.1:5432/inpartner?sslmode=disable",
	}
	for _, addr := range []string{"0.0.0.0:8080", ":8080", "192.168.1.10:8080", "[::]:8080"} {
		env := map[string]string{"APP_ADDR": addr}
		for k, v := range base {
			env[k] = v
		}
		if _, err := LoadFromEnv(func(k string) string { return env[k] }); err == nil {
			t.Errorf("APP_ADDR=%s accepted in production, want loopback rejection", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:8080", "[::1]:8080", "localhost:8080"} {
		env := map[string]string{"APP_ADDR": addr}
		for k, v := range base {
			env[k] = v
		}
		if _, err := LoadFromEnv(func(k string) string { return env[k] }); err != nil {
			t.Errorf("APP_ADDR=%s rejected in production: %v", addr, err)
		}
	}
	// Development may bind wider (LAN preview).
	devEnv := map[string]string{
		"APP_ENV": "development", "APP_ADDR": "0.0.0.0:8080",
		"DATABASE_URL": base["DATABASE_URL"],
	}
	if _, err := LoadFromEnv(func(k string) string { return devEnv[k] }); err != nil {
		t.Errorf("development wide bind rejected: %v", err)
	}
}

func TestDBPoolConfigValidation(t *testing.T) {
	base := map[string]string{
		"APP_ENV":      "development",
		"DATABASE_URL": "postgres://inpartner:dev@127.0.0.1:5432/inpartner?sslmode=disable",
	}
	cfg, err := LoadFromEnv(func(k string) string { return base[k] })
	if err != nil {
		t.Fatalf("default pool config failed: %v", err)
	}
	if cfg.DBMaxConns != 10 || cfg.DBMinConns != 2 {
		t.Fatalf("default pool = (%d, %d), want (10, 2)", cfg.DBMaxConns, cfg.DBMinConns)
	}

	custom := map[string]string{
		"APP_ENV":      "development",
		"DATABASE_URL": base["DATABASE_URL"],
		"DB_MAX_CONNS": "25",
		"DB_MIN_CONNS": "5",
	}
	cfg, err = LoadFromEnv(func(k string) string { return custom[k] })
	if err != nil {
		t.Fatalf("custom pool config failed: %v", err)
	}
	if cfg.DBMaxConns != 25 || cfg.DBMinConns != 5 {
		t.Fatalf("custom pool = (%d, %d), want (25, 5)", cfg.DBMaxConns, cfg.DBMinConns)
	}

	bad := map[string]string{
		"APP_ENV":      "development",
		"DATABASE_URL": base["DATABASE_URL"],
		"DB_MAX_CONNS": "4",
		"DB_MIN_CONNS": "5",
	}
	if _, err := LoadFromEnv(func(k string) string { return bad[k] }); err == nil {
		t.Fatal("expected error when DB_MIN_CONNS > DB_MAX_CONNS")
	}
}

func TestMFAEncryptionKeyValidation(t *testing.T) {
	base := map[string]string{
		"APP_ENV":      "development",
		"DATABASE_URL": "postgres://inpartner:dev@127.0.0.1:5432/inpartner?sslmode=disable",
	}
	cfg, err := LoadFromEnv(func(k string) string { return base[k] })
	if err != nil || len(cfg.MFAEncryptionKey) != 0 {
		t.Fatalf("empty MFA_ENCRYPTION_KEY: len=%d err=%v", len(cfg.MFAEncryptionKey), err)
	}

	hexEnv := map[string]string{
		"APP_ENV":            "development",
		"DATABASE_URL":       base["DATABASE_URL"],
		"MFA_ENCRYPTION_KEY": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	cfg, err = LoadFromEnv(func(k string) string { return hexEnv[k] })
	if err != nil || len(cfg.MFAEncryptionKey) != 32 {
		t.Fatalf("hex MFA_ENCRYPTION_KEY: len=%d err=%v", len(cfg.MFAEncryptionKey), err)
	}

	b64Env := map[string]string{
		"APP_ENV":            "development",
		"DATABASE_URL":       base["DATABASE_URL"],
		"MFA_ENCRYPTION_KEY": "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=",
	}
	cfg, err = LoadFromEnv(func(k string) string { return b64Env[k] })
	if err != nil || len(cfg.MFAEncryptionKey) != 32 {
		t.Fatalf("base64 MFA_ENCRYPTION_KEY: len=%d err=%v", len(cfg.MFAEncryptionKey), err)
	}

	badEnv := map[string]string{
		"APP_ENV":            "development",
		"DATABASE_URL":       base["DATABASE_URL"],
		"MFA_ENCRYPTION_KEY": "too-short",
	}
	if _, err := LoadFromEnv(func(k string) string { return badEnv[k] }); err == nil {
		t.Fatal("expected error for invalid MFA_ENCRYPTION_KEY")
	}
}
