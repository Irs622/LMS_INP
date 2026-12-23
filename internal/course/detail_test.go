package course

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/web"
)

func TestDetailVM_FactsLineAndAbout(t *testing.T) {
	vm := DetailVM{
		Course: Course{Title: "Kursus", Summary: "Ringkas"},
		Syllabus: []CatalogSyllabusModule{
			{Title: "A", Lessons: []CatalogSyllabusLesson{{Title: "1"}, {Title: "2"}}},
			{Title: "B"},
		},
	}
	if got, want := vm.FactsLine(), "Terbuka untuk umum · 2 modul · 2 pelajaran"; got != want {
		t.Errorf("FactsLine = %q, want %q", got, want)
	}
	if got := (DetailVM{Course: Course{Audience: "internal_only"}}).FactsLine(); got != "Khusus internal" {
		t.Errorf("internal FactsLine = %q", got)
	}

	// Without a description the summary moves to the body and shows once.
	var buf bytes.Buffer
	if err := CatalogDetailPage(vm).Render(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(buf.String(), "Ringkas"); n != 1 {
		t.Errorf("summary rendered %d times, want 1", n)
	}
}

func TestCatalogDetailPage_SchedulesShownOnce(t *testing.T) {
	learner := web.WithPrincipal(t.Context(), &web.Principal{UserID: 1, Status: "active", Roles: []string{web.RoleLearner}})
	vm := DetailVM{
		Course:    Course{ID: 1, Title: "Kursus", EnrollmentMode: "self_enroll"},
		Schedules: []CatalogSchedulePreview{{ID: 7, Title: "Kelas pagi", StartsAt: time.Now()}},
	}
	enrolled := vm
	enrolled.Enrolled, enrolled.EnrollStatus = true, "active"

	for name, tc := range map[string]struct {
		vm   DetailVM
		ctx  context.Context
		form bool
	}{
		"guest":    {vm, t.Context(), false},
		"learner":  {vm, learner, true},
		"enrolled": {enrolled, learner, false},
	} {
		var buf bytes.Buffer
		if err := CatalogDetailPage(tc.vm).Render(tc.ctx, &buf); err != nil {
			t.Fatal(err)
		}
		body := buf.String()
		if n := strings.Count(body, "Kelas pagi"); n != 1 {
			t.Errorf("%s: schedule shown %d times, want 1", name, n)
		}
		if got := strings.Contains(body, `name="schedule_id"`); got != tc.form {
			t.Errorf("%s: sign-up form = %t, want %t", name, got, tc.form)
		}
	}
}
