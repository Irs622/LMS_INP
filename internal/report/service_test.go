package report

import (
	"bytes"
	"strings"
	"testing"
	"time"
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
	if err := WriteReportCSV(&buf, rows); err != nil {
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
