package certificate

import (
	"testing"
	"time"
)

func TestPDFIssuedDate_UsesApplicationTimezone(t *testing.T) {
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	// 17:30 UTC on 31 Dec is already 00:30 on 1 Jan in Jakarta.
	issued := time.Date(2026, time.December, 31, 17, 30, 0, 0, time.UTC)
	if got := FormatDateID(pdfIssuedDate(issued, jakarta)); got != "1 Januari 2027" {
		t.Fatalf("FormatDateID(pdfIssuedDate) = %q, want 1 Januari 2027", got)
	}
	// Same instant evaluated in UTC stays in the old year.
	if got := FormatDateID(pdfIssuedDate(issued, time.UTC)); got != "31 Desember 2026" {
		t.Fatalf("FormatDateID(pdfIssuedDate UTC) = %q, want 31 Desember 2026", got)
	}
}
