package report

import (
	"net/http/httptest"
	"testing"
)

// The course dropdown sends course_id=0 for "Semua Kursus". Rejecting it
// broke the filter, the pager and the CSV export of the whole report.
func TestReadReportFilterCourseID(t *testing.T) {
	for query, want := range map[string]int64{"": 0, "?course_id=": 0, "?course_id=0": 0, "?course_id=7": 7} {
		f, err := readReportFilter(httptest.NewRequest("GET", "/admin/reports"+query, nil))
		if err != nil || f.CourseID != want {
			t.Errorf("%q: got course %d, err %v; want %d", query, f.CourseID, err, want)
		}
	}
	for _, query := range []string{"?course_id=-1", "?course_id=abc"} {
		if _, err := readReportFilter(httptest.NewRequest("GET", "/admin/reports"+query, nil)); err == nil {
			t.Errorf("%q: expected an error", query)
		}
	}
}

func TestEnrollmentStatusTextCoversEveryStatus(t *testing.T) {
	for status, want := range map[string]string{"active": "Aktif", "completed": "Selesai", "dropped": "Dibatalkan"} {
		if got := enrollmentStatusText(status); got != want {
			t.Errorf("enrollmentStatusText(%q) = %q, want %q", status, got, want)
		}
	}
}
