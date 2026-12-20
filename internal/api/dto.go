package api

import (
	"time"

	"inpartner-lms/internal/certificate"
	"inpartner-lms/internal/course"
	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/progress"
	"inpartner-lms/internal/report"
	"inpartner-lms/internal/schedule"
)

// DTOs deliberately expose only fields an internal consumer needs: no
// password hashes, session data, verification tokens, storage keys, or
// learner email addresses.

type courseCardDTO struct {
	ID             int64  `json:"id"`
	Code           string `json:"code"`
	Slug           string `json:"slug"`
	Title          string `json:"title"`
	Summary        string `json:"summary"`
	Status         string `json:"status"`
	Audience       string `json:"audience"`
	Topic          string `json:"topic,omitempty"`
	DurationLabel  string `json:"duration_label,omitempty"`
	Instructor     string `json:"instructor,omitempty"`
	HasSeatCap     bool   `json:"has_seat_cap"`
	RemainingSeats *int   `json:"remaining_seats,omitempty"`
	UpdatedAt      string `json:"updated_at"`
}

func toCourseCardDTO(card course.CatalogCard) courseCardDTO {
	dto := courseCardDTO{
		ID: card.Course.ID, Code: card.Course.Code, Slug: card.Course.Slug,
		Title: card.Course.Title, Summary: card.Course.Summary,
		Status: card.Course.Status, Audience: card.Course.Audience,
		Topic: card.Topic, DurationLabel: card.DurationLabel,
		Instructor: card.Instructor, HasSeatCap: card.HasSeatCap,
		UpdatedAt: card.Course.UpdatedAt.Format(time.RFC3339),
	}
	if card.HasSeatCap {
		seats := card.RemainingSeats
		dto.RemainingSeats = &seats
	}
	return dto
}

type syllabusLessonDTO struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	ContentType string `json:"content_type"`
	IsMandatory bool   `json:"is_mandatory"`
}

type syllabusModuleDTO struct {
	ID      int64               `json:"id"`
	Title   string              `json:"title"`
	Lessons []syllabusLessonDTO `json:"lessons"`
}

type courseDetailDTO struct {
	ID                      int64               `json:"id"`
	Code                    string              `json:"code"`
	Slug                    string              `json:"slug"`
	Title                   string              `json:"title"`
	Summary                 string              `json:"summary"`
	Description             string              `json:"description"`
	Status                  string              `json:"status"`
	Audience                string              `json:"audience"`
	EnrollmentMode          string              `json:"enrollment_mode"`
	RequireMandatoryLessons bool                `json:"require_mandatory_lessons"`
	RequireAssessments      bool                `json:"require_assessments"`
	MinAssessmentScore      *float64            `json:"min_assessment_score,omitempty"`
	RequireAttendance       bool                `json:"require_attendance"`
	Instructors             []string            `json:"instructors"`
	Syllabus                []syllabusModuleDTO `json:"syllabus"`
	CreatedAt               string              `json:"created_at"`
	UpdatedAt               string              `json:"updated_at"`
}

func toCourseDetailDTO(c course.Course, syllabus []course.CatalogSyllabusModule, instructors []course.InstructorInfo) courseDetailDTO {
	dto := courseDetailDTO{
		ID: c.ID, Code: c.Code, Slug: c.Slug, Title: c.Title, Summary: c.Summary,
		Description: c.Description, Status: c.Status, Audience: c.Audience,
		EnrollmentMode: c.EnrollmentMode, RequireMandatoryLessons: c.RequireMandatoryLessons,
		RequireAssessments: c.RequireAssessments, MinAssessmentScore: c.MinAssessmentScore,
		RequireAttendance: c.RequireAttendance,
		Instructors:       []string{},
		Syllabus:          []syllabusModuleDTO{},
		CreatedAt:         c.CreatedAt.Format(time.RFC3339),
		UpdatedAt:         c.UpdatedAt.Format(time.RFC3339),
	}
	for _, ins := range instructors {
		dto.Instructors = append(dto.Instructors, ins.FullName)
	}
	for _, mod := range syllabus {
		m := syllabusModuleDTO{ID: mod.ID, Title: mod.Title, Lessons: []syllabusLessonDTO{}}
		for _, lesson := range mod.Lessons {
			m.Lessons = append(m.Lessons, syllabusLessonDTO{
				ID: lesson.ID, Title: lesson.Title,
				ContentType: lesson.ContentType, IsMandatory: lesson.IsMandatory,
			})
		}
		dto.Syllabus = append(dto.Syllabus, m)
	}
	return dto
}

