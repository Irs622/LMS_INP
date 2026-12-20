package report

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/validate"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrValidation marks caller-supplied report filter or settings input that
// failed validation; handlers map it to a 400/422 response.
var ErrValidation = errors.New("data laporan atau pengaturan tidak valid")

// OverviewMetrics holds platform-wide KPI numbers for the admin reports page.
// These KPIs are intentionally global: they are rendered above the report
// filter form and outside the HTMX-swapped report body, so course/status/date
// filters do not apply to them (several, e.g. total users and pending
// registrations, have no meaningful enrollment-filter interpretation). The
// filtered views are ListCourseSummaries, ListEnrollmentReport, and the CSV
// export below the filter form.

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

// SanitizeCSVCell prevents CSV formula injection by prefixing risky leading characters with a single quote.
func SanitizeCSVCell(s string) string {
	if s == "" {
		return ""
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	trimmed := strings.TrimLeft(s, " ")
	if len(trimmed) > 0 {
		switch trimmed[0] {
		case '=', '+', '-', '@':
			return "'" + s
		}
	}
	return s
}

// csvReportWriter streams enrollment report rows as CSV, writing the header
// exactly once so callers can feed it chunk by chunk (see ExportEnrollmentsCSV)
// without duplicating the header or holding every row in memory.
type csvReportWriter struct {
	cw  *csv.Writer
	loc *time.Location
}

func newCSVReportWriter(w io.Writer, loc *time.Location) *csvReportWriter {
	if loc == nil {
		loc = config.DefaultLocation()
	}
	return &csvReportWriter{cw: csv.NewWriter(w), loc: loc}
}

func (c *csvReportWriter) writeHeader() error {
	header := []string{
		"ID Enrollment",
		"Nama Peserta",
		"Email",
		"Kategori",
		"Organisasi",
		"Kode Kursus",
		"Judul Kursus",
		"Status Enrollment",
		"Tanggal Daftar",
		"Tanggal Selesai",
		"Nomor Sertifikat",
		"Status Sertifikat",
	}
	return c.cw.Write(header)
}

// writeRows appends rows without a header and flushes, so streaming callers
// surface write errors per chunk instead of only at the very end.
func (c *csvReportWriter) writeRows(rows []EnrollmentReportRow) error {
	for _, r := range rows {
		completedStr := ""
		if r.CompletedAt != nil {
			completedStr = r.CompletedAt.In(c.loc).Format("2006-01-02 15:04")
		}
		record := []string{
			strconv.FormatInt(r.EnrollmentID, 10),
			SanitizeCSVCell(r.UserName),
			SanitizeCSVCell(r.UserEmail),
			SanitizeCSVCell(r.UserCategory),
			SanitizeCSVCell(r.OrganizationName),
			SanitizeCSVCell(r.CourseCode),
			SanitizeCSVCell(r.CourseTitle),
			SanitizeCSVCell(r.Status),
			r.EnrolledAt.In(c.loc).Format("2006-01-02 15:04"),
			completedStr,
			SanitizeCSVCell(r.CertificateNumber),
			SanitizeCSVCell(r.CertificateStatus),
		}
		if err := c.cw.Write(record); err != nil {
			return err
		}
	}
	c.cw.Flush()
	return c.cw.Error()
}

// flush pushes any buffered CSV (e.g. a lone header) to the underlying writer.
func (c *csvReportWriter) flush() error {
	c.cw.Flush()
	return c.cw.Error()
}

// WriteReportCSVIn serializes enrollment report rows with timestamps rendered
// in loc, regardless of the host timezone.
func WriteReportCSVIn(w io.Writer, rows []EnrollmentReportRow, loc *time.Location) error {
	c := newCSVReportWriter(w, loc)
	if err := c.writeHeader(); err != nil {
		return err
	}
	return c.writeRows(rows)
}

const brandingCacheTTL = 30 * time.Second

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

// GetSiteBranding implements web.BrandingProvider with a short in-memory TTL cache.
// On a database error it degrades to the last known (or default) branding and
// logs, instead of failing every page; the fallback is negative-cached
// briefly so a database outage does not amplify into a query per request.
func (s *Service) GetSiteBranding(ctx context.Context) web.SiteBranding {
	now := time.Now()
	s.brandingMu.RLock()
	if now.Before(s.brandingExpiry) {
		cached := s.brandingCache
		s.brandingMu.RUnlock()
		return cached
	}
	stale := s.brandingCache
	s.brandingMu.RUnlock()

	fallback := func(err error) web.SiteBranding {
		slog.Warn("load site branding failed, using fallback", "error", err)
		brand := stale
		if brand.AppName == "" {
			brand = web.SiteBranding{AppName: web.DefaultAppName, OrgName: web.DefaultOrgName}
		}
		s.brandingMu.Lock()
		s.brandingCache = brand
		s.brandingExpiry = time.Now().Add(5 * time.Second)
		s.brandingMu.Unlock()
		return brand
	}

	brand := web.SiteBranding{
		AppName: web.DefaultAppName,
		OrgName: web.DefaultOrgName,
	}
	rows, err := s.pool.Query(ctx, `SELECT key, value FROM system_settings WHERE key IN ('app_name', 'org_name')`)
	if err != nil {
		return fallback(err)
	}
	defer rows.Close()

	for rows.Next() {
		var k, v string
		if scanErr := rows.Scan(&k, &v); scanErr != nil {
			return fallback(scanErr)
		}
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			continue
		}
		switch k {
		case "app_name":
			brand.AppName = trimmed
		case "org_name":
			brand.OrgName = trimmed
		}
	}
	if err := rows.Err(); err != nil {
		return fallback(err)
	}

	s.brandingMu.Lock()
	s.brandingCache = brand
	s.brandingExpiry = time.Now().Add(brandingCacheTTL)
	s.brandingMu.Unlock()

	return brand
}

