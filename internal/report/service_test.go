package report

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSanitizeCSVCell(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"Budi Santoso", "Budi Santoso"},
		{"=CMD|' /C calc'!A0", "'=CMD|' /C calc'!A0"},
		{"+SUM(A1:A2)", "'+SUM(A1:A2)"},
		{"-10+20", "'-10+20"},
		{"@HYPERLINK(\"http://evil\")", "'@HYPERLINK(\"http://evil\")"},
		{"\tcmd", "'\tcmd"},
		{"\rcmd", "'\rcmd"},
		{" =CMD()", "' =CMD()"},
		{" \t=CMD()", "' \t=CMD()"},
		{"\n=CMD()", "'\n=CMD()"},
		{"\v+CMD()", "'\v+CMD()"},
		{"\f@CMD()", "'\f@CMD()"},
		{"\u00a0=CMD()", "'\u00a0=CMD()"},
		{" Budi", " Budi"},
	}

	for _, tc := range cases {
		if got := SanitizeCSVCell(tc.in); got != tc.want {
			t.Fatalf("SanitizeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestWriteReportCSV_PreventsFormulaInjection(t *testing.T) {
	completed := time.Date(2026, time.December, 18, 12, 0, 0, 0, time.Local)
	rows := []EnrollmentReportRow{
		{
			EnrollmentID:      42,
			UserName:          "=1+1",
			UserEmail:         "user@example.com",
			UserCategory:      "external",
			OrganizationName:  "@EvilOrg",
			CourseCode:        "INP-01",
			CourseTitle:       "+Course",
			Status:            "completed",
			EnrolledAt:        completed,
			CompletedAt:       &completed,
			CertificateNumber: "INP/CERT/2026/00001",
			CertificateStatus: "active",
		},
	}

	var buf bytes.Buffer
	if err := WriteReportCSVIn(&buf, rows, time.UTC); err != nil {
		t.Fatalf("WriteReportCSV: %v", err)
	}
	out := buf.String()
	for _, expected := range []string{"'=1+1", "'@EvilOrg", "'+Course", "INP/CERT/2026/00001"} {
		if !strings.Contains(out, expected) {
			t.Fatalf("expected %q in CSV output:\n%s", expected, out)
		}
	}
}

func TestIsValidCertPrefix(t *testing.T) {
	valid := []string{"INP/CERT", "LMS_2026-A", "CERT"}
	for _, v := range valid {
		if !isValidCertPrefix(v) {
			t.Fatalf("isValidCertPrefix(%q) = false, want true", v)
		}
	}
	invalid := []string{"", "INP..CERT", `INP"CERT`, "INP CERT", strings.Repeat("A", 33)}
	for _, v := range invalid {
		if isValidCertPrefix(v) {
			t.Fatalf("isValidCertPrefix(%q) = true, want false", v)
		}
	}
}

func TestParseDateRangeValidated(t *testing.T) {
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	svc := &Service{loc: jakarta}

	// Empty dates mean no bound and stay valid.
	from, to, err := svc.parseDateRangeValidated("", "  ")
	if err != nil || from != nil || to != nil {
		t.Fatalf("empty range = (%v, %v, %v), want (nil, nil, nil)", from, to, err)
	}

	// Same-day range is valid and end-exclusive in the app timezone.
	from, to, err = svc.parseDateRangeValidated("2026-12-20", "2026-12-20")
	if err != nil {
		t.Fatalf("same-day range: %v", err)
	}
	if want := time.Date(2026, time.December, 19, 17, 0, 0, 0, time.UTC); !from.Equal(want) {
		t.Fatalf("from = %v, want %v", from, want)
	}
	if want := time.Date(2026, time.December, 20, 17, 0, 0, 0, time.UTC); !to.Equal(want) {
		t.Fatalf("to = %v, want %v (end-exclusive)", to, want)
	}

	invalid := []struct{ from, to string }{
		{"bukan-tanggal", ""},
		{"", "20-12-2026"},
		{"2026-02-30", ""},           // nonexistent calendar day
		{"2026-12-21", "2026-12-20"}, // from after to
		{"2026-12-20", "kemarin"},    // invalid to with valid from
		{"2026/12/20", "2026-12-20"}, // wrong separator
	}
	for _, tc := range invalid {
		if _, _, err := svc.parseDateRangeValidated(tc.from, tc.to); !errors.Is(err, ErrValidation) {
			t.Fatalf("parseDateRangeValidated(%q, %q) err = %v, want ErrValidation", tc.from, tc.to, err)
		}
	}
}

// Invalid filter dates must fail in the service before any query runs, so a
// nil-pool service still returns ErrValidation (and export writes nothing).
func TestReportFilterInvalidDateFailsBeforeQuery(t *testing.T) {
	svc := &Service{}
	ctx := context.Background()
	bad := ReportFilter{FromDate: "2026-13-01"}

	if _, _, err := svc.ListEnrollmentReport(ctx, bad, 1, 25); !errors.Is(err, ErrValidation) {
		t.Fatalf("ListEnrollmentReport err = %v, want ErrValidation", err)
	}
	if _, err := svc.ListCourseSummaries(ctx, ReportFilter{FromDate: "2026-12-21", ToDate: "2026-12-20"}); !errors.Is(err, ErrValidation) {
		t.Fatalf("ListCourseSummaries err = %v, want ErrValidation", err)
	}
	var buf bytes.Buffer
	if _, err := svc.ExportEnrollmentsCSV(ctx, 1, bad, &buf, "127.0.0.1"); !errors.Is(err, ErrValidation) {
		t.Fatalf("ExportEnrollmentsCSV err = %v, want ErrValidation", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("export wrote %d bytes before validation error, want 0:\n%s", buf.Len(), buf.String())
	}
}

// Chunked CSV writing must emit the header exactly once.
func TestCSVReportWriterHeaderOnceAcrossChunks(t *testing.T) {
	var buf bytes.Buffer
	cw := newCSVReportWriter(&buf, time.UTC)
	if err := cw.writeHeader(); err != nil {
		t.Fatalf("writeHeader: %v", err)
	}
	row := func(id int64) EnrollmentReportRow {
		return EnrollmentReportRow{EnrollmentID: id, UserName: "Peserta", EnrolledAt: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)}
	}
	for _, chunk := range [][]EnrollmentReportRow{{row(1), row(2)}, {row(3)}, {}} {
		if err := cw.writeRows(chunk); err != nil {
			t.Fatalf("writeRows: %v", err)
		}
	}
	if err := cw.flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	out := buf.String()
	if n := strings.Count(out, "ID Enrollment"); n != 1 {
		t.Fatalf("header appears %d times, want 1:\n%s", n, out)
	}
	if n := strings.Count(strings.TrimSpace(out), "\n"); n != 3 {
		t.Fatalf("CSV has %d line breaks, want 3 (header + 3 rows):\n%s", n, out)
	}
}

func TestRedactAuditMetadataAndMaskIP(t *testing.T) {
	out := redactAuditMetadata(`{"email":"a@b.c","full_name":"X","review_notes":"n","reason":"r","filename":"f.pdf","user_id":7}`)
	for _, banned := range []string{"a@b.c", "full_name", "review_notes", "reason", "filename"} {
		if strings.Contains(out, banned) {
			t.Fatalf("redacted metadata still contains %q: %s", banned, out)
		}
	}
	if !strings.Contains(out, `"user_id":7`) {
		t.Fatalf("non-PII key lost: %s", out)
	}
	if got := maskIPAddress("203.0.113.9"); got != "203.0.113.x" {
		t.Fatalf("maskIPAddress = %q", got)
	}
}

func TestGetSiteBrandingFallsBackOnDBError(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://postgres@127.0.0.1:1/inpartner_lms_test")
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	pool.Close()
	svc := &Service{pool: pool}
	brand := svc.GetSiteBranding(context.Background())
	if brand.AppName == "" || brand.OrgName == "" {
		t.Fatalf("expected default branding, got %+v", brand)
	}
	if svc.brandingExpiry.After(time.Now().Add(10 * time.Second)) {
		t.Fatalf("fallback must be negative-cached briefly, expiry %v", svc.brandingExpiry)
	}
}

func TestUpdateSettingsLengthLimits(t *testing.T) {
	svc := &Service{}
	err := svc.UpdateSettings(context.Background(), 1, map[string]string{
		"org_name": strings.Repeat("a", 151),
	}, "127.0.0.1", "")
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("overlong org_name err = %v, want ErrValidation", err)
	}
	err = svc.UpdateSettings(context.Background(), 1, map[string]string{
		"app_name": "Baris\nBaru",
	}, "127.0.0.1", "")
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("newline app_name err = %v, want ErrValidation", err)
	}
}

func TestNormalizeEnrollStatusRejectsUnknown(t *testing.T) {
	if _, err := normalizeEnrollStatus("bogus"); !errors.Is(err, ErrValidation) {
		t.Fatalf("unknown status err = %v, want ErrValidation (not widened to all)", err)
	}
	if got, err := normalizeEnrollStatus(""); err != nil || got != "all" {
		t.Fatalf("empty status = %q, %v; want all", got, err)
	}
}
