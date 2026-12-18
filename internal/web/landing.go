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
	Courses       []LandingCourse
	IsLive        bool
	HasInternal   bool
	TotalSeats    int
	HasAnySeatCap bool
}

// LandingCourseProvider loads published courses for the home showcase without importing internal/course.
type LandingCourseProvider interface {
	ListLandingCourses(ctx context.Context, viewerCategory string, limit int) ([]LandingCourse, error)
}

// DefaultLandingCourses returns curated showcase items used when no published database courses exist yet.
func DefaultLandingCourses() []LandingCourse {
	return []LandingCourse{
		{
			ID:             "meal",
			ShortTitle:     "Pemantauan dan evaluasi program",
			FullTitle:      "Monitoring, Evaluation, Accountability, and Learning (MEAL)",
			Category:       "Manajemen Program",
			AccessLabel:    "Publik",
			AccessKey:      "public",
			DurationSort:   12,
			DurationLabel:  "12 jam",
			RemainingSeats: 12,
			HasSeatCap:     true,
			SeatLabel:      "12 kursi tersisa",
			Summary:        "Rancang sistem pemantauan dan evaluasi program yang terukur, akuntabel, dan berorientasi pada pembelajaran.",
			Instructor:     "Ratna Wulandari",
			ImageURL:       AssetURL("/static/img/course-meal.jpg"),
			Href:           "/courses?q=MEAL",
		},
		{
			ID:             "ai",
			ShortTitle:     "AI untuk produktivitas kerja",
			FullTitle:      "AI untuk Produktivitas Kerja",
			Category:       "Kecerdasan Buatan",
			AccessLabel:    "Publik",
			AccessKey:      "public",
			DurationSort:   8,
			DurationLabel:  "8 jam",
			RemainingSeats: 6,
			HasSeatCap:     true,
			SeatLabel:      "6 kursi tersisa",
			Summary:        "Terapkan AI generatif secara aman dan terstruktur untuk menyusun ringkasan rapat, analisis dokumen, serta draf laporan.",
			Instructor:     "Bima Pratama",
			ImageURL:       AssetURL("/static/img/course-ai.jpg"),
			Href:           "/courses?q=AI",
		},
		{
			ID:             "finance",
			ShortTitle:     "Keuangan untuk pemimpin tim",
			FullTitle:      "Keuangan untuk Pemimpin Tim",
			Category:       "Keuangan & Tata Kelola",
			AccessLabel:    "Internal",
			AccessKey:      "internal",
			DurationSort:   10,
			DurationLabel:  "10 jam",
			RemainingSeats: 10,
			HasSeatCap:     true,
			SeatLabel:      "10 kursi tersisa",
			Summary:        "Pahami anggaran unit, pengendalian biaya proyek, dan pembacaan arus kas untuk mendukung keputusan manajerial.",
			Instructor:     "Nadia Kusuma",
			ImageURL:       AssetURL("/static/img/course-finance.jpg"),
			Href:           "/courses?q=Keuangan",
		},
		{
			ID:             "operations",
			ShortTitle:     "Operation Management",
			FullTitle:      "Operation Management",
			Category:       "Operasional & Layanan",
			AccessLabel:    "Internal",
			AccessKey:      "internal",
			DurationSort:   10,
			DurationLabel:  "10 jam",
			RemainingSeats: 14,
			HasSeatCap:     true,
			SeatLabel:      "14 kursi tersisa",
			Summary:        "Rancang alur kerja lintas tim, standar kualitas layanan, serta pengelolaan kapasitas agar proyek selesai tepat waktu.",
			Instructor:     "Hendra Wijaya",
			ImageURL:       AssetURL("/static/img/course-operations.jpg"),
			Href:           "/courses?q=Operation",
		},
		{
			ID:             "presentation",
			ShortTitle:     "Presentation Skill",
			FullTitle:      "Presentation Skill",
			Category:       "Komunikasi Profesional",
			AccessLabel:    "Publik",
			AccessKey:      "public",
			DurationSort:   6,
			DurationLabel:  "6 jam",
			RemainingSeats: 14,
			HasSeatCap:     true,
			SeatLabel:      "14 kursi tersisa",
			Summary:        "Susun narasi presentasi berbasis data yang ringkas, meyakinkan pemangku kepentingan, dan siap menghadapi sesi tanya jawab.",
			Instructor:     "Sinta Permata",
			ImageURL:       AssetURL("/static/img/course-presentation.jpg"),
			Href:           "/courses?q=Presentation",
		},
	}
}

// BuildLandingShowcase prepares a non-empty showcase using live courses when available or curated defaults.
func BuildLandingShowcase(live []LandingCourse) LandingShowcase {
	isLive := len(live) > 0
	courses := live
	if !isLive {
		courses = DefaultLandingCourses()
	}

	var hasInternal, hasAnySeatCap bool
	totalSeats := 0
	for _, c := range courses {
		if c.AccessKey == "internal" {
			hasInternal = true
		}
		if c.HasSeatCap {
			hasAnySeatCap = true
			totalSeats += c.RemainingSeats
		}
	}

	return LandingShowcase{
		Courses:       courses,
		IsLive:        isLive,
		HasInternal:   hasInternal,
		TotalSeats:    totalSeats,
		HasAnySeatCap: hasAnySeatCap,
	}
}

// InitialSeatsSummary formats the aggregate course/seat summary shown above the showcase list.
func (s LandingShowcase) InitialSeatsSummary() string {
	if s.HasAnySeatCap {
		return fmt.Sprintf("%d kursi tersisa", s.TotalSeats)
	}
	return fmt.Sprintf("%d kursus tersedia", len(s.Courses))
}