// GetDashboardStats implements web.DashboardStatsProvider for /dashboard KPI summary cards.
func (s *Service) formatDashboardDateID(t time.Time, withTime bool) string {
	months := [...]string{"", "Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"}
	local := t.In(s.Location())
	m := int(local.Month())
	mon := ""
	if m >= 1 && m <= 12 {
		mon = months[m]
	}
	if withTime {
		return fmt.Sprintf("%02d %s %02d:%02d", local.Day(), mon, local.Hour(), local.Minute())
	}
	return fmt.Sprintf("%02d %s %d", local.Day(), mon, local.Year())
}

func (s *Service) GetDashboardStats(ctx context.Context, p *web.Principal) (web.DashboardStats, error) {
	var stats web.DashboardStats
	if p == nil {
		return stats, nil
	}

	if p.IsAdmin() {
		stats.HasAdmin = true
		const adminQ = `
			SELECT
				(SELECT COUNT(*)::int FROM users) AS total_users,
				(SELECT COUNT(*)::int FROM users WHERE status = 'active') AS active_users,
				(SELECT COUNT(*)::int FROM registration_requests WHERE status = 'pending') AS pending_regs,
				(SELECT COUNT(*)::int FROM courses WHERE status = 'published') AS published_courses,
				(SELECT COUNT(*)::int FROM courses WHERE status = 'draft') AS draft_courses,
				(SELECT COUNT(*)::int FROM enrollments WHERE status = 'active') AS active_enrollments,
				(SELECT COUNT(*)::int FROM enrollments WHERE status = 'completed') AS completed_enrollments,
				(SELECT COUNT(*)::int FROM certificates WHERE status = 'active') AS active_certificates,
				(SELECT COUNT(*)::int FROM certificates WHERE pdf_status = 'failed') AS failed_cert_pdfs,
				(SELECT COUNT(*)::int FROM training_schedules WHERE status IN ('scheduled', 'ongoing') AND ends_at >= NOW()) AS upcoming_schedules
		`
		if err := s.pool.QueryRow(ctx, adminQ).Scan(
			&stats.TotalUsers,
			&stats.ActiveUsers,
			&stats.PendingRegs,
			&stats.PublishedCourses,
			&stats.DraftCourses,
			&stats.ActiveEnrollments,
			&stats.CompletedEnrolls,
			&stats.ActiveCertificates,
			&stats.FailedCertPDFs,
			&stats.UpcomingSchedules,
		); err != nil {
			return stats, fmt.Errorf("query admin dashboard stats: %w", err)
		}

		const pendingRegsQ = `
			SELECT rr.id, u.full_name, u.email, COALESCE(u.organization_name, ''), rr.created_at
			FROM registration_requests rr
			JOIN users u ON u.id = rr.user_id
			WHERE rr.status = 'pending'
			ORDER BY rr.created_at ASC
			LIMIT 4
		`
		regRows, err := s.pool.Query(ctx, pendingRegsQ)
		if err != nil {
			return stats, fmt.Errorf("query dashboard pending registrations: %w", err)
		}
		defer regRows.Close()
		for regRows.Next() {
			var item web.DashboardPendingReg
			var createdAt time.Time
			if err := regRows.Scan(&item.ID, &item.ApplicantName, &item.ApplicantEmail, &item.Organization, &createdAt); err != nil {
				return stats, fmt.Errorf("scan dashboard pending registration: %w", err)
			}
			item.SubmittedAt = s.formatDashboardDateID(createdAt, false)
			stats.RecentPendingRegs = append(stats.RecentPendingRegs, item)
		}
		if err := regRows.Err(); err != nil {
			return stats, fmt.Errorf("iterate dashboard pending registrations: %w", err)
		}

		if p.HasRole(web.RoleSuperAdmin) {
			const auditQ = `
				SELECT COALESCE(NULLIF(BTRIM(u.full_name), ''), 'Sistem'), al.action, al.entity_type, al.created_at
				FROM audit_logs al
				LEFT JOIN users u ON u.id = al.actor_user_id
				ORDER BY al.created_at DESC
				LIMIT 4
			`
			auditRows, err := s.pool.Query(ctx, auditQ)
			if err != nil {
				return stats, fmt.Errorf("query dashboard audit logs: %w", err)
			}
			defer auditRows.Close()
			for auditRows.Next() {
				var item web.DashboardAuditItem
				var createdAt time.Time
				if err := auditRows.Scan(&item.ActorName, &item.Action, &item.EntityType, &createdAt); err != nil {
					return stats, fmt.Errorf("scan dashboard audit log: %w", err)
				}
				item.CreatedAt = s.formatDashboardDateID(createdAt, true)
				stats.RecentAuditLogs = append(stats.RecentAuditLogs, item)
			}
			if err := auditRows.Err(); err != nil {
				return stats, fmt.Errorf("iterate dashboard audit logs: %w", err)
			}
		}
	}

	if p.HasRole(web.RoleInstructor) {
		stats.HasInstructor = true
		const instSummaryQ = `
			SELECT
				(SELECT COUNT(*)::int FROM course_instructors ci WHERE ci.user_id = $1) AS course_count,
				(SELECT COUNT(*)::int FROM enrollments e JOIN course_instructors ci ON ci.course_id = e.course_id WHERE ci.user_id = $1 AND e.status = 'active') AS active_learners,
				(SELECT COUNT(*)::int FROM enrollments e JOIN course_instructors ci ON ci.course_id = e.course_id WHERE ci.user_id = $1 AND e.status = 'completed') AS completed_learners,
				(SELECT COUNT(*)::int FROM training_schedules ts
				 WHERE (ts.instructor_id = $1 OR EXISTS (SELECT 1 FROM course_instructors ci WHERE ci.course_id = ts.course_id AND ci.user_id = $1))
				   AND ts.status IN ('scheduled', 'ongoing')
				   AND ts.ends_at >= NOW()) AS upcoming_count
		`
		if err := s.pool.QueryRow(ctx, instSummaryQ, p.UserID).Scan(
			&stats.InstructorCourseCount,
			&stats.InstructorActiveLearners,
			&stats.InstructorCompletedLearners,
			&stats.InstructorUpcomingCount,
		); err != nil {
			return stats, fmt.Errorf("query instructor dashboard stats: %w", err)
		}

		const instCoursesQ = `
			SELECT
				c.id,
				c.code,
				c.title,
				c.status,
				(SELECT COUNT(*)::int FROM enrollments e WHERE e.course_id = c.id AND e.status = 'active') AS active_learners,
				(SELECT COUNT(*)::int FROM enrollments e WHERE e.course_id = c.id AND e.status = 'completed') AS completed_learners
			FROM courses c
			JOIN course_instructors ci ON ci.course_id = c.id
			WHERE ci.user_id = $1
			ORDER BY c.updated_at DESC
			LIMIT 5
		`
		courseRows, err := s.pool.Query(ctx, instCoursesQ, p.UserID)
		if err != nil {
			return stats, fmt.Errorf("query instructor dashboard courses: %w", err)
		}
		defer courseRows.Close()
		for courseRows.Next() {
			var item web.DashboardInstructorCourse
			if err := courseRows.Scan(
				&item.CourseID,
				&item.Code,
				&item.Title,
				&item.Status,
				&item.ActiveLearners,
				&item.CompletedLearners,
			); err != nil {
				return stats, fmt.Errorf("scan instructor dashboard course: %w", err)
			}
			stats.InstructorCourses = append(stats.InstructorCourses, item)
		}
		if err := courseRows.Err(); err != nil {
			return stats, fmt.Errorf("iterate instructor dashboard courses: %w", err)
		}

		const instSchedulesQ = `
			SELECT
				ts.id,
				ts.course_id,
				c.title,
				ts.title,
				ts.delivery_mode,
				ts.starts_at,
				(SELECT COUNT(*)::int FROM enrollments e WHERE e.schedule_id = ts.id AND e.status IN ('active', 'completed')) AS enrolled_count
			FROM training_schedules ts
			JOIN courses c ON c.id = ts.course_id
			WHERE (ts.instructor_id = $1 OR EXISTS (SELECT 1 FROM course_instructors ci WHERE ci.course_id = ts.course_id AND ci.user_id = $1))
			  AND ts.status IN ('scheduled', 'ongoing')
			  AND ts.ends_at >= NOW()
			ORDER BY ts.starts_at ASC
			LIMIT 4
		`
		schedRows, err := s.pool.Query(ctx, instSchedulesQ, p.UserID)
		if err != nil {
			return stats, fmt.Errorf("query instructor dashboard schedules: %w", err)
		}
		defer schedRows.Close()
		for schedRows.Next() {
			var item web.DashboardUpcomingSchedule
			var startsAt time.Time
			if err := schedRows.Scan(
				&item.ScheduleID,
				&item.CourseID,
				&item.CourseTitle,
				&item.Title,
				&item.DeliveryMode,
				&startsAt,
				&item.EnrolledCount,
			); err != nil {
				return stats, fmt.Errorf("scan instructor dashboard schedule: %w", err)
			}
			item.StartsAt = startsAt.In(s.Location()).Format("02 Jan 2006, 15:04")
			stats.InstructorSchedules = append(stats.InstructorSchedules, item)
		}
		if err := schedRows.Err(); err != nil {
			return stats, fmt.Errorf("iterate instructor dashboard schedules: %w", err)
		}
	}

	if p.HasRole(web.RoleLearner) {
		stats.HasLearner = true
		const learnerQ = `
			SELECT
				(SELECT COUNT(*)::int FROM enrollments WHERE user_id = $1 AND status IN ('active', 'completed')) AS learner_courses,
				(SELECT COUNT(*)::int FROM enrollments WHERE user_id = $1 AND status = 'active') AS learner_active,
				(SELECT COUNT(*)::int FROM enrollments WHERE user_id = $1 AND status = 'completed') AS learner_completed,
				(SELECT COUNT(*)::int FROM certificates cert JOIN enrollments e ON e.id = cert.enrollment_id WHERE e.user_id = $1 AND cert.status = 'active') AS learner_certs
		`
		if err := s.pool.QueryRow(ctx, learnerQ, p.UserID).Scan(
			&stats.LearnerCourses,
			&stats.LearnerActive,
			&stats.LearnerCompleted,
			&stats.LearnerCerts,
		); err != nil {
			return stats, fmt.Errorf("query learner dashboard stats: %w", err)
		}

		const learnerCoursesQ = `
			SELECT
				e.id,
				c.id,
				c.code,
				c.slug,
				c.title,
				e.status,
				COALESCE(ts.title, ''),
				(SELECT COUNT(*)::int
				 FROM lessons l
				 JOIN course_modules cm ON cm.id = l.module_id
				 WHERE cm.course_id = c.id
				   AND cm.is_published = TRUE
				   AND l.is_published = TRUE
				   AND l.is_mandatory = TRUE) AS total_mandatory,
				(SELECT COUNT(*)::int
				 FROM lesson_progress lp
				 JOIN lessons l ON l.id = lp.lesson_id
				 JOIN course_modules cm ON cm.id = l.module_id
				 WHERE lp.enrollment_id = e.id
				   AND lp.status = 'completed'
				   AND cm.course_id = c.id
				   AND cm.is_published = TRUE
				   AND l.is_published = TRUE
				   AND l.is_mandatory = TRUE) AS completed_mandatory
			FROM enrollments e
			JOIN courses c ON c.id = e.course_id
			LEFT JOIN training_schedules ts ON ts.id = e.schedule_id
			WHERE e.user_id = $1 AND e.status IN ('active', 'completed')
			ORDER BY CASE WHEN e.status = 'active' THEN 0 ELSE 1 END, e.updated_at DESC
			LIMIT 4
		`
		lrnRows, err := s.pool.Query(ctx, learnerCoursesQ, p.UserID)
		if err != nil {
			return stats, fmt.Errorf("query learner dashboard courses: %w", err)
		}
		defer lrnRows.Close()
		for lrnRows.Next() {
			var item web.DashboardLearnerCourse
			if err := lrnRows.Scan(
				&item.EnrollmentID,
				&item.CourseID,
				&item.CourseCode,
				&item.CourseSlug,
				&item.CourseTitle,
				&item.Status,
				&item.ScheduleTitle,
				&item.TotalLessons,
				&item.CompletedLessons,
			); err != nil {
				return stats, fmt.Errorf("scan learner dashboard course: %w", err)
			}
			if item.Status == "completed" {
				item.ProgressPct = 100
			} else if item.TotalLessons > 0 {
				item.ProgressPct = (item.CompletedLessons * 100) / item.TotalLessons
				if item.ProgressPct > 100 {
					item.ProgressPct = 100
				}
			}
			stats.LearnerEnrolls = append(stats.LearnerEnrolls, item)
		}
		if err := lrnRows.Err(); err != nil {
			return stats, fmt.Errorf("iterate learner dashboard courses: %w", err)
		}
	}

	return stats, nil
}

