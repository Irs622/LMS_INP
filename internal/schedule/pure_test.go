package schedule

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func validScheduleInput() SaveInput {
	return SaveInput{
		CourseID:       1,
		Title:          "  Sesi Pagi  ",
		DeliveryMode:   "online",
		LocationOrLink: " https://example.test/meet ",
		StartsAtStr:    "2026-12-20T09:00",
		EndsAtStr:      "2026-12-20T10:30",
		CapacityStr:    "25",
		Status:         "scheduled",
	}
}

func TestParseAndValidate(t *testing.T) {
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	svc := NewService(nil, jakarta, nil)

	title, loc, startsAt, endsAt, capacity, err := svc.parseAndValidate(validScheduleInput())
	if err != nil {
		t.Fatalf("valid input: %v", err)
	}
	if title != "Sesi Pagi" || loc != "https://example.test/meet" {
		t.Errorf("title/loc = %q/%q, want trimmed", title, loc)
	}
	if !startsAt.Equal(time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)) ||
		!endsAt.Equal(time.Date(2026, 12, 20, 3, 30, 0, 0, time.UTC)) {
		t.Errorf("starts/ends = %v/%v, want 09:00-10:30 Jakarta", startsAt, endsAt)
	}
	if capacity == nil || *capacity != 25 {
		t.Errorf("capacity = %v, want 25", capacity)
	}

	// Empty capacity means uncapped, not zero.
	in := validScheduleInput()
	in.CapacityStr = " "
	if _, _, _, _, capacity, err := svc.parseAndValidate(in); err != nil || capacity != nil {
		t.Errorf("empty capacity: capacity=%v err=%v, want nil/nil", capacity, err)
	}

	invalid := map[string]func(*SaveInput){
		"course not chosen":   func(in *SaveInput) { in.CourseID = 0 },
		"course sentinel":     func(in *SaveInput) { in.CourseID = -1 },
		"instructor sentinel": func(in *SaveInput) { id := int64(-1); in.InstructorID = &id },
		"instructor zero":     func(in *SaveInput) { id := int64(0); in.InstructorID = &id },
		"empty title":         func(in *SaveInput) { in.Title = " " },
		"overlong title":      func(in *SaveInput) { in.Title = strings.Repeat("a", 201) },
		"overlong location":   func(in *SaveInput) { in.LocationOrLink = strings.Repeat("a", 501) },
		"bad delivery mode":   func(in *SaveInput) { in.DeliveryMode = "remote" },
		"bad status":          func(in *SaveInput) { in.Status = "live" },
		"bad start":           func(in *SaveInput) { in.StartsAtStr = "besok pagi" },
		"bad end":             func(in *SaveInput) { in.EndsAtStr = "" },
		"end equals start":    func(in *SaveInput) { in.EndsAtStr = in.StartsAtStr },
		"end before start":    func(in *SaveInput) { in.EndsAtStr = "2026-12-20T08:00" },
		"capacity zero":       func(in *SaveInput) { in.CapacityStr = "0" },
		"capacity negative":   func(in *SaveInput) { in.CapacityStr = "-5" },
		"capacity not number": func(in *SaveInput) { in.CapacityStr = "banyak" },
		"capacity fractional": func(in *SaveInput) { in.CapacityStr = "2.5" },
	}
	for name, mutate := range invalid {
		t.Run(name, func(t *testing.T) {
			in := validScheduleInput()
			mutate(&in)
			if _, _, _, _, _, err := svc.parseAndValidate(in); !errors.Is(err, ErrValidation) {
				t.Errorf("err = %v, want ErrValidation", err)
			}
		})
	}
}

