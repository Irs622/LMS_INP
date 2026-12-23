package web

import (
	"testing"
	"time"
)

func TestDateIDUsesIndonesianMonths(t *testing.T) {
	for month, want := range map[time.Month]string{
		time.May: "05 Mei 2026", time.August: "05 Agu 2026",
		time.October: "05 Okt 2026", time.December: "05 Des 2026",
	} {
		at := time.Date(2026, month, 5, 9, 7, 0, 0, time.Local)
		if got := DateID(at); got != want {
			t.Errorf("DateID = %q, want %q", got, want)
		}
		if got := DateTimeID(at.UTC()); got != want+" 09:07" {
			t.Errorf("DateTimeID = %q, want %q", got, want+" 09:07")
		}
	}
}

func TestManagePagesKeepSidebarContext(t *testing.T) {
	for _, tc := range []struct {
		path, target string
		want         bool
	}{
		{"/manage/courses/5/curriculum", "/admin/courses", true},
		{"/manage/courses/5/curriculum", "/instructor", true},
		{"/manage/assessments/5/edit", "/admin/courses", true},
		{"/instructor/courses/5/report", "/admin/courses", true},
		{"/manage/schedules/5/attendance", "/admin/schedules", true},
		{"/manage/schedules/5/attendance", "/admin/courses", false},
		{"/admin/users", "/admin/courses", false},
	} {
		if got := isSidebarLinkActive(tc.path, tc.target); got != tc.want {
			t.Errorf("isSidebarLinkActive(%q, %q) = %v", tc.path, tc.target, got)
		}
	}
}