// GetAdminOverview computes platform-wide metrics for /admin/reports. It
// deliberately takes no ReportFilter: the KPI cards sit above the filter form
// and outside the HTMX-swapped report body (see OverviewMetrics), so they
// always describe the whole platform, not the filtered enrollment list.
func (s *Service) GetAdminOverview(ctx context.Context) (OverviewMetrics, error) {
	const q = `
		SELECT
			(SELECT COUNT(*)::int FROM users) AS total_users,
			(SELECT COUNT(*)::int FROM users WHERE status = 'active') AS active_users,
			(SELECT COUNT(*)::int FROM registration_requests WHERE status = 'pending') AS pending_regs,
			(SELECT COUNT(*)::int FROM courses WHERE status = 'published') AS published_courses,
			(SELECT COUNT(*)::int FROM enrollments) AS total_enrollments,
			(SELECT COUNT(*)::int FROM enrollments WHERE status = 'active') AS active_enrollments,
			(SELECT COUNT(*)::int FROM enrollments WHERE status = 'completed') AS completed_enrollments,
			(SELECT COUNT(*)::int FROM assessment_attempts WHERE status = 'submitted') AS submitted_attempts,
			(SELECT COUNT(*)::int FROM assessment_attempts WHERE status = 'submitted' AND passed = TRUE) AS passed_attempts,
			(SELECT COUNT(*)::int FROM certificates WHERE status = 'active') AS active_certs,
			(SELECT COUNT(*)::int FROM certificates WHERE status = 'revoked') AS revoked_certs,
			(SELECT COUNT(*)::int FROM certificates WHERE pdf_status = 'failed') AS failed_pdfs
	`
	var m OverviewMetrics
	if err := s.pool.QueryRow(ctx, q).Scan(
		&m.TotalUsers, &m.ActiveUsers, &m.PendingRegistrations, &m.PublishedCourses,
		&m.TotalEnrollments, &m.ActiveEnrollments, &m.CompletedEnrollments,
		&m.SubmittedAttempts, &m.PassedAttempts,
		&m.ActiveCertificates, &m.RevokedCertificates, &m.FailedCertificatePDF,
	); err != nil {
		return OverviewMetrics{}, fmt.Errorf("query overview metrics: %w", err)
	}
	if m.TotalEnrollments > 0 {
		m.CompletionRatePct = float64(m.CompletedEnrollments*100) / float64(m.TotalEnrollments)
	}
	if m.SubmittedAttempts > 0 {
		m.AssessmentPassPct = float64(m.PassedAttempts*100) / float64(m.SubmittedAttempts)
	}
	return m, nil
}

