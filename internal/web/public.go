package web

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// PublicSchedule is one upcoming class as visitors may see it. It has no
// location field on purpose: meeting links belong to enrolled participants.
type PublicSchedule struct {
	CourseTitle  string
	Href         string
	Title        string
	DeliveryMode string
	StartsAt     time.Time
	EndsAt       time.Time
	SeatLabel    string
	Internal     bool
}

// Day and Month feed the large date on the schedule rows.
func (s PublicSchedule) Day() string { return fmt.Sprintf("%02d", s.StartsAt.Local().Day()) }

func (s PublicSchedule) Month() string {
	return shortMonthsID[s.StartsAt.Local().Month()-1] + " " + fmt.Sprint(s.StartsAt.Local().Year())
}

// TimeLabel shows the hours, and the closing date when a class spans days.
func (s PublicSchedule) TimeLabel() string {
	start, end := s.StartsAt.Local(), s.EndsAt.Local()
	if start.YearDay() == end.YearDay() && start.Year() == end.Year() {
		return start.Format("15.04") + " sampai " + end.Format("15.04")
	}
	return "Sampai " + DateID(end)
}

// PublicScheduleProvider loads upcoming classes without importing internal/schedule.
type PublicScheduleProvider interface {
	ListPublicSchedules(ctx context.Context, viewer *Principal, limit int) ([]PublicSchedule, error)
}

func loadPublicSchedules(r *http.Request, provider PublicScheduleProvider, limit int) ([]PublicSchedule, bool) {
	if provider == nil {
		return nil, false
	}
	items, err := provider.ListPublicSchedules(r.Context(), PrincipalFromContext(r.Context()), limit)
	if err != nil {
		slog.Warn("load public schedules failed", "error", err)
		return nil, true
	}
	return items, false
}

const schedulesLead = "Kelas yang akan datang, diurutkan dari yang paling dekat. Pilih satu untuk melihat silabus dan cara mendaftar."

func registerPublicPages(r chi.Router, schedules PublicScheduleProvider) {
	r.Get("/schedules", func(w http.ResponseWriter, r *http.Request) {
		items, failed := loadPublicSchedules(r, schedules, 60)
		Render(w, r, http.StatusOK, SchedulesPage(items, failed))
	})
	r.Get("/gallery", func(w http.ResponseWriter, r *http.Request) {
		Render(w, r, http.StatusOK, GalleryPage())
	})
	r.Get("/about", func(w http.ResponseWriter, r *http.Request) {
		Render(w, r, http.StatusOK, AboutPage())
	})
	r.Get("/contact", func(w http.ResponseWriter, r *http.Request) {
		Render(w, r, http.StatusOK, ContactPage())
	})
}

// workspaceArea picks the header photo of a workspace page (see
// [data-area] in input.css).
func workspaceArea(path string) string {
	for _, a := range []struct{ prefix, area string }{
		{"/admin/certificates", "certificate"}, {"/my-certificates", "certificate"}, {"/verify", "certificate"},
		{"/learn", "learn"}, {"/my-", "learn"}, {"/courses", "learn"}, {"/schedules", "teach"},
		{"/admin/courses", "teach"}, {"/admin/schedules", "teach"}, {"/manage", "teach"}, {"/instructor", "teach"},
		{"/admin/users", "people"}, {"/admin/registrations", "people"}, {"/admin/enrollments", "people"}, {"/profile", "people"},
		{"/admin/", "control"},
	} {
		if strings.HasPrefix(path, a.prefix) {
			return a.area
		}
	}
	return "home"
}
