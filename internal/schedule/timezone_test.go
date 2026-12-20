package schedule

import (
	"testing"
	"time"
)

func TestParseDateTimeLocal_ApplicationTimezone(t *testing.T) {
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	// A 09:00 schedule entered in Jakarta is 02:00 UTC, on any host.
	got, err := parseDateTimeLocal("2026-12-20T09:00", jakarta)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := time.Date(2026, time.December, 20, 2, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("parseDateTimeLocal Jakarta = %v, want instant %v", got, want)
	}
	gotUTC, err := parseDateTimeLocal("2026-12-20T09:00", time.UTC)
	if err != nil {
		t.Fatalf("parse UTC: %v", err)
	}
	if gotUTC.Hour() != 9 || gotUTC.Location() != time.UTC {
		t.Fatalf("parseDateTimeLocal UTC = %v, want 09:00 UTC", gotUTC)
	}
}
