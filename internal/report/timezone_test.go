package report

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestReportTimezone_JakartaVsUTC(t *testing.T) {
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	// 17:30 UTC on 31 Dec is 00:30 on 1 Jan in Jakarta.
	enrolled := time.Date(2026, time.December, 31, 17, 30, 0, 0, time.UTC)
	rows := []EnrollmentReportRow{{EnrollmentID: 1, UserName: "Uji", EnrolledAt: enrolled}}

	var buf bytes.Buffer
	if err := WriteReportCSVIn(&buf, rows, jakarta); err != nil {
		t.Fatalf("WriteReportCSVIn Jakarta: %v", err)
	}
	if !strings.Contains(buf.String(), "2027-01-01 00:30") {
		t.Fatalf("expected Jakarta timestamp in CSV:\n%s", buf.String())
	}
	buf.Reset()
	if err := WriteReportCSVIn(&buf, rows, time.UTC); err != nil {
		t.Fatalf("WriteReportCSVIn UTC: %v", err)
	}
	if !strings.Contains(buf.String(), "2026-12-31 17:30") {
		t.Fatalf("expected UTC timestamp in CSV:\n%s", buf.String())
	}

	svc := &Service{loc: jakarta}
	from, to, err := svc.parseDateRangeValidated("2026-12-20", "2026-12-20")
	if err != nil {
		t.Fatalf("parseDateRangeValidated: %v", err)
	}
	if from == nil || to == nil {
		t.Fatal("expected parsed date range")
	}
	// Jakarta midnight 20 Dec is 17:00 UTC on 19 Dec; range is [from, to).
	if want := time.Date(2026, time.December, 19, 17, 0, 0, 0, time.UTC); !from.Equal(want) {
		t.Fatalf("from = %v, want instant %v", from, want)
	}
	if want := time.Date(2026, time.December, 20, 17, 0, 0, 0, time.UTC); !to.Equal(want) {
		t.Fatalf("to = %v, want instant %v", to, want)
	}
}
