package testdb

import (
	"strings"
	"testing"
)

func TestValidateAcceptsTestDatabases(t *testing.T) {
	valid := []string{
		"postgres://postgres@127.0.0.1:55432/inpartner_lms_test?sslmode=disable",
		"postgresql://inpartner:secret@127.0.0.1:5432/inpartner_lms_ci_test?sslmode=disable",
		"postgres://127.0.0.1/inpartner_lms_test",
		// Unix-socket form: no host, database name still in the path.
		"postgres:///inpartner_lms_test?host=/var/run/postgresql",
		// Query parameters that do not rename the database are fine.
		"postgres://postgres@127.0.0.1:5432/inpartner_lms_test?sslmode=disable&application_name=tests&connect_timeout=5",
		// Percent-encoded underscore decodes to the same database name pgx opens.
		"postgres://postgres@127.0.0.1:5432/inpartner_lms%5Ftest?sslmode=disable",
		// Surrounding whitespace from shell exports is trimmed.
		"  postgres://postgres@127.0.0.1:5432/inpartner_lms_test?sslmode=disable\n",
	}
	for _, raw := range valid {
		if err := Validate(raw); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", raw, err)
		}
	}
}

func TestValidateRejectsUnsafeDatabases(t *testing.T) {
	invalid := map[string]string{
		"empty":                    "",
		"only whitespace":          "   ",
		"production name":          "postgres://inpartner@127.0.0.1:5432/inpartner_lms?sslmode=disable",
		"dev name":                 "postgres://inpartner@127.0.0.1:5432/inpartner_lms_dev",
		"test as prefix only":      "postgres://inpartner@127.0.0.1:5432/test_inpartner_lms",
		"test without underscore":  "postgres://inpartner@127.0.0.1:5432/inpartner_lmstest",
		"uppercase suffix":         "postgres://inpartner@127.0.0.1:5432/inpartner_lms_TEST",
		"suffix only":              "postgres://inpartner@127.0.0.1:5432/_test",
		"no database name":         "postgres://inpartner@127.0.0.1:5432",
		"empty database name":      "postgres://inpartner@127.0.0.1:5432/?sslmode=disable",
		"extra path segment":       "postgres://inpartner@127.0.0.1:5432/foo/inpartner_lms_test",
		"encoded slash in name":    "postgres://inpartner@127.0.0.1:5432/foo%2Finpartner_lms_test",
		"encoded space in name":    "postgres://inpartner@127.0.0.1:5432/inpartner%20lms_test",
		"fragment hides real name": "postgres://inpartner@127.0.0.1:5432/inpartner_lms_test#production",
		"dbname query override":    "postgres://inpartner@127.0.0.1:5432/inpartner_lms_test?dbname=inpartner_lms",
		"database query override":  "postgres://inpartner@127.0.0.1:5432/inpartner_lms_test?database=inpartner_lms&sslmode=disable",
		"encoded dbname key":       "postgres://inpartner@127.0.0.1:5432/inpartner_lms_test?db%6eame=inpartner_lms",
		"service query":            "postgres://inpartner@127.0.0.1:5432/inpartner_lms_test?service=production",
		"servicefile query":        "postgres://inpartner@127.0.0.1:5432/inpartner_lms_test?servicefile=/tmp/pg_service.conf",
		"other scheme":             "mysql://inpartner@127.0.0.1:3306/inpartner_lms_test",
		"uppercase scheme":         "POSTGRES://inpartner@127.0.0.1:5432/inpartner_lms_test",
		"keyword value DSN":        "host=127.0.0.1 dbname=inpartner_lms_test user=inpartner",
		"bare database name":       "inpartner_lms_test",
		"invalid percent escape":   "postgres://inpartner@127.0.0.1:5432/inpartner_lms%zz_test",
		"invalid query escape":     "postgres://inpartner@127.0.0.1:5432/inpartner_lms_test?sslmode=%zz",
		"control character":        "postgres://inpartner@127.0.0.1:5432/inpartner_lms_test\x7f",
	}
	for name, raw := range invalid {
		if err := Validate(raw); err == nil {
			t.Errorf("%s: Validate(%q) = nil, want error", name, raw)
		}
	}
}

func TestValidateErrorNeverEchoesPassword(t *testing.T) {
	const password = "sangat-rahasia-123"
	for _, raw := range []string{
		"postgres://inpartner:" + password + "@127.0.0.1:5432/inpartner_lms",
		"postgres://inpartner:" + password + "@127.0.0.1:5432/inpartner_lms%zz_test",
		"postgres://inpartner:" + password + "@127.0.0.1:5432/inpartner_lms_test?dbname=inpartner_lms",
	} {
		err := Validate(raw)
		if err == nil {
			t.Fatalf("Validate(%q) = nil, want error", raw)
		}
		if strings.Contains(err.Error(), password) {
			t.Errorf("error %q leaks the password from the URL", err)
		}
	}
}

// URL must read TEST_DATABASE_URL only: a DATABASE_URL pointing at a _test
// database must not opt integration tests in, and a valid TEST_DATABASE_URL
// is returned trimmed.
func TestURLReadsOnlyTestDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://postgres@127.0.0.1:5432/inpartner_lms_test?sslmode=disable")
	t.Setenv("TEST_DATABASE_URL", "  postgres://postgres@127.0.0.1:5432/inpartner_lms_test?sslmode=disable  ")
	if got, want := URL(t), "postgres://postgres@127.0.0.1:5432/inpartner_lms_test?sslmode=disable"; got != want {
		t.Errorf("URL() = %q, want %q", got, want)
	}
}
