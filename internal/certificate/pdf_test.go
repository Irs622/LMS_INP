package certificate

import (
	"bytes"
	"net/http"
	"testing"
	"time"
)

func TestFormatCertificateNumberAndDateID(t *testing.T) {
	if got := FormatCertificateNumber("INP/CERT", 2026, 7); got != "INP/CERT/2026/00007" {
		t.Fatalf("FormatCertificateNumber = %q, want INP/CERT/2026/00007", got)
	}
	if got := FormatCertificateNumber("CUSTOM/", 2027, 123); got != "CUSTOM/2027/00123" {
		t.Fatalf("FormatCertificateNumber trimmed = %q", got)
	}

	dt := time.Date(2026, time.December, 18, 10, 0, 0, 0, time.Local)
	if got := FormatDateID(dt); got != "18 Desember 2026" {
		t.Fatalf("FormatDateID = %q, want 18 Desember 2026", got)
	}
}

func TestGenerateCertificatePDF(t *testing.T) {
	pdfBytes, err := GenerateCertificatePDF(PDFData{
		OrgName:           "PT Inpartner Optima Integra",
		CertificateNumber: "INP/CERT/2026/00001",
		RecipientName:     "Siti Rahmawati",
		RecipientOrg:      "PT Mitra Nusantara",
		CourseTitle:       "Monitoring, Evaluation, Accountability, and Learning (MEAL)",
		IssuedAt:          time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC),
		SignatoryName:     "Direktur PT Inpartner Optima Integra",
		SignatoryTitle:    "Direktur",
		VerifyURL:         "https://lms.inpartner.id/verify/0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatalf("GenerateCertificatePDF: %v", err)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-1.4")) {
		t.Fatalf("expected %%PDF-1.4 header")
	}
	if !bytes.Contains(pdfBytes, []byte("%%EOF")) {
		t.Fatalf("expected %%EOF trailer")
	}
	if ct := http.DetectContentType(pdfBytes); ct != "application/pdf" {
		t.Fatalf("expected application/pdf from DetectContentType, got %q", ct)
	}
	if !bytes.Contains(pdfBytes, []byte("Siti Rahmawati")) || !bytes.Contains(pdfBytes, []byte("INP/CERT/2026/00001")) {
		t.Fatalf("expected recipient and certificate number inside PDF stream")
	}
}

func TestSanitizeCertFilename(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"INP/CERT/2026/00001", "INP-CERT-2026-00001"},
		{`..//bad"name\test`, "bad-name-test"},
		{"///...", "sertifikat"},
		{"", "sertifikat"},
	}
	for _, tc := range cases {
		if got := sanitizeCertFilename(tc.in); got != tc.want {
			t.Fatalf("sanitizeCertFilename(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
