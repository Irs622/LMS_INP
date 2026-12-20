package certificate

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/skip2/go-qrcode"
	"golang.org/x/text/unicode/norm"
)

const (
	pageWidth         = 841.89
	pageHeight        = 595.28
	contentMarginX    = 54.0
	maxPrintableWidth = pageWidth - 2*contentMarginX
)

// Standard Adobe Type 1 Helvetica (F1) and Helvetica-Bold (F2) character widths (1/1000 em) for ASCII 32..126.
var helveticaWidths = [95]int{
	278, 278, 355, 556, 556, 889, 667, 191, 333, 333, 389, 584, 278, 333, 278, 278,
	556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 278, 278, 584, 584, 584, 556,
	1015, 667, 667, 722, 722, 667, 611, 778, 722, 278, 500, 667, 556, 833, 722, 778,
	667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 278, 278, 278, 469, 556,
	333, 556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833, 556, 556,
	556, 556, 333, 500, 278, 556, 500, 722, 500, 500, 500, 334, 260, 334, 584,
}

var helveticaBoldWidths = [95]int{
	278, 333, 474, 556, 556, 889, 722, 238, 333, 333, 389, 584, 278, 333, 278, 278,
	556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 333, 333, 584, 584, 584, 611,
	975, 722, 722, 722, 722, 667, 611, 778, 722, 278, 556, 722, 611, 833, 722, 778,
	667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 333, 278, 333, 584, 556,
	333, 556, 611, 556, 611, 556, 333, 611, 611, 278, 278, 556, 278, 889, 611, 611,
	611, 611, 389, 556, 333, 611, 556, 778, 556, 556, 500, 389, 280, 389, 584,
}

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
		verifyURL = "https://lms.inpartner.co.id/verify"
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
	orgHeader := strings.ToUpper(orgName)
	orgFont := fitFontSize("F2", 14, 9, maxPrintableWidth, orgHeader)
	writeCenteredText(&cs, "F2", orgFont, 1.0, 1.0, 1.0, 532, orgHeader)

	// Title & Certificate Number.
	writeCenteredText(&cs, "F2", 28, 0.09, 0.21, 0.38, 456, "SERTIFIKAT PENYELESAIAN")
	certNumFont := fitFontSize("F1", 11, 8.5, maxPrintableWidth, "Nomor: "+data.CertificateNumber)
	writeCenteredText(&cs, "F1", certNumFont, 0.35, 0.38, 0.44, 434, "Nomor: "+data.CertificateNumber)

	// Accent divider.
	cs.WriteString("0.76 0.60 0.22 RG 1.5 w\n310 420 m 531.89 420 l S\n")

	// Recipient block.
	writeCenteredText(&cs, "F1", 13, 0.28, 0.30, 0.35, 386, "Diberikan kepada:")
	nameFont := fitFontSize("F2", 26, 14, maxPrintableWidth, data.RecipientName)
	writeCenteredText(&cs, "F2", nameFont, 0.06, 0.12, 0.24, 350, data.RecipientName)
	if strings.TrimSpace(data.RecipientOrg) != "" {
		orgSubFont := fitFontSize("F1", 12, 8.5, maxPrintableWidth, data.RecipientOrg)
		writeCenteredText(&cs, "F1", orgSubFont, 0.35, 0.38, 0.44, 328, data.RecipientOrg)
	}

	// Course block.
	writeCenteredText(&cs, "F1", 13, 0.28, 0.30, 0.35, 292, "Telah berhasil menyelesaikan seluruh persyaratan program pelatihan:")
	courseFont := 18.0
	courseLines := wrapTextByWidth("F2", courseFont, maxPrintableWidth, data.CourseTitle)
	if len(courseLines) > 3 {
		courseFont = 14.5
		courseLines = wrapTextByWidth("F2", courseFont, maxPrintableWidth, data.CourseTitle)
	}
	if len(courseLines) > 3 {
		courseLines = courseLines[:3]
	}
	courseY := 260.0
	for _, line := range courseLines {
		lineFont := fitFontSize("F2", courseFont, 11, maxPrintableWidth, line)
		writeCenteredText(&cs, "F2", lineFont, 0.09, 0.21, 0.38, courseY, line)
		courseY -= 24
	}

	// Issued date.
	issuedStr := "Diterbitkan pada " + FormatDateID(data.IssuedAt)
	writeCenteredText(&cs, "F1", 11, 0.30, 0.33, 0.38, 178, issuedStr)

	// Signatory block (bottom-left).
	cs.WriteString("0.20 0.24 0.30 RG 0.8 w\n74 102 m 290 102 l S\n")
	sigNameFont := fitFontSize("F2", 12, 8.5, 360, signatoryName)
	sigTitleFont := fitFontSize("F1", 10, 8, 360, signatoryTitle)
	writeText(&cs, "F2", sigNameFont, 0.09, 0.21, 0.38, 74, 84, signatoryName)
	writeText(&cs, "F1", sigTitleFont, 0.35, 0.38, 0.44, 74, 68, signatoryTitle)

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
	verifyLine := "Verifikasi online: " + verifyURL
	verifyFont := fitFontSize("F1", 7.5, 5.5, 590, verifyLine)
	writeText(&cs, "F1", verifyFont, 0.45, 0.48, 0.54, 74, 44, verifyLine)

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
	safe := escapePDFBytes(toWinAnsi(text))
	fmt.Fprintf(buf, "BT /%s %.2f Tf %.3f %.3f %.3f rg %.2f %.2f Td (%s) Tj ET\n", font, size, r, g, b, x, y, safe)
}

