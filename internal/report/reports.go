package report

import (
	"context"
	"fmt"
	"strings"
)

// ListCourseSummaries returns per-course enrollment, completion, assessment, and certificate stats.
// A non-empty but invalid FromDate/ToDate (or FromDate after ToDate) returns
// ErrValidation instead of silently dropping the date filter.
func (s *Service) ListCourseSummaries(ctx context.Context, f ReportFilter) ([]CourseReportRow, error) {
	fromTime, toTime, err := s.parseDateRangeValidated(f.FromDate, f.ToDate)
	if err != nil {
		return nil, err
	}
	status, err := normalizeEnrollStatus(f.Status)
	if err != nil {
		return nil, err
	}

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
		LIMIT 5000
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
	} else if page > 1000 {
		page = 1000
	}
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 25
	}
	fromTime, toTime, err := s.parseDateRangeValidated(f.FromDate, f.ToDate)
	if err != nil {
		return nil, 0, err
	}
	status, err := normalizeEnrollStatus(f.Status)
	if err != nil {
		return nil, 0, err
	}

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

// normalizeEnrollStatus rejects unknown statuses instead of silently
// widening the filter to "all".
func normalizeEnrollStatus(s string) (string, error) {
	switch strings.TrimSpace(s) {
	case "", "all":
		return "all", nil
	case "active", "completed", "dropped":
		return strings.TrimSpace(s), nil
	default:
		return "", fmt.Errorf("%w: status enrollment tidak dikenal", ErrValidation)
	}
}
