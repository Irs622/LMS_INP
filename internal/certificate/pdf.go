package certificate

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"
)

const (
	pageWidth  = 841.89
	pageHeight = 595.28
)

var indonesianMonths = [...]string{
	"",
	"Januari", "Februari", "Maret", "April", "Mei", "Juni",
	"Juli", "Agustus", "September", "Oktober", "November", "Desember",
}

// PDFData holds immutable snapshot fields rendered onto a certificate PDF.
type PDFData struct {
	OrgName           string
	CertificateNumber string
	RecipientName     string
	RecipientOrg      string
	CourseTitle       string
	IssuedAt          time.Time
	SignatoryName     string
	SignatoryTitle    string
	VerifyURL         string
}

// FormatCertificateNumber formats <PREFIX>/<YYYY>/<00001>.
func FormatCertificateNumber(prefix string, year, seq int) string {
	cleanPrefix := strings.TrimRight(strings.TrimSpace(prefix), "/")
	if cleanPrefix == "" {
		cleanPrefix = "INP/CERT"
	}
	return fmt.Sprintf("%s/%04d/%05d", cleanPrefix, year, seq)
}

// FormatDateID formats a timestamp into Indonesian date format (e.g. "18 Desember 2026").
func FormatDateID(t time.Time) string {
	local := t.In(time.Local)
	m := int(local.Month())
	monthName := "Januari"
	if m >= 1 && m <= 12 {
		monthName = indonesianMonths[m]
	}
	return fmt.Sprintf("%d %s %04d", local.Day(), monthName, local.Year())
}