func writeCenteredText(buf *bytes.Buffer, font string, size, r, g, b, y float64, text string) {
	winAnsi := toWinAnsi(text)
	estWidth := measurePDFWidth(font, size, winAnsi)
	x := (pageWidth - estWidth) / 2
	if x < contentMarginX {
		x = contentMarginX
	}
	fmt.Fprintf(buf, "BT /%s %.2f Tf %.3f %.3f %.3f rg %.2f %.2f Td (%s) Tj ET\n", font, size, r, g, b, x, y, escapePDFBytes(winAnsi))
}

// WinAnsi 128..255 widths for Helvetica (F1) and Helvetica-Bold (F2) in 1/1000 em.
var helveticaWinAnsiHighWidths = map[byte]int{
	0x80: 556, 0x82: 222, 0x83: 556, 0x84: 333, 0x85: 1000, 0x86: 556, 0x87: 556, 0x88: 333,
	0x89: 1000, 0x8A: 667, 0x8B: 333, 0x8C: 1000, 0x8E: 611,
	0x91: 222, 0x92: 222, 0x93: 333, 0x94: 333, 0x95: 350, 0x96: 556, 0x97: 1000, 0x98: 333,
	0x99: 1000, 0x9A: 500, 0x9B: 333, 0x9C: 944, 0x9E: 500, 0x9F: 667,
	0xA0: 278, 0xA1: 333, 0xA2: 556, 0xA3: 556, 0xA4: 556, 0xA5: 556, 0xA6: 260, 0xA7: 556,
	0xA8: 333, 0xA9: 737, 0xAA: 370, 0xAB: 556, 0xAC: 584, 0xAD: 333, 0xAE: 737, 0xAF: 333,
	0xB0: 400, 0xB1: 584, 0xB2: 333, 0xB3: 333, 0xB4: 333, 0xB5: 556, 0xB6: 537, 0xB7: 278,
	0xB8: 333, 0xB9: 333, 0xBA: 365, 0xBB: 556, 0xBC: 834, 0xBD: 834, 0xBE: 834, 0xBF: 611,
	0xC0: 667, 0xC1: 667, 0xC2: 667, 0xC3: 667, 0xC4: 667, 0xC5: 667, 0xC6: 1000, 0xC7: 722,
	0xC8: 667, 0xC9: 667, 0xCA: 667, 0xCB: 667, 0xCC: 278, 0xCD: 278, 0xCE: 278, 0xCF: 278,
	0xD0: 722, 0xD1: 722, 0xD2: 778, 0xD3: 778, 0xD4: 778, 0xD5: 778, 0xD6: 778, 0xD7: 584,
	0xD8: 778, 0xD9: 722, 0xDA: 722, 0xDB: 722, 0xDC: 722, 0xDD: 667, 0xDE: 667, 0xDF: 611,
	0xE0: 556, 0xE1: 556, 0xE2: 556, 0xE3: 556, 0xE4: 556, 0xE5: 556, 0xE6: 889, 0xE7: 500,
	0xE8: 556, 0xE9: 556, 0xEA: 556, 0xEB: 556, 0xEC: 278, 0xED: 278, 0xEE: 278, 0xEF: 278,
	0xF0: 556, 0xF1: 556, 0xF2: 556, 0xF3: 556, 0xF4: 556, 0xF5: 556, 0xF6: 556, 0xF7: 584,
	0xF8: 611, 0xF9: 556, 0xFA: 556, 0xFB: 556, 0xFC: 556, 0xFD: 500, 0xFE: 556, 0xFF: 500,
}

