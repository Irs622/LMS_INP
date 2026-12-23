package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type stubPublicSchedules struct {
	items []PublicSchedule
	err   error
}

func (s stubPublicSchedules) ListPublicSchedules(context.Context, *Principal, int) ([]PublicSchedule, error) {
	return s.items, s.err
}

func getPublic(t *testing.T, provider PublicScheduleProvider, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	NewRouter(Dependencies{PublicSchedules: provider}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d", path, rec.Code)
	}
	return rec.Body.String()
}

func TestPublicPagesRenderForVisitors(t *testing.T) {
	for path, want := range map[string]string{
		"/gallery": "Suasana belajar",
		"/about":   "Tentang INPARTNER",
		"/contact": "Kantor kami",
	} {
		if body := getPublic(t, nil, path); !strings.Contains(body, want) {
			t.Errorf("GET %s: missing %q", path, want)
		}
	}
	// Stock photos must never pass as INPARTNER events.
	if !strings.Contains(getPublic(t, nil, "/gallery"), "bukan dokumentasi kegiatan") {
		t.Error("gallery must say its photos are illustrations")
	}
}

func TestSchedulesPageStates(t *testing.T) {
	start := time.Date(2027, 1, 14, 9, 0, 0, 0, time.Local)
	item := PublicSchedule{CourseTitle: "Kursus Uji", Href: "/courses/uji", Title: "Angkatan 1", DeliveryMode: "onsite", StartsAt: start, EndsAt: start.Add(7 * time.Hour), SeatLabel: "3 kursi tersisa"}
	body := getPublic(t, stubPublicSchedules{items: []PublicSchedule{item}}, "/schedules")
	for _, want := range []string{"Kursus Uji", "/courses/uji", "Jan 2027", "09.00 sampai 16.00", "3 kursi tersisa", "Tatap Muka"} {
		if !strings.Contains(body, want) {
			t.Errorf("schedule page missing %q", want)
		}
	}
	if !strings.Contains(getPublic(t, stubPublicSchedules{}, "/schedules"), "Belum ada kelas terjadwal") {
		t.Error("missing empty state")
	}
	if !strings.Contains(getPublic(t, stubPublicSchedules{err: errors.New("db down")}, "/schedules"), "Jadwal belum dapat dimuat") {
		t.Error("missing error state")
	}
	if strings.Contains(getPublic(t, stubPublicSchedules{}, "/"), "Kelas terdekat") {
		t.Error("homepage must hide the schedule section when nothing is planned")
	}
}

func TestPublicScheduleTimeLabelAcrossDays(t *testing.T) {
	start := time.Date(2027, 1, 14, 9, 0, 0, 0, time.Local)
	if got := (PublicSchedule{StartsAt: start, EndsAt: start.AddDate(0, 0, 2)}).TimeLabel(); got != "Sampai 16 Jan 2027" {
		t.Fatalf("TimeLabel = %q", got)
	}
}
