package web

import (
	"context"
	"fmt"
)

// LandingCourse holds one item rendered in the home page course showcase.
type LandingCourse struct {
	ID             string
	ShortTitle     string
	FullTitle      string
	Category       string
	AccessLabel    string
	AccessKey      string
	DurationSort   int
	DurationLabel  string
	RemainingSeats int
	HasSeatCap     bool
	SeatLabel      string
	Summary        string
	Instructor     string
	ImageURL       string
	Href           string
}

// LandingShowcase groups home page showcase courses along with aggregate display metadata.
type LandingShowcase struct {
	Courses []LandingCourse
	IsLive  bool
	// LoadError is true when loading live courses failed; the page shows an
	// honest error state instead of inventing showcase courses.
	LoadError     bool
	HasInternal   bool
	TotalSeats    int
	HasAnySeatCap bool
}

// LandingCourseProvider loads published courses for the home showcase without importing internal/course.
type LandingCourseProvider interface {
	ListLandingCourses(ctx context.Context, viewerCategory string, limit int) ([]LandingCourse, error)
}

// BuildLandingShowcase prepares the showcase from live courses only. When
// there are no published courses (or loading failed) the showcase stays
// empty and the page renders an honest empty/error state: fictional
// instructors, seat counts, and internal examples are never presented as
// real offerings.
func BuildLandingShowcase(live []LandingCourse, loadErr bool) LandingShowcase {
	var hasInternal, hasAnySeatCap bool
	totalSeats := 0
	for _, c := range live {
		if c.AccessKey == "internal" {
			hasInternal = true
		}
		if c.HasSeatCap {
			hasAnySeatCap = true
			totalSeats += c.RemainingSeats
		}
	}

	return LandingShowcase{
		Courses:       live,
		IsLive:        len(live) > 0,
		LoadError:     loadErr,
		HasInternal:   hasInternal,
		TotalSeats:    totalSeats,
		HasAnySeatCap: hasAnySeatCap,
	}
}

// InitialSeatsSummary formats the aggregate course/seat summary shown above the showcase list.
func (s LandingShowcase) InitialSeatsSummary() string {
	if s.LoadError {
		return "Daftar kursus belum dapat dimuat"
	}
	if len(s.Courses) == 0 {
		return "Belum ada kursus tersedia"
	}
	if s.HasAnySeatCap {
		return fmt.Sprintf("%d kursi tersisa", s.TotalSeats)
	}
	return fmt.Sprintf("%d kursus tersedia", len(s.Courses))
}
