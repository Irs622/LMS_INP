// Package testdb is the single guard every database integration test must
// pass through before touching PostgreSQL.
//
// Integration tests write and delete rows, so they must never run against a
// development or production database by accident. The rules are:
//
//   - The connection string comes only from TEST_DATABASE_URL. There is no
//     fallback to DATABASE_URL and no .env file is loaded: pointing the
//     application at a database must never silently opt tests into writing
//     to that same database.
//   - The database name in the URL path must end in "_test"
//     (e.g. inpartner_lms_test). Anything else is refused.
//   - Query parameters that could override the database name after the path
//     check (dbname/database, which pgx applies over the path value) or pull
//     connection settings from a service file (service/servicefile) are
//     refused, so the name that was checked is the name that is used.
//
// When TEST_DATABASE_URL is unset or refused, URL skips the calling test
// instead of failing it, so a plain `go test ./...` (unit tests) passes on a
// machine without a test database. Run the integration suite explicitly with
// `make test-integration` (see README).
package testdb

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
)

// suffix is the mandatory database-name suffix for integration tests.
const suffix = "_test"

// URL returns the TEST_DATABASE_URL connection string after validating it,
// or skips the calling test when it is unset or unsafe. It never falls back
// to DATABASE_URL.
func URL(t *testing.T) string {
	t.Helper()

	raw := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if raw == "" {
		t.Skip("TEST_DATABASE_URL tidak diset; integration test dilewati. " +
			"Untuk menjalankannya, arahkan TEST_DATABASE_URL ke database khusus test " +
			"yang namanya berakhiran _test (mis. " +
			"TEST_DATABASE_URL=postgres://postgres@127.0.0.1:5432/inpartner_lms_test?sslmode=disable) " +
			"lalu jalankan `make test-integration`. Lihat README bagian Pengujian.")
	}
	if err := Validate(raw); err != nil {
		// Refuse loudly but as a skip: a misconfigured TEST_DATABASE_URL must
		// never write to a non-test database, and must not turn the unit-test
		// run red on machines that happen to export a stray value.
		t.Skipf("TEST_DATABASE_URL DITOLAK demi keamanan: %v. "+
			"Integration test TIDAK dijalankan agar tidak menulis ke database non-test. "+
			"Perbaiki TEST_DATABASE_URL agar menunjuk database khusus test yang namanya "+
			"berakhiran _test (mis. inpartner_lms_test), lalu jalankan `make test-integration`.", err)
	}
	return raw
}

// Validate reports whether raw is a PostgreSQL URL that is safe for
// integration tests: postgres:// or postgresql:// scheme, a database name
// in the path ending in "_test", and no query parameter that could override
// that name. It is pure (no environment or network access) so the guard
// itself is unit-testable.
//
// Error messages never echo raw, which may contain a password.
func Validate(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("TEST_DATABASE_URL kosong")
	}
	// pgx only treats a connection string as a URL when it starts with one of
	// these exact lowercase prefixes; anything else (keyword/value DSN,
	// another scheme) is refused so the path checked here is the database
	// pgx will actually open.
	if !strings.HasPrefix(raw, "postgres://") && !strings.HasPrefix(raw, "postgresql://") {
		return errors.New("TEST_DATABASE_URL harus berupa URL postgres:// atau postgresql://")
	}

	u, err := url.Parse(raw)
	if err != nil {
		// Do not wrap err: url.Error embeds the full URL, password included.
		return errors.New("TEST_DATABASE_URL bukan URL yang valid")
	}
	if u.Fragment != "" {
		// pgx does not split off a fragment; it would become part of the
		// database name, so the name checked here would not be the name used.
		return errors.New("TEST_DATABASE_URL tidak boleh mengandung fragment (#...)")
	}

	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return errors.New("query string TEST_DATABASE_URL tidak valid")
	}
	for key := range query {
		switch strings.ToLower(key) {
		case "dbname", "database":
			// pgx applies query parameters over the path, so ?dbname=...
			// would silently replace the checked database name.
			return fmt.Errorf("TEST_DATABASE_URL tidak boleh mengandung parameter query %q yang menimpa nama database", key)
		case "service", "servicefile":
			return fmt.Errorf("TEST_DATABASE_URL tidak boleh mengandung parameter query %q; tulis host dan nama database _test secara eksplisit", key)
		}
	}

	// u.Path is percent-decoded, matching how pgx decodes the database name:
	// %5Ftest is "_test", while %2F becomes a "/" and is rejected below.
	name := strings.TrimPrefix(u.Path, "/")
	if name == "" {
		return errors.New("TEST_DATABASE_URL tidak menyebut nama database; nama database wajib berakhiran _test (mis. inpartner_lms_test)")
	}
	if strings.ContainsAny(name, "/ \t\r\n\x00") {
		return fmt.Errorf("nama database %q pada TEST_DATABASE_URL tidak valid", name)
	}
	if len(name) <= len(suffix) || !strings.HasSuffix(name, suffix) {
		return fmt.Errorf("nama database %q pada TEST_DATABASE_URL tidak berakhiran _test", name)
	}
	return nil
}
