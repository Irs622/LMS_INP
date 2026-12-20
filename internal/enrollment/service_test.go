package enrollment

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

// Argument validation runs before any database access, so a nil pool proves
// these paths never reach PostgreSQL.
func TestEnrollRejectsNonPositiveIDsBeforeDB(t *testing.T) {
	svc := NewService(nil)
	for _, tc := range []struct{ target, course int64 }{
		{0, 1}, {1, 0}, {-1, 1}, {1, -1}, {0, 0},
	} {
		if _, err := svc.Enroll(context.Background(), 1, tc.target, tc.course, nil, false, "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Errorf("Enroll(target=%d, course=%d): err = %v, want ErrValidation", tc.target, tc.course, err)
		}
	}
}

// Only active/dropped may be set manually; "completed" is earned through the
// completion policy and must not be assignable through UpdateStatus.
func TestUpdateStatusRejectsManualCompletionAndUnknownStatus(t *testing.T) {
	svc := NewService(nil)
	for _, status := range []string{"completed", "", "Active", " active", "cancelled", "pending"} {
		if err := svc.UpdateStatus(context.Background(), 1, 1, status, "127.0.0.1"); !errors.Is(err, ErrValidation) {
			t.Errorf("UpdateStatus(%q): err = %v, want ErrValidation", status, err)
		}
	}
}

func TestMapErrorStatus(t *testing.T) {
	cases := map[error]int{
		ErrAudienceForbidden:  http.StatusForbidden,
		ErrSelfEnrollDisabled: http.StatusForbidden,
		ErrAccessDenied:       http.StatusForbidden,
		ErrInstructorConflict: http.StatusForbidden,
		ErrNotFound:           http.StatusNotFound,
		ErrAlreadyEnrolled:    http.StatusConflict,
		ErrScheduleFull:       http.StatusConflict,
		ErrAlreadyCompleted:   http.StatusConflict,
		ErrCourseNotPublished: http.StatusUnprocessableEntity,
		ErrScheduleInvalid:    http.StatusUnprocessableEntity,
		ErrUserNotActive:      http.StatusUnprocessableEntity,
		ErrValidation:         http.StatusUnprocessableEntity,
		errors.New("boom"):    http.StatusInternalServerError,
	}
	for err, want := range cases {
		if got := mapErrorStatus(err); got != want {
			t.Errorf("mapErrorStatus(%v) = %d, want %d", err, got, want)
		}
	}
}