// GenerateCertificatePDF builds an A4 Landscape PDF 1.4 document with vector borders and a verification QR code.
func GenerateCertificatePDF(data PDFData) ([]byte, error) {
	if strings.TrimSpace(data.RecipientName) == "" || strings.TrimSpace(data.CourseTitle) == "" || strings.TrimSpace(data.CertificateNumber) == "" {
		return nil, errors.New("certificate PDF data incomplete")
	}

	orgName := strings.TrimSpace(data.OrgName)
	if orgName == "" {
		orgName = "PT Inpartner Optima Integra"
	}
	signatoryName := strings.TrimSpace(data.SignatoryName)
	if signatoryName == "" {
		signatoryName = "Direktur PT Inpartner Optima Integra"
	}
	signatoryTitle := strings.TrimSpace(data.SignatoryTitle)
	if signatoryTitle == "" {
		signatoryTitle = "Direktur"
	}
	verifyURL := strings.TrimSpace(data.VerifyURL)
	if verifyURL == "" {
		verifyURL = "https://lms.inpartner.id/verify"
	}

	qr, err := qrcode.New(verifyURL, qrcode.Medium)
	if err != nil {
		return nil, fmt.Errorf("generate QR matrix: %w", err)
	}
	bitmap := qr.Bitmap()

	var cs bytes.Buffer
	// Light warm background & double corporate border (navy + gold accent).
	cs.WriteString("q\n")
	cs.WriteString("0.99 0.99 0.98 rg\n0 0 841.89 595.28 re f\n")
	cs.WriteString("0.09 0.21 0.38 RG 3 w\n26 26 789.89 543.28 re S\n")
	cs.WriteString("0.76 0.60 0.22 RG 1.2 w\n36 36 769.89 523.28 re S\n")

	// Top decorative navy header bar.
	cs.WriteString("0.09 0.21 0.38 rg\n36 515 769.89 44.28 re f\n")
	writeCenteredText(&cs, "F2", 14, 1.0, 1.0, 1.0, 532, strings.ToUpper(orgName))

	// Title & Certificate Number.
	writeCenteredText(&cs, "F2", 28, 0.09, 0.21, 0.38, 456, "SERTIFIKAT PENYELESAIAN")
	writeCenteredText(&cs, "F1", 11, 0.35, 0.38, 0.44, 434, "Nomor: "+data.CertificateNumber)

	// Accent divider.
	cs.WriteString("0.76 0.60 0.22 RG 1.5 w\n310 420 m 531.89 420 l S\n")

	// Recipient block.
	writeCenteredText(&cs, "F1", 13, 0.28, 0.30, 0.35, 386, "Diberikan kepada:")
	nameFont := 26.0
	if len(data.RecipientName) > 32 {
		nameFont = 21.0
	}
	writeCenteredText(&cs, "F2", nameFont, 0.06, 0.12, 0.24, 350, data.RecipientName)
	if strings.TrimSpace(data.RecipientOrg) != "" {
		writeCenteredText(&cs, "F1", 12, 0.35, 0.38, 0.44, 328, data.RecipientOrg)
	}

	// Course block.
	writeCenteredText(&cs, "F1", 13, 0.28, 0.30, 0.35, 292, "Telah berhasil menyelesaikan seluruh persyaratan program pelatihan:")
	courseLines := wrapText(data.CourseTitle, 52)
	if len(courseLines) > 3 {
		courseLines = courseLines[:3]
	}
	courseY := 260.0
	for _, line := range courseLines {
		writeCenteredText(&cs, "F2", 18, 0.09, 0.21, 0.38, courseY, line)
		courseY -= 24
	}

	// Issued date.
	issuedStr := "Diterbitkan pada " + FormatDateID(data.IssuedAt)
	writeCenteredText(&cs, "F1", 11, 0.30, 0.33, 0.38, 178, issuedStr)

	// Signatory block (bottom-left).
	cs.WriteString("0.20 0.24 0.30 RG 0.8 w\n74 102 m 290 102 l S\n")
	writeText(&cs, "F2", 12, 0.09, 0.21, 0.38, 74, 84, signatoryName)
	writeText(&cs, "F1", 10, 0.35, 0.38, 0.44, 74, 68, signatoryTitle)

	// Vector QR Code (bottom-right).
	qrSize := 92.0
	qrX := 684.0
	qrY := 68.0
	cs.WriteString("1 1 1 rg\n")
	fmt.Fprintf(&cs, "%.2f %.2f %.2f %.2f re f\n", qrX-4, qrY-4, qrSize+8, qrSize+8)
	if n := len(bitmap); n > 0 {
		cell := qrSize / float64(n)
		cs.WriteString("0.06 0.12 0.24 rg\n")
		for rIdx, row := range bitmap {
			for cIdx, black := range row {
				if !black {
					continue
				}
				x := qrX + float64(cIdx)*cell
				y := qrY + qrSize - float64(rIdx+1)*cell
				fmt.Fprintf(&cs, "%.2f %.2f %.2f %.2f re f\n", x, y, cell+0.05, cell+0.05)
			}
		}
	}
	writeText(&cs, "F1", 8, 0.35, 0.38, 0.44, 684, 54, "Pindai QR untuk verifikasi")
	writeText(&cs, "F1", 7.5, 0.45, 0.48, 0.54, 74, 44, "Verifikasi online: "+verifyURL)

	cs.WriteString("Q\n")
	streamBytes := cs.Bytes()

	// Assemble valid PDF 1.4 object graph with exact xref byte offsets.
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n%\xE2\xE3\xCF\xD3\n")

	offsets := make([]int, 7)
	writeObj := func(id int, body string) {
		offsets[id] = pdf.Len()
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", id, body)
	}

	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	writeObj(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	writeObj(3, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.2f %.2f] /Resources << /Font << /F1 4 0 R /F2 5 0 R >> >> /Contents 6 0 R >>", pageWidth, pageHeight))
	writeObj(4, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	writeObj(5, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold /Encoding /WinAnsiEncoding >>")

	offsets[6] = pdf.Len()
	fmt.Fprintf(&pdf, "6 0 obj\n<< /Length %d >>\nstream\n", len(streamBytes))
	pdf.Write(streamBytes)
	pdf.WriteString("\nendstream\nendobj\n")

	xrefOffset := pdf.Len()
	pdf.WriteString("xref\n0 7\n")
	pdf.WriteString("0000000000 65535 f \n")
	for id := 1; id <= 6; id++ {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offsets[id])
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size 7 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOffset)

	return pdf.Bytes(), nil
}

func writeText(buf *bytes.Buffer, font string, size, r, g, b, x, y float64, text string) {
	safe := escapePDFString(text)
	fmt.Fprintf(buf, "BT /%s %.2f Tf %.3f %.3f %.3f rg %.2f %.2f Td (%s) Tj ET\n", font, size, r, g, b, x, y, safe)
}

func writeCenteredText(buf *bytes.Buffer, font string, size, r, g, b, y float64, text string) {
	safe := escapePDFString(text)
	// Approximate average glyph width for Helvetica (~0.52 * fontSize) to center cleanly on A4 landscape.
	widthFactor := 0.50
	if font == "F2" {
		widthFactor = 0.54
	}
	estWidth := float64(len(safe)) * size * widthFactor
	x := (pageWidth - estWidth) / 2
	if x < 54 {
		x = 54
	}
	writeText(buf, font, size, r, g, b, x, y, text)
}

func wrapText(s string, maxChars int) []string {
	words := strings.Fields(strings.TrimSpace(s))
	if len(words) == 0 {
		return nil
	}
	var lines []string
	cur := words[0]
	for _, w := range words[1:] {
		if len(cur)+1+len(w) <= maxChars {
			cur += " " + w
		} else {
			lines = append(lines, cur)
			cur = w
		}
	}
	lines = append(lines, cur)
	return lines
}

func escapePDFString(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '(', ')', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '–', '—':
			b.WriteByte('-')
		case '’', '‘':
			b.WriteByte('\'')
		case '“', '”':
			b.WriteByte('"')
		default:
			if r >= 32 && r <= 126 {
				b.WriteRune(r)
			} else if r >= 160 && r <= 255 {
				b.WriteByte(byte(r))
			} else if r == '\n' || r == '\r' || r == '\t' {
				b.WriteByte(' ')
			} else {
				b.WriteByte('?')
			}
		}
	}
	return b.String()
}
