package certificate

import (
	"bytes"
	"net/http"
	"regexp"
	"strconv"
	"strings"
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
		VerifyURL:         "https://lms.inpartner.co.id/verify/0123456789abcdef0123456789abcdef",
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

func TestGenerateCertificatePDFFallbackVerifyURL(t *testing.T) {
	pdfBytes, err := GenerateCertificatePDF(PDFData{
		OrgName:           "PT Inpartner Optima Integra",
		CertificateNumber: "INP/CERT/2026/00002",
		RecipientName:     "Budi Santoso",
		CourseTitle:       "Dasar Manajemen Risiko",
		IssuedAt:          time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC),
		VerifyURL:         "",
	})
	if err != nil {
		t.Fatalf("GenerateCertificatePDF fallback: %v", err)
	}
	if !bytes.Contains(pdfBytes, []byte("https://lms.inpartner.co.id/verify")) {
		t.Fatalf("expected fallback verify URL https://lms.inpartner.co.id/verify in PDF stream")
	}
	if bytes.Contains(pdfBytes, []byte("lms.inpartner.id")) {
		t.Fatalf("unexpected legacy domain lms.inpartner.id in PDF stream")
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

func TestPDFMetricsAndLongTextFit(t *testing.T) {
	narrow := measurePDFWidth("F1", 12, "iiiiii")
	wide := measurePDFWidth("F1", 12, "WWWWWW")
	if narrow >= wide {
		t.Fatalf("expected proportional widths (iiiiii=%.2f < WWWWWW=%.2f)", narrow, wide)
	}

	// Escaping parentheses for PDF syntax must not change measured glyph width.
	plain := measurePDFWidth("F2", 18, "MEAL")
	withParens := measurePDFWidth("F2", 18, "(MEAL)")
	if withParens-plain > 14 {
		t.Fatalf("parentheses width unexpectedly large: plain=%.2f parens=%.2f", plain, withParens)
	}

	pdfBytes, err := GenerateCertificatePDF(PDFData{
		OrgName:           "PT Inpartner Optima Integra Indonesia Division Nusantara Raya",
		CertificateNumber: "INP/CERT/2026/00099",
		RecipientName:     "Prof. Dr. Ir. Muhammad Hendrawan Kusumaatmadja S.Kom., M.Sc., Ph.D.",
		RecipientOrg:      "Direktorat Jenderal Pengembangan SDM Teknologi Informasi dan Transformasi Digital",
		CourseTitle:       "Program Sertifikasi Komprehensif Manajemen Keamanan Informasi, Tata Kelola Data, dan Audit Sistem Berbasis Standar Internasional",
		IssuedAt:          time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC),
		SignatoryName:     "Direktur Utama PT Inpartner Optima Integra",
		SignatoryTitle:    "Direktur Eksekutif",
		VerifyURL:         "https://lms.inpartner.co.id/verify/0123456789abcdef0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatalf("GenerateCertificatePDF long text: %v", err)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-1.4")) {
		t.Fatal("expected valid PDF header")
	}

	reTd := regexp.MustCompile(`([0-9]+\.[0-9]+) [0-9]+\.[0-9]+ Td`)
	for _, match := range reTd.FindAllSubmatch(pdfBytes, -1) {
		x, err := strconv.ParseFloat(string(match[1]), 64)
		if err != nil {
			t.Fatalf("parse Td x: %v", err)
		}
		if x < contentMarginX {
			t.Fatalf("expected x coordinate >= %.2f, got %.2f", contentMarginX, x)
		}
	}
}

func TestPDFNonASCIIAndDiacritics(t *testing.T) {
	// 1. NFD combining diacritics normalize to WinAnsi bytes and escape cleanly as octal in PDF stream.
	winNFD := toWinAnsi("Jose\u0301 Marti\u0301nez")
	if strings.Contains(winNFD, "?") {
		t.Fatalf("unexpected '?' in normalized NFD text: %q", winNFD)
	}
	escaped := escapePDFBytes(winNFD)
	if !strings.Contains(escaped, `\351`) || !strings.Contains(escaped, `\355`) {
		t.Fatalf("expected octal escapes \\351 and \\355 for é/í, got %q", escaped)
	}

	// 2. Latin Extended characters transliterate cleanly to ASCII without '?'.
	if got := toWinAnsi("Đorđević Łukasz Aydın Sūrya"); got != "Dordevic Lukasz Aydin Surya" {
		t.Fatalf("transliteration = %q, want %q", got, "Dordevic Lukasz Aydin Surya")
	}

	// 3. Zero-width invisible characters are stripped without '?'.
	if got := toWinAnsi("Siti\u200B Rahma\uFEFFwati"); got != "Siti Rahmawati" {
		t.Fatalf("zero-width strip = %q, want %q", got, "Siti Rahmawati")
	}

	// 4. Proportional high-byte WinAnsi widths are respected.
	narrowAccented := measurePDFWidth("F1", 12, toWinAnsi("íííí"))
	wideAccented := measurePDFWidth("F1", 12, toWinAnsi("ÆÆÆÆ"))
	if narrowAccented >= wideAccented {
		t.Fatalf("expected WinAnsi íííí (%.2f) < ÆÆÆÆ (%.2f)", narrowAccented, wideAccented)
	}

	// 5. Full PDF generation with accented recipient, org, and course title produces valid PDF.
	pdfBytes, err := GenerateCertificatePDF(PDFData{
		OrgName:           "PT Inpartner Optima Integra — Divisi Café & Energía",
		CertificateNumber: "INP/CERT/2026/00105",
		RecipientName:     "José\u200B María Đorđević-Łukasz",
		RecipientOrg:      "Aydın Teknoloji & Sūrya Mandiri",
		CourseTitle:       "Pelatihan Manajemen Risiko, Evaluasi Nestlé & Analisis Data Lanjutan",
		IssuedAt:          time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC),
		SignatoryName:     "Direktur Utama PT Inpartner Optima Integra",
		SignatoryTitle:    "Direktur",
		VerifyURL:         "https://lms.inpartner.co.id/verify/0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatalf("GenerateCertificatePDF accented: %v", err)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-1.4")) || !bytes.Contains(pdfBytes, []byte("%%EOF")) {
		t.Fatal("expected valid PDF 1.4 header and trailer")
	}
	if ct := http.DetectContentType(pdfBytes); ct != "application/pdf" {
		t.Fatalf("expected application/pdf, got %q", ct)
	}

	reTd := regexp.MustCompile(`([0-9]+\.[0-9]+) [0-9]+\.[0-9]+ Td`)
	for _, match := range reTd.FindAllSubmatch(pdfBytes, -1) {
		x, err := strconv.ParseFloat(string(match[1]), 64)
		if err != nil {
			t.Fatalf("parse Td x: %v", err)
		}
		if x < contentMarginX {
			t.Fatalf("expected x coordinate >= %.2f, got %.2f", contentMarginX, x)
		}
	}
}
