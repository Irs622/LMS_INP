package certificate

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The download filename comes from the certificate number; path separators
// and header-breaking characters must never survive into Content-Disposition.
func TestSanitizeCertFilenameHeaderSafety(t *testing.T) {
	cases := map[string]string{
		"INP-2026-0001":         "INP-2026-0001",
		"../../etc/passwd":      "etc-passwd",
		`..\..\windows\win.ini`: "windows-win.ini",
		"sertifikat final.pdf":  "sertifikat-final.pdf",
		`nama"dengan;kutip`:     "nama-dengan-kutip",
		"baris\nbaru\r\nheader": "baris-baru--header",
		"":                      "sertifikat",
		"///":                   "sertifikat",
		"...":                   "sertifikat",
		"  spasi di tepi  ":     "spasi-di-tepi",
		"Sertifikat_Budi-2026":  "Sertifikat_Budi-2026",
	}
	for in, want := range cases {
		if got := sanitizeCertFilename(in); got != want {
			t.Errorf("sanitizeCertFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

// Verification tokens are the public lookup key: they must be long, hex, and
// unique per call.
func TestGenerateVerificationToken(t *testing.T) {
	seen := make(map[string]struct{})
	for i := 0; i < 100; i++ {
		token, err := generateVerificationToken()
		if err != nil {
			t.Fatalf("generateVerificationToken: %v", err)
		}
		if len(token) != 64 {
			t.Fatalf("token length = %d, want 64 hex chars (32 bytes)", len(token))
		}
		if _, err := hex.DecodeString(token); err != nil {
			t.Fatalf("token %q is not hex: %v", token, err)
		}
		if _, dup := seen[token]; dup {
			t.Fatalf("duplicate token generated: %q", token)
		}
		seen[token] = struct{}{}
	}
}

// Revocation without a reason is refused before any database access.
func TestRevokeRequiresReasonBeforeDB(t *testing.T) {
	svc := NewService(nil, nil, "https://example.test/", time.UTC)
	for _, reason := range []string{"", "   "} {
		if err := svc.Revoke(context.Background(), 1, 1, reason, "127.0.0.1", ""); !errors.Is(err, ErrReasonRequired) {
			t.Errorf("Revoke reason %q: err = %v, want ErrReasonRequired", reason, err)
		}
	}
}

// Base URL normalization keeps verification links single-slashed.
func TestNewServiceNormalizesBaseURLAndLocation(t *testing.T) {
	svc := NewService(nil, nil, "  https://example.test///  ", nil)
	if svc.baseURL != "https://example.test" {
		t.Errorf("baseURL = %q, want trimmed without trailing slashes", svc.baseURL)
	}
	if svc.Location() == nil {
		t.Error("Location() = nil, want default application timezone")
	}
	if !strings.Contains(svc.Location().String(), "Jakarta") && svc.Location() != time.UTC {
		t.Logf("default location = %v", svc.Location())
	}
}

func TestMapErrorStatus(t *testing.T) {
	cases := map[error]int{
		ErrNotFound:               http.StatusNotFound,
		ErrAlreadyRevoked:         http.StatusConflict,
		ErrPDFAlreadyGenerated:    http.StatusConflict,
		ErrPDFNotDue:              http.StatusConflict,
		ErrPDFInProgress:          http.StatusServiceUnavailable,
		ErrEnrollmentNotCompleted: http.StatusUnprocessableEntity,
		ErrReasonRequired:         http.StatusUnprocessableEntity,
		errors.New("boom"):        http.StatusInternalServerError,
	}
	for err, want := range cases {
		if got := mapErrorStatus(err); got != want {
			t.Errorf("mapErrorStatus(%v) = %d, want %d", err, got, want)
		}
	}
}

// Automatic PDF retry backoff: 1m/5m/15m/60m after failures 1-4, and no
// automatic retry scheduled once the 5-attempt budget is exhausted.
func TestPDFRetryBackoff(t *testing.T) {
	want := map[int]time.Duration{
		1: time.Minute,
		2: 5 * time.Minute,
		3: 15 * time.Minute,
		4: 60 * time.Minute,
		5: 0,
		6: 0,
	}
	for attempt, delay := range want {
		if got := pdfRetryBackoff(attempt); got != delay {
			t.Errorf("pdfRetryBackoff(%d) = %v, want %v", attempt, got, delay)
		}
	}
	if pdfMaxAttempts != 5 {
		t.Errorf("pdfMaxAttempts = %d, want 5", pdfMaxAttempts)
	}
}
