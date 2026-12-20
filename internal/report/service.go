package report

import (
	"errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/web"
	"sync"
	"time"
)

// ErrValidation marks caller-supplied report filter or settings input that
// failed validation; handlers map it to a 400/422 response.
var ErrValidation = errors.New("data laporan atau pengaturan tidak valid")

type OverviewMetrics struct {
	TotalUsers           int
	ActiveUsers          int
	PendingRegistrations int
	PublishedCourses     int
	TotalEnrollments     int
	ActiveEnrollments    int
	CompletedEnrollments int
	CompletionRatePct    float64
	SubmittedAttempts    int
	PassedAttempts       int
	AssessmentPassPct    float64
	ActiveCertificates   int
	RevokedCertificates  int
	FailedCertificatePDF int
}

// ReportFilter filters admin enrollment reports and CSV exports.
type ReportFilter struct {
	CourseID int64
	Status   string
	FromDate string
	ToDate   string
}

// CourseReportRow summarizes enrollments, completion rate, assessments, and certificates per course.
type CourseReportRow struct {
	CourseID           int64
	CourseCode         string
	CourseTitle        string
	Status             string
	TotalEnrollments   int
	CompletedCount     int
	CompletionRatePct  float64
	SubmittedAttempts  int
	PassedAttempts     int
	ActiveCertificates int
}

// EnrollmentReportRow represents a single row in the admin enrollment report and CSV export.
type EnrollmentReportRow struct {
	EnrollmentID      int64
	UserName          string
	UserEmail         string
	UserCategory      string
	OrganizationName  string
	CourseCode        string
	CourseTitle       string
	Status            string
	EnrolledAt        time.Time
	CompletedAt       *time.Time
	CertificateNumber string
	CertificateStatus string
}

// InstructorCourseReport holds course-scoped analytics for an assigned instructor.
type InstructorCourseReport struct {
	CourseID           int64
	TotalEnrollments   int
	ActiveEnrollments  int
	CompletedCount     int
	CompletionRatePct  float64
	SubmittedAttempts  int
	PassedAttempts     int
	AssessmentPassPct  float64
	PresentAttendances int
	ActiveCertificates int
}

// AuditLogRow represents an audit_logs entry joined with actor identity.
type AuditLogRow struct {
	ID         int64
	ActorName  string
	ActorEmail string
	Action     string
	EntityType string
	EntityID   *int64
	Metadata   string
	IPAddress  string
	CreatedAt  time.Time
}

// SystemSetting represents a configurable system_settings row.
type SystemSetting struct {
	Key         string
	Value       string
	Description string
	UpdatedAt   time.Time
}

// Service provides read-only analytics, CSV export, audit log viewing, and system settings updates.
type Service struct {
	pool           *pgxpool.Pool
	loc            *time.Location
	brandingMu     sync.RWMutex
	brandingCache  web.SiteBranding
	brandingExpiry time.Time
}

// NewService constructs a report Service. loc is the application timezone
// used for report dates and CSV timestamps; nil means Asia/Jakarta.
func NewService(pool *pgxpool.Pool, loc *time.Location) *Service {
	if loc == nil {
		loc = config.DefaultLocation()
	}
	return &Service{pool: pool, loc: loc}
}

// Location returns the application timezone used by this service.
func (s *Service) Location() *time.Location {
	if s.loc == nil {
		return config.DefaultLocation()
	}
	return s.loc
}