// ListCourseSummaries returns per-course enrollment, completion, assessment, and certificate stats.
// A non-empty but invalid FromDate/ToDate (or FromDate after ToDate) returns
// ErrValidation instead of silently dropping the date filter.
func (s *Service) ListCourseSummaries(ctx context.Context, f ReportFilter) ([]CourseReportRow, error) {
	fromTime, toTime, err := s.parseDateRangeValidated(f.FromDate, f.ToDate)
	if err != nil {
		return nil, err
	}
	status := normalizeEnrollStatus(f.Status)

	const q = `
		WITH filtered_enrollments AS (
			SELECT e.id, e.course_id, e.status
			FROM enrollments e
			WHERE ($1::bigint = 0 OR e.course_id = $1)
			  AND ($2 = 'all' OR e.status = $2)
			  AND ($3::timestamptz IS NULL OR e.enrolled_at >= $3)
			  AND ($4::timestamptz IS NULL OR e.enrolled_at < $4)
		)
		SELECT c.id, c.code, c.title, c.status,
		       COUNT(fe.id)::int AS total_enrollments,
		       COUNT(fe.id) FILTER (WHERE fe.status = 'completed')::int AS completed_count,
		       COALESCE((
		           SELECT COUNT(*)::int
		           FROM assessment_attempts aa
		           JOIN assessments a ON a.id = aa.assessment_id
		           WHERE a.course_id = c.id AND aa.status = 'submitted'
		             AND ($3::timestamptz IS NULL OR aa.submitted_at >= $3)
		             AND ($4::timestamptz IS NULL OR aa.submitted_at < $4)
		       ), 0) AS submitted_attempts,
		       COALESCE((
		           SELECT COUNT(*)::int
		           FROM assessment_attempts aa
		           JOIN assessments a ON a.id = aa.assessment_id
		           WHERE a.course_id = c.id AND aa.status = 'submitted' AND aa.passed = TRUE
		             AND ($3::timestamptz IS NULL OR aa.submitted_at >= $3)
		             AND ($4::timestamptz IS NULL OR aa.submitted_at < $4)
		       ), 0) AS passed_attempts,
		       COALESCE((
		           SELECT COUNT(*)::int
		           FROM certificates cert
		           JOIN enrollments e2 ON e2.id = cert.enrollment_id
		           WHERE e2.course_id = c.id AND cert.status = 'active'
		             AND ($3::timestamptz IS NULL OR cert.issued_at >= $3)
		             AND ($4::timestamptz IS NULL OR cert.issued_at < $4)
		       ), 0) AS active_certificates
		FROM courses c
		LEFT JOIN filtered_enrollments fe ON fe.course_id = c.id
		WHERE ($1::bigint = 0 OR c.id = $1)
		GROUP BY c.id
		ORDER BY c.title ASC
	`
	rows, err := s.pool.Query(ctx, q, f.CourseID, status, fromTime, toTime)
	if err != nil {
		return nil, fmt.Errorf("list course report summaries: %w", err)
	}
	defer rows.Close()

	var list []CourseReportRow
	for rows.Next() {
		var r CourseReportRow
		if err := rows.Scan(
			&r.CourseID, &r.CourseCode, &r.CourseTitle, &r.Status,
			&r.TotalEnrollments, &r.CompletedCount,
			&r.SubmittedAttempts, &r.PassedAttempts, &r.ActiveCertificates,
		); err != nil {
			return nil, fmt.Errorf("scan course report row: %w", err)
		}
		if r.TotalEnrollments > 0 {
			r.CompletionRatePct = float64(r.CompletedCount*100) / float64(r.TotalEnrollments)
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// ListEnrollmentReport returns filtered, paginated enrollment report rows.
// A non-empty but invalid FromDate/ToDate (or FromDate after ToDate) returns
// ErrValidation instead of silently dropping the date filter.
func (s *Service) ListEnrollmentReport(ctx context.Context, f ReportFilter, page, pageSize int) ([]EnrollmentReportRow, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 5000 {
		pageSize = 25
	}
	fromTime, toTime, err := s.parseDateRangeValidated(f.FromDate, f.ToDate)
	if err != nil {
		return nil, 0, err
	}
	status := normalizeEnrollStatus(f.Status)

	const countQ = `
		SELECT COUNT(*)::int
		FROM enrollments e
		WHERE ($1::bigint = 0 OR e.course_id = $1)
		  AND ($2 = 'all' OR e.status = $2)
		  AND ($3::timestamptz IS NULL OR e.enrolled_at >= $3)
		  AND ($4::timestamptz IS NULL OR e.enrolled_at < $4)
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, f.CourseID, status, fromTime, toTime).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count enrollment report: %w", err)
	}

	const listQ = `
		SELECT e.id, u.full_name, u.email, u.category, u.organization_name,
		       c.code, c.title, e.status, e.enrolled_at, e.completed_at,
		       COALESCE(cert.certificate_number, ''), COALESCE(cert.status, '')
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		JOIN courses c ON c.id = e.course_id
		LEFT JOIN certificates cert ON cert.enrollment_id = e.id
		WHERE ($1::bigint = 0 OR e.course_id = $1)
		  AND ($2 = 'all' OR e.status = $2)
		  AND ($3::timestamptz IS NULL OR e.enrolled_at >= $3)
		  AND ($4::timestamptz IS NULL OR e.enrolled_at < $4)
		ORDER BY e.enrolled_at DESC, e.id DESC
		LIMIT $5 OFFSET $6
	`
	rows, err := s.pool.Query(ctx, listQ, f.CourseID, status, fromTime, toTime, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("list enrollment report: %w", err)
	}
	defer rows.Close()

	var list []EnrollmentReportRow
	for rows.Next() {
		var r EnrollmentReportRow
		if err := rows.Scan(
			&r.EnrollmentID, &r.UserName, &r.UserEmail, &r.UserCategory, &r.OrganizationName,
			&r.CourseCode, &r.CourseTitle, &r.Status, &r.EnrolledAt, &r.CompletedAt,
			&r.CertificateNumber, &r.CertificateStatus,
		); err != nil {
			return nil, 0, fmt.Errorf("scan enrollment report row: %w", err)
		}
		list = append(list, r)
	}
	return list, total, rows.Err()
}

// exportChunkSize bounds how many enrollment rows one export page loads into
// memory at a time; the export itself has no total row cap.
const exportChunkSize = 1000

// ExportEnrollmentsCSV streams ALL filtered enrollment report rows as CSV
// (formula-injection sanitized) using keyset pagination on
// (enrolled_at, id): unlike OFFSET paging, rows inserted during the export
// cannot shift already-exported rows into a later chunk (duplicates) or push
// rows past the cursor (skips), and no COUNT(*) runs per chunk. The first
// chunk is fetched before anything is written, so a validation or query error
// on chunk 1 leaves w untouched; a later error returns after partial output.
func (s *Service) ExportEnrollmentsCSV(ctx context.Context, f ReportFilter, w io.Writer) error {
	fromTime, toTime, err := s.parseDateRangeValidated(f.FromDate, f.ToDate)
	if err != nil {
		return err
	}
	status := normalizeEnrollStatus(f.Status)
	const chunkQ = `
		SELECT e.id, u.full_name, u.email, u.category, u.organization_name,
		       c.code, c.title, e.status, e.enrolled_at, e.completed_at,
		       COALESCE(cert.certificate_number, ''), COALESCE(cert.status, '')
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		JOIN courses c ON c.id = e.course_id
		LEFT JOIN certificates cert ON cert.enrollment_id = e.id
		WHERE ($1::bigint = 0 OR e.course_id = $1)
		  AND ($2 = 'all' OR e.status = $2)
		  AND ($3::timestamptz IS NULL OR e.enrolled_at >= $3)
		  AND ($4::timestamptz IS NULL OR e.enrolled_at < $4)
		  AND ($5::timestamptz IS NULL OR (e.enrolled_at, e.id) < ($5, $6))
		ORDER BY e.enrolled_at DESC, e.id DESC
		LIMIT $7
	`
	cw := newCSVReportWriter(w, s.Location())
	var cursorTime *time.Time
	var cursorID int64
	for first := true; ; first = false {
		rows, err := s.pool.Query(ctx, chunkQ, f.CourseID, status, fromTime, toTime, cursorTime, cursorID, exportChunkSize)
		if err != nil {
			return fmt.Errorf("export enrollment report chunk: %w", err)
		}
		var chunk []EnrollmentReportRow
		for rows.Next() {
			var r EnrollmentReportRow
			if err := rows.Scan(
				&r.EnrollmentID, &r.UserName, &r.UserEmail, &r.UserCategory, &r.OrganizationName,
				&r.CourseCode, &r.CourseTitle, &r.Status, &r.EnrolledAt, &r.CompletedAt,
				&r.CertificateNumber, &r.CertificateStatus,
			); err != nil {
				rows.Close()
				return fmt.Errorf("scan enrollment export row: %w", err)
			}
			chunk = append(chunk, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("export enrollment report chunk: %w", err)
		}
		if first {
			if err := cw.writeHeader(); err != nil {
				return err
			}
		}
		if err := cw.writeRows(chunk); err != nil {
			return err
		}
		if len(chunk) < exportChunkSize {
			break
		}
		last := chunk[len(chunk)-1]
		cursorTime = &last.EnrolledAt
		cursorID = last.EnrollmentID
	}
	return cw.flush()
}

// GetInstructorCourseReport returns course-level summary metrics for an assigned instructor.
func (s *Service) GetInstructorCourseReport(ctx context.Context, courseID int64) (InstructorCourseReport, error) {
	const q = `
		SELECT
			(SELECT COUNT(*)::int FROM enrollments WHERE course_id = $1) AS total_enrollments,
			(SELECT COUNT(*)::int FROM enrollments WHERE course_id = $1 AND status = 'active') AS active_enrollments,
			(SELECT COUNT(*)::int FROM enrollments WHERE course_id = $1 AND status = 'completed') AS completed_count,
			(SELECT COUNT(*)::int FROM assessment_attempts aa JOIN assessments a ON a.id = aa.assessment_id WHERE a.course_id = $1 AND aa.status = 'submitted') AS submitted_attempts,
			(SELECT COUNT(*)::int FROM assessment_attempts aa JOIN assessments a ON a.id = aa.assessment_id WHERE a.course_id = $1 AND aa.status = 'submitted' AND aa.passed = TRUE) AS passed_attempts,
			(SELECT COUNT(*)::int FROM schedule_attendances sa JOIN training_schedules ts ON ts.id = sa.schedule_id WHERE ts.course_id = $1 AND sa.status = 'present') AS present_attendances,
			(SELECT COUNT(*)::int FROM certificates cert JOIN enrollments e ON e.id = cert.enrollment_id WHERE e.course_id = $1 AND cert.status = 'active') AS active_certs
	`
	rep := InstructorCourseReport{CourseID: courseID}
	if err := s.pool.QueryRow(ctx, q, courseID).Scan(
		&rep.TotalEnrollments,
		&rep.ActiveEnrollments,
		&rep.CompletedCount,
		&rep.SubmittedAttempts,
		&rep.PassedAttempts,
		&rep.PresentAttendances,
		&rep.ActiveCertificates,
	); err != nil {
		return InstructorCourseReport{}, fmt.Errorf("query instructor course report: %w", err)
	}
	if rep.TotalEnrollments > 0 {
		rep.CompletionRatePct = float64(rep.CompletedCount*100) / float64(rep.TotalEnrollments)
	}
	if rep.SubmittedAttempts > 0 {
		rep.AssessmentPassPct = float64(rep.PassedAttempts*100) / float64(rep.SubmittedAttempts)
	}
	return rep, nil
}

// ListAuditLogs queries audit_logs with optional action, entity_type, and search filtering.
// ListAuditLogs returns audit rows. Non-super-admin viewers (learning_admin,
// who has read access per ADR-009) get PII-redacted rows: sensitive metadata
// keys removed, IP masked, super-admin actor email hidden, and search limited
// to action/entity so it cannot be used as an email/IP oracle.
func (s *Service) ListAuditLogs(ctx context.Context, viewerIsSuperAdmin bool, actionFilter, entityFilter, search string, page, pageSize int) ([]AuditLogRow, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 30
	}
	act := strings.TrimSpace(actionFilter)
	ent := strings.TrimSpace(entityFilter)
	searchLike := validate.LikePattern(search)

	const countQ = `
		SELECT COUNT(*)::int
		FROM audit_logs al
		LEFT JOIN users u ON u.id = al.actor_user_id
		WHERE ($1 = '' OR al.action = $1)
		  AND ($2 = '' OR al.entity_type = $2)
		  AND ($3 = '' OR LOWER(al.action) LIKE $3 OR LOWER(al.entity_type) LIKE $3 OR ($4 AND (LOWER(COALESCE(u.email, '')) LIKE $3 OR LOWER(al.ip_address) LIKE $3)))
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, act, ent, searchLike, viewerIsSuperAdmin).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count audit logs: %w", err)
	}

	const listQ = `
		SELECT al.id, COALESCE(u.full_name, 'Sistem'), COALESCE(u.email, ''),
		       al.action, al.entity_type, al.entity_id, al.metadata::text, al.ip_address, al.created_at,
		       EXISTS (SELECT 1 FROM user_roles ur JOIN roles ro ON ro.id = ur.role_id WHERE ur.user_id = al.actor_user_id AND ro.code = 'super_admin')
		FROM audit_logs al
		LEFT JOIN users u ON u.id = al.actor_user_id
		WHERE ($1 = '' OR al.action = $1)
		  AND ($2 = '' OR al.entity_type = $2)
		  AND ($3 = '' OR LOWER(al.action) LIKE $3 OR LOWER(al.entity_type) LIKE $3 OR ($6 AND (LOWER(COALESCE(u.email, '')) LIKE $3 OR LOWER(al.ip_address) LIKE $3)))
		ORDER BY al.created_at DESC, al.id DESC
		LIMIT $4 OFFSET $5
	`
	rows, err := s.pool.Query(ctx, listQ, act, ent, searchLike, pageSize, (page-1)*pageSize, viewerIsSuperAdmin)
	if err != nil {
		return nil, 0, fmt.Errorf("list audit logs: %w", err)
	}
	defer rows.Close()

	var list []AuditLogRow
	for rows.Next() {
		var r AuditLogRow
		var actorIsSuperAdmin bool
		if err := rows.Scan(&r.ID, &r.ActorName, &r.ActorEmail, &r.Action, &r.EntityType, &r.EntityID, &r.Metadata, &r.IPAddress, &r.CreatedAt, &actorIsSuperAdmin); err != nil {
			return nil, 0, fmt.Errorf("scan audit log row: %w", err)
		}
		if !viewerIsSuperAdmin {
			r.Metadata = redactAuditMetadata(r.Metadata)
			r.IPAddress = maskIPAddress(r.IPAddress)
			if actorIsSuperAdmin {
				r.ActorEmail = ""
			}
		}
		list = append(list, r)
	}
	return list, total, rows.Err()
}

var auditPIIKeys = map[string]bool{"email": true, "full_name": true, "review_notes": true, "reason": true, "filename": true}

// redactAuditMetadata strips PII keys from audit metadata JSON for
// non-super-admin viewers, including historical rows written before writers
// stopped recording redundant PII.
func redactAuditMetadata(metadata string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(metadata), &m); err != nil {
		return "{}"
	}
	for k := range m {
		if auditPIIKeys[k] {
			delete(m, k)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func maskIPAddress(ip string) string {
	if i := strings.LastIndex(ip, "."); i >= 0 {
		return ip[:i+1] + "x"
	}
	if i := strings.LastIndex(ip, ":"); i >= 0 {
		return ip[:i+1] + "x"
	}
	return ip
}

// ListSettings returns all system_settings ordered by key.
func (s *Service) ListSettings(ctx context.Context) ([]SystemSetting, error) {
	rows, err := s.pool.Query(ctx, `SELECT key, value, description, updated_at FROM system_settings ORDER BY key ASC`)
	if err != nil {
		return nil, fmt.Errorf("list system settings: %w", err)
	}
	defer rows.Close()

	var list []SystemSetting
	for rows.Next() {
		var st SystemSetting
		if err := rows.Scan(&st.Key, &st.Value, &st.Description, &st.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan system setting: %w", err)
		}
		list = append(list, st)
	}
	return list, rows.Err()
}

var allowedSettingKeys = map[string]bool{
	"org_name":                    true,
	"app_name":                    true,
	"certificate_number_prefix":   true,
	"certificate_signatory_name":  true,
	"certificate_signatory_title": true,
	"max_upload_size_mb":          true,
}

// UpdateSettings validates and updates allowed system_settings keys atomically with audit logging.
func (s *Service) UpdateSettings(ctx context.Context, actorID int64, values map[string]string, ip string) error {
	cleaned := make(map[string]string)
	for k, raw := range values {
		if !allowedSettingKeys[k] {
			continue
		}
		v := strings.TrimSpace(raw)
		if v == "" {
			return fmt.Errorf("%w: nilai pengaturan %q tidak boleh kosong", ErrValidation, k)
		}
		if k == "certificate_number_prefix" && !isValidCertPrefix(v) {
			return fmt.Errorf("%w: prefix nomor sertifikat hanya boleh berisi huruf, angka, '/', '-', atau '_' (1-32 karakter)", ErrValidation)
		}
		if k == "max_upload_size_mb" {
			mb, err := strconv.Atoi(v)
			if err != nil || mb < 1 || mb > 50 {
				return fmt.Errorf("%w: batas ukuran unggahan harus antara 1 hingga 50 MB", ErrValidation)
			}
			v = strconv.Itoa(mb)
		}
		cleaned[k] = v
	}
	if len(cleaned) == 0 {
		return fmt.Errorf("%w: tidak ada pengaturan yang diubah", ErrValidation)
	}

	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		const updQ = `
			UPDATE system_settings
			SET value = $1, updated_by = $2, updated_at = NOW()
			WHERE key = $3
		`
		for k, v := range cleaned {
			tag, err := tx.Exec(ctx, updQ, v, actorID, k)
			if err != nil {
				return fmt.Errorf("update setting %s: %w", k, err)
			}
			// A missing seed row must not look like a successful update:
			// fail so the transaction (including the audit entry below)
			// rolls back instead of recording a change that never happened.
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("%w: pengaturan %q tidak ditemukan di basis data", ErrValidation, k)
			}
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "system_settings.updated",
			EntityType:  "system_settings",
			Metadata:    map[string]any{"keys": keysList(cleaned)},
			IPAddress:   ip,
		})
	})
	if err == nil {
		s.brandingMu.Lock()
		s.brandingExpiry = time.Time{}
		s.brandingMu.Unlock()
	}
	return err
}