// Invalid form IDs must become sentinels the service rejects, never silently
// "not selected" (which would drop the instructor or retarget the course).
func TestReadScheduleInputInvalidIDsBecomeSentinels(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/manage/schedules", strings.NewReader(
		"course_id=abc&instructor_id=-3&title=Sesi"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := req.ParseForm(); err != nil {
		t.Fatalf("ParseForm: %v", err)
	}
	in := readScheduleInput(req, 9)
	if in.CourseID != -1 {
		t.Errorf("CourseID = %d, want -1 sentinel (not default 9)", in.CourseID)
	}
	if in.InstructorID == nil || *in.InstructorID != -1 {
		t.Errorf("InstructorID = %v, want -1 sentinel", in.InstructorID)
	}

	// Absent course_id keeps the default; absent instructor means none.
	req = httptest.NewRequest(http.MethodPost, "/manage/schedules", strings.NewReader("title=Sesi"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_ = req.ParseForm()
	in = readScheduleInput(req, 9)
	if in.CourseID != 9 || in.InstructorID != nil {
		t.Errorf("defaults: course=%d instructor=%v, want 9/nil", in.CourseID, in.InstructorID)
	}
}

func TestScheduleToInputUsesAppTimezone(t *testing.T) {
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	capacity := 30
	sc := Schedule{
		CourseID: 4,
		Title:    "Sesi",
		StartsAt: time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC), // 09:00 Jakarta
		EndsAt:   time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC),
		Capacity: &capacity,
		Status:   "scheduled",
	}
	in := scheduleToInput(sc, jakarta)
	if in.StartsAtStr != "2026-12-20T09:00" || in.EndsAtStr != "2026-12-20T10:00" || in.CapacityStr != "30" {
		t.Errorf("input = %+v", in)
	}
	sc.Capacity = nil
	if in := scheduleToInput(sc, jakarta); in.CapacityStr != "" {
		t.Errorf("nil capacity CapacityStr = %q, want empty", in.CapacityStr)
	}
}

// Status/attendance validation happens before any database access.
func TestScheduleValidationBeforeDB(t *testing.T) {
	svc := NewService(nil, time.UTC, nil)
	ctx := context.Background()
	for _, status := range []string{"live", "", "SCHEDULED"} {
		if err := svc.UpdateStatus(ctx, 1, 1, status, "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Errorf("UpdateStatus(%q): err = %v, want ErrValidation", status, err)
		}
	}
	for _, status := range []string{"hadir", "", "PRESENT"} {
		if err := svc.MarkAttendance(ctx, 1, 1, 1, status, "", "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Errorf("MarkAttendance(%q): err = %v, want ErrValidation", status, err)
		}
	}
	if err := svc.MarkAttendance(ctx, 1, 1, 1, "present", strings.Repeat("n", 1001), "127.0.0.1"); !errors.Is(err, ErrValidation) {
		t.Errorf("MarkAttendance overlong notes: err = %v, want ErrValidation", err)
	}
}

func TestMapErrorStatus(t *testing.T) {
	cases := map[error]int{
		ErrNotFound:        http.StatusNotFound,
		ErrCancelled:       http.StatusConflict,
		ErrValidation:      http.StatusUnprocessableEntity,
		errors.New("boom"): http.StatusInternalServerError,
	}
	for err, want := range cases {
		if got := mapErrorStatus(err); got != want {
			t.Errorf("mapErrorStatus(%v) = %d, want %d", err, got, want)
		}
	}
}

func TestValidScheduleTransition(t *testing.T) {
	valid := [][2]string{
		{"scheduled", "scheduled"}, {"scheduled", "ongoing"}, {"scheduled", "completed"},
		{"scheduled", "cancelled"}, {"ongoing", "completed"}, {"ongoing", "cancelled"},
		{"completed", "completed"}, {"cancelled", "cancelled"},
	}
	for _, tc := range valid {
		if !validScheduleTransition(tc[0], tc[1]) {
			t.Errorf("%s -> %s should be valid", tc[0], tc[1])
		}
	}
	invalid := [][2]string{
		{"completed", "scheduled"}, {"completed", "cancelled"}, {"cancelled", "scheduled"},
		{"cancelled", "ongoing"}, {"ongoing", "scheduled"},
	}
	for _, tc := range invalid {
		if validScheduleTransition(tc[0], tc[1]) {
			t.Errorf("%s -> %s should be invalid (terminal states)", tc[0], tc[1])
		}
	}
}