type scheduleDTO struct {
	ID             int64  `json:"id"`
	CourseID       int64  `json:"course_id"`
	CourseCode     string `json:"course_code"`
	CourseTitle    string `json:"course_title"`
	Title          string `json:"title"`
	DeliveryMode   string `json:"delivery_mode"`
	LocationOrLink string `json:"location_or_link,omitempty"`
	InstructorName string `json:"instructor_name,omitempty"`
	StartsAt       string `json:"starts_at"`
	EndsAt         string `json:"ends_at"`
	Capacity       *int   `json:"capacity,omitempty"`
	EnrolledCount  int    `json:"enrolled_count"`
	Status         string `json:"status"`
}

func toScheduleDTO(s schedule.Schedule) scheduleDTO {
	location := ""
	if s.LocationVisible {
		location = s.LocationOrLink
	}
	return scheduleDTO{
		ID: s.ID, CourseID: s.CourseID, CourseCode: s.CourseCode, CourseTitle: s.CourseTitle,
		Title: s.Title, DeliveryMode: s.DeliveryMode, LocationOrLink: location,
		InstructorName: s.InstructorName,
		StartsAt:       s.StartsAt.Format(time.RFC3339), EndsAt: s.EndsAt.Format(time.RFC3339),
		Capacity: s.Capacity, EnrolledCount: s.EnrolledCount, Status: s.Status,
	}
}

type progressDTO struct {
	CompletedMandatoryLessons int      `json:"completed_mandatory_lessons"`
	TotalMandatoryLessons     int      `json:"total_mandatory_lessons"`
	LessonPercent             int      `json:"lesson_percent"`
	PassedRequiredAssessments int      `json:"passed_required_assessments"`
	TotalRequiredAssessments  int      `json:"total_required_assessments"`
	AvgBestScore              *float64 `json:"avg_best_score,omitempty"`
	AttendancePresent         bool     `json:"attendance_present"`
	IsCompleted               bool     `json:"is_completed"`
}

func toProgressDTO(s enrollment.CourseProgressSnapshot) progressDTO {
	return progressDTO{
		CompletedMandatoryLessons: s.CompletedMandatoryLessons,
		TotalMandatoryLessons:     s.TotalMandatoryLessons,
		LessonPercent:             s.LessonPercent,
		PassedRequiredAssessments: s.PassedRequiredAssessments,
		TotalRequiredAssessments:  s.TotalRequiredAssessments,
		AvgBestScore:              s.AvgBestScore,
		AttendancePresent:         s.AttendancePresent,
		IsCompleted:               s.IsCompleted,
	}
}

type myEnrollmentDTO struct {
	EnrollmentID int64       `json:"enrollment_id"`
	CourseID     int64       `json:"course_id"`
	CourseCode   string      `json:"course_code"`
	CourseSlug   string      `json:"course_slug"`
	CourseTitle  string      `json:"course_title"`
	Status       string      `json:"status"`
	EnrolledAt   string      `json:"enrolled_at"`
	CompletedAt  *string     `json:"completed_at,omitempty"`
	Progress     progressDTO `json:"progress"`
}

func toMyEnrollmentDTO(item progress.LearnerProgressItem) myEnrollmentDTO {
	dto := myEnrollmentDTO{
		EnrollmentID: item.EnrollmentID, CourseID: item.CourseID,
		CourseCode: item.CourseCode, CourseSlug: item.CourseSlug, CourseTitle: item.CourseTitle,
		Status: item.Status, EnrolledAt: item.EnrolledAt.Format(time.RFC3339),
		Progress: toProgressDTO(item.Snapshot),
	}
	if item.CompletedAt != nil {
		v := item.CompletedAt.Format(time.RFC3339)
		dto.CompletedAt = &v
	}
	return dto
}

type adminEnrollmentDTO struct {
	EnrollmentID  int64   `json:"enrollment_id"`
	UserID        int64   `json:"user_id"`
	UserFullName  string  `json:"user_full_name"`
	UserCategory  string  `json:"user_category"`
	CourseID      int64   `json:"course_id"`
	CourseCode    string  `json:"course_code"`
	CourseSlug    string  `json:"course_slug"`
	CourseTitle   string  `json:"course_title"`
	ScheduleID    *int64  `json:"schedule_id,omitempty"`
	ScheduleTitle string  `json:"schedule_title,omitempty"`
	Status        string  `json:"status"`
	EnrolledAt    string  `json:"enrolled_at"`
	CompletedAt   *string `json:"completed_at,omitempty"`
}