func isValidCertPrefix(s string) bool {
	if len(s) < 1 || len(s) > 32 || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '/' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func keysList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func normalizeEnrollStatus(s string) string {
	switch strings.TrimSpace(s) {
	case "active", "completed", "dropped":
		return strings.TrimSpace(s)
	default:
		return "all"
	}
}

// parseDateRangeValidated parses the optional YYYY-MM-DD report filter dates
// in the application timezone. An empty date means "no bound"; a non-empty
// date that does not parse, or a from-date after the to-date, is an
// ErrValidation rather than a silently dropped filter. The returned to-bound
// is end-exclusive (midnight after ToDate), so ToDate itself is included.
func (s *Service) parseDateRangeValidated(fromStr, toStr string) (*time.Time, *time.Time, error) {
	loc := s.Location()
	var fromPtr, toPtr *time.Time
	var fromDate, toDate time.Time
	if v := strings.TrimSpace(fromStr); v != "" {
		t, err := time.ParseInLocation("2006-01-02", v, loc)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: tanggal mulai %q tidak valid, gunakan format YYYY-MM-DD", ErrValidation, v)
		}
		fromDate = t
		fromPtr = &t
	}
	if v := strings.TrimSpace(toStr); v != "" {
		t, err := time.ParseInLocation("2006-01-02", v, loc)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: tanggal selesai %q tidak valid, gunakan format YYYY-MM-DD", ErrValidation, v)
		}
		toDate = t
		endExclusive := t.AddDate(0, 0, 1)
		toPtr = &endExclusive
	}
	if fromPtr != nil && toPtr != nil && fromDate.After(toDate) {
		return nil, nil, fmt.Errorf("%w: tanggal mulai tidak boleh setelah tanggal selesai", ErrValidation)
	}
	return fromPtr, toPtr, nil
}
