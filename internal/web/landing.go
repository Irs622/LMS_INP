package web

import (
	"context"
	"strings"
)

// LandingCourse holds one item rendered in the home page course showcase.
type LandingCourse struct {
	ID            string
	FullTitle     string
	AccessLabel   string
	AccessKey     string
	DurationLabel string
	SeatLabel     string
	Summary       string
	Instructor    string
	ImageURL      string
	ImageSrcSet   string
	Href          string
}

// LandingShowcase groups home page showcase courses.
type LandingShowcase struct {
	Courses []LandingCourse
	// LoadError is true when loading live courses failed; the page shows an
	// honest error state instead of inventing showcase courses.
	LoadError   bool
	HasInternal bool
}

// LandingCourseProvider loads published courses for the home showcase without importing internal/course.
type LandingCourseProvider interface {
	ListLandingCourses(ctx context.Context, viewer *Principal, limit int) ([]LandingCourse, error)
}

// BuildLandingShowcase prepares the showcase from live courses only. When
// there are no published courses (or loading failed) the showcase stays
// empty and the page renders an honest empty/error state: fictional
// instructors, seat counts, and internal examples are never presented as
// real offerings.
func BuildLandingShowcase(live []LandingCourse, loadErr bool) LandingShowcase {
	hasInternal := false
	for _, c := range live {
		if c.AccessKey == "internal" {
			hasInternal = true
		}
	}

	return LandingShowcase{
		Courses:     live,
		LoadError:   loadErr,
		HasInternal: hasInternal,
	}
}

// MetaLabel is the one-line summary under a course title.
func (c LandingCourse) MetaLabel() string {
	parts := make([]string, 0, 3)
	for _, v := range []string{c.AccessLabel, c.DurationLabel, c.SeatLabel} {
		if v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, " · ")
}

// InstructorLabel names the teacher, or nothing when none is assigned.
func (c LandingCourse) InstructorLabel() string {
	if c.Instructor == "" {
		return ""
	}
	return "Bersama " + c.Instructor
}