var helveticaBoldWinAnsiHighWidths = map[byte]int{
	0x80: 556, 0x82: 278, 0x83: 556, 0x84: 500, 0x85: 1000, 0x86: 556, 0x87: 556, 0x88: 333,
	0x89: 1000, 0x8A: 667, 0x8B: 333, 0x8C: 1000, 0x8E: 611,
	0x91: 278, 0x92: 278, 0x93: 500, 0x94: 500, 0x95: 350, 0x96: 556, 0x97: 1000, 0x98: 333,
	0x99: 1000, 0x9A: 556, 0x9B: 333, 0x9C: 944, 0x9E: 500, 0x9F: 667,
	0xA0: 278, 0xA1: 333, 0xA2: 556, 0xA3: 556, 0xA4: 556, 0xA5: 556, 0xA6: 280, 0xA7: 556,
	0xA8: 333, 0xA9: 737, 0xAA: 370, 0xAB: 556, 0xAC: 584, 0xAD: 333, 0xAE: 737, 0xAF: 333,
	0xB0: 400, 0xB1: 584, 0xB2: 333, 0xB3: 333, 0xB4: 333, 0xB5: 611, 0xB6: 556, 0xB7: 278,
	0xB8: 333, 0xB9: 333, 0xBA: 365, 0xBB: 556, 0xBC: 834, 0xBD: 834, 0xBE: 834, 0xBF: 611,
	0xC0: 722, 0xC1: 722, 0xC2: 722, 0xC3: 722, 0xC4: 722, 0xC5: 722, 0xC6: 1000, 0xC7: 722,
	0xC8: 667, 0xC9: 667, 0xCA: 667, 0xCB: 667, 0xCC: 278, 0xCD: 278, 0xCE: 278, 0xCF: 278,
	0xD0: 722, 0xD1: 722, 0xD2: 778, 0xD3: 778, 0xD4: 778, 0xD5: 778, 0xD6: 778, 0xD7: 584,
	0xD8: 778, 0xD9: 722, 0xDA: 722, 0xDB: 722, 0xDC: 722, 0xDD: 667, 0xDE: 667, 0xDF: 611,
	0xE0: 556, 0xE1: 556, 0xE2: 556, 0xE3: 556, 0xE4: 556, 0xE5: 556, 0xE6: 944, 0xE7: 556,
	0xE8: 556, 0xE9: 556, 0xEA: 556, 0xEB: 556, 0xEC: 278, 0xED: 278, 0xEE: 278, 0xEF: 278,
	0xF0: 611, 0xF1: 611, 0xF2: 611, 0xF3: 611, 0xF4: 611, 0xF5: 611, 0xF6: 611, 0xF7: 584,
	0xF8: 611, 0xF9: 611, 0xFA: 611, 0xFB: 611, 0xFC: 611, 0xFD: 556, 0xFE: 611, 0xFF: 556,
}