func toAdminEnrollmentDTO(row enrollment.EnrollmentRow) adminEnrollmentDTO {
	dto := adminEnrollmentDTO{
		EnrollmentID: row.ID, UserID: row.UserID, UserFullName: row.UserFullName,
		UserCategory: row.UserCategory, CourseID: row.CourseID, CourseCode: row.CourseCode,
		CourseSlug: row.CourseSlug, CourseTitle: row.CourseTitle,
		ScheduleID: row.ScheduleID, ScheduleTitle: row.ScheduleTitle,
		Status: row.Status, EnrolledAt: row.EnrolledAt.Format(time.RFC3339),
	}
	if row.CompletedAt != nil {
		v := row.CompletedAt.Format(time.RFC3339)
		dto.CompletedAt = &v
	}
	return dto
}

type overviewDTO struct {
	TotalUsers           int     `json:"total_users"`
	ActiveUsers          int     `json:"active_users"`
	PendingRegistrations int     `json:"pending_registrations"`
	PublishedCourses     int     `json:"published_courses"`
	TotalEnrollments     int     `json:"total_enrollments"`
	ActiveEnrollments    int     `json:"active_enrollments"`
	CompletedEnrollments int     `json:"completed_enrollments"`
	CompletionRatePct    float64 `json:"completion_rate_pct"`
	SubmittedAttempts    int     `json:"submitted_attempts"`
	PassedAttempts       int     `json:"passed_attempts"`
	AssessmentPassPct    float64 `json:"assessment_pass_pct"`
	ActiveCertificates   int     `json:"active_certificates"`
	RevokedCertificates  int     `json:"revoked_certificates"`
	FailedCertificatePDF int     `json:"failed_certificate_pdf"`
}

func toOverviewDTO(m report.OverviewMetrics) overviewDTO {
	return overviewDTO{
		TotalUsers: m.TotalUsers, ActiveUsers: m.ActiveUsers,
		PendingRegistrations: m.PendingRegistrations, PublishedCourses: m.PublishedCourses,
		TotalEnrollments: m.TotalEnrollments, ActiveEnrollments: m.ActiveEnrollments,
		CompletedEnrollments: m.CompletedEnrollments, CompletionRatePct: m.CompletionRatePct,
		SubmittedAttempts: m.SubmittedAttempts, PassedAttempts: m.PassedAttempts,
		AssessmentPassPct: m.AssessmentPassPct, ActiveCertificates: m.ActiveCertificates,
		RevokedCertificates: m.RevokedCertificates, FailedCertificatePDF: m.FailedCertificatePDF,
	}
}

type certificateVerifyDTO struct {
	Valid             bool    `json:"valid"`
	CertificateNumber string  `json:"certificate_number"`
	RecipientName     string  `json:"recipient_name"`
	RecipientOrg      string  `json:"recipient_organization,omitempty"`
	CourseTitle       string  `json:"course_title"`
	SignatoryName     string  `json:"signatory_name,omitempty"`
	SignatoryTitle    string  `json:"signatory_title,omitempty"`
	Status            string  `json:"status"`
	IssuedAt          string  `json:"issued_at"`
	RevokedAt         *string `json:"revoked_at,omitempty"`
}

func toCertificateVerifyDTO(c certificate.Certificate) certificateVerifyDTO {
	dto := certificateVerifyDTO{
		Valid:             c.Status == "active",
		CertificateNumber: c.CertificateNumber,
		RecipientName:     c.RecipientNameSnapshot,
		RecipientOrg:      c.RecipientOrgSnapshot,
		CourseTitle:       c.CourseTitleSnapshot,
		SignatoryName:     c.SignatoryNameSnapshot,
		SignatoryTitle:    c.SignatoryTitleSnapshot,
		Status:            c.Status,
		IssuedAt:          c.IssuedAt.Format(time.RFC3339),
	}
	if c.RevokedAt != nil {
		v := c.RevokedAt.Format(time.RFC3339)
		dto.RevokedAt = &v
	}
	return dto
}