func measurePDFWidth(font string, size float64, winAnsi string) float64 {
	widths := &helveticaWidths
	highWidths := helveticaWinAnsiHighWidths
	if font == "F2" {
		widths = &helveticaBoldWidths
		highWidths = helveticaBoldWinAnsiHighWidths
	}
	total := 0
	for i := 0; i < len(winAnsi); i++ {
		b := winAnsi[i]
		if b >= 32 && b <= 126 {
			total += widths[b-32]
		} else if w, ok := highWidths[b]; ok {
			total += w
		} else {
			total += 556
		}
	}
	return float64(total) * size / 1000.0
}

func fitFontSize(font string, maxSize, minSize, maxWidth float64, text string) float64 {
	winAnsi := toWinAnsi(text)
	w := measurePDFWidth(font, maxSize, winAnsi)
	if w <= maxWidth || w <= 0 {
		return maxSize
	}
	scaled := maxSize * (maxWidth / w)
	if scaled < minSize {
		return minSize
	}
	return scaled
}

func wrapTextByWidth(font string, size, maxWidth float64, s string) []string {
	words := strings.Fields(strings.TrimSpace(s))
	if len(words) == 0 {
		return nil
	}
	var lines []string
	cur := words[0]
	for _, w := range words[1:] {
		candidate := cur + " " + w
		if measurePDFWidth(font, size, toWinAnsi(candidate)) <= maxWidth {
			cur = candidate
		} else {
			lines = append(lines, cur)
			cur = w
		}
	}
	lines = append(lines, cur)
	return lines
}

var winAnsiExtendedByte = map[rune]byte{
	'€': 0x80,
	'Š': 0x8A,
	'Œ': 0x8C,
	'Ž': 0x8E,
	'•': 0x95,
	'™': 0x99,
	'š': 0x9A,
	'œ': 0x9C,
	'ž': 0x9E,
	'Ÿ': 0x9F,
}

var latinTransliterations = map[rune]string{
	'đ': "d",
	'Đ': "D",
	'ł': "l",
	'Ł': "L",
	'ı': "i",
	'İ': "I",
	'ŋ': "ng",
	'Ŋ': "NG",
	'ø': "o",
	'Ø': "O",
}

func toWinAnsi(s string) string {
	normalized := norm.NFC.String(s)
	var b strings.Builder
	for _, r := range normalized {
		switch r {
		case '\u200B', '\u200C', '\u200D', '\uFEFF', '\u00AD':
			continue
		case '–', '—':
			b.WriteByte('-')
		case '’', '‘':
			b.WriteByte('\'')
		case '“', '”':
			b.WriteByte('"')
		case '…':
			b.WriteString("...")
		case '\n', '\r', '\t', '\u00A0':
			b.WriteByte(' ')
		default:
			if r >= 32 && r <= 126 {
				b.WriteByte(byte(r))
			} else if r >= 161 && r <= 255 {
				b.WriteByte(byte(r))
			} else if wb, ok := winAnsiExtendedByte[r]; ok {
				b.WriteByte(wb)
			} else if unicode.IsSpace(r) {
				b.WriteByte(' ')
			} else if tr, ok := latinTransliterations[r]; ok {
				b.WriteString(tr)
			} else {
				wrote := false
				for _, dr := range norm.NFD.String(string(r)) {
					if unicode.Is(unicode.Mn, dr) {
						continue
					}
					if dr >= 32 && dr <= 126 {
						b.WriteByte(byte(dr))
						wrote = true
					} else if dr >= 161 && dr <= 255 {
						b.WriteByte(byte(dr))
						wrote = true
					} else if tr, ok := latinTransliterations[dr]; ok {
						b.WriteString(tr)
						wrote = true
					}
				}
				if !wrote {
					b.WriteByte('?')
				}
			}
		}
	}
	return b.String()
}

func escapePDFBytes(winAnsi string) string {
	var b strings.Builder
	for i := 0; i < len(winAnsi); i++ {
		ch := winAnsi[i]
		switch {
		case ch == '(', ch == ')', ch == '\\':
			b.WriteByte('\\')
			b.WriteByte(ch)
		case ch < 32 || ch >= 127:
			fmt.Fprintf(&b, "\\%03o", ch)
		default:
			b.WriteByte(ch)
		}
	}
	return b.String()
}
