package report

import (
	"context"
	"fmt"
	"inpartner-lms/internal/web"
	"log/slog"
	"time"
)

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

	markPartialErr := func(section string, err error) {
		stats.LoadError = true
		slog.Warn("load dashboard section failed", "section", section, "user_id", p.UserID, "error", err)
	}

	if p.IsAdmin() {
		stats.HasAdmin = true
		s.loadAdminDashboard(ctx, p, &stats, markPartialErr)
	}

	// The session principal can carry a stale instructor role after an
	// admin revokes it; dashboard counts/lists must follow the current
	// database role, not stale course_instructors assignments alone.
	hasInstructorRole := false
	if p.HasRole(web.RoleInstructor) {
		if err := s.pool.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id WHERE ur.user_id = $1 AND r.code = 'instructor')`,
			p.UserID).Scan(&hasInstructorRole); err != nil {
			markPartialErr("instructor_role_check", err)
		}
	}
	if hasInstructorRole {
		stats.HasInstructor = true
		s.loadInstructorDashboard(ctx, p.UserID, &stats, markPartialErr)
	}

	if p.HasRole(web.RoleLearner) {
		stats.HasLearner = true
		s.loadLearnerDashboard(ctx, p.UserID, &stats, markPartialErr)
	}

	return stats, nil
}

func (s *Service) loadAdminDashboard(ctx context.Context, p *web.Principal, stats *web.DashboardStats, onErr func(string, error)) {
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
			(SELECT COUNT(*)::int FROM certificates WHERE status = 'active' AND pdf_status = 'failed') AS failed_cert_pdfs,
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
		onErr("admin_summary", err)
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
		onErr("admin_pending_registrations", err)
	} else {
		defer regRows.Close()
		for regRows.Next() {
			var item web.DashboardPendingReg
			var createdAt time.Time
			if err := regRows.Scan(&item.ID, &item.ApplicantName, &item.ApplicantEmail, &item.Organization, &createdAt); err != nil {
				onErr("admin_pending_registrations_scan", err)
				break
			}
			item.SubmittedAt = s.formatDashboardDateID(createdAt, false)
			stats.RecentPendingRegs = append(stats.RecentPendingRegs, item)
		}
		if err := regRows.Err(); err != nil {
			onErr("admin_pending_registrations_iter", err)
		}
	}

	if p.HasRole(web.RoleSuperAdmin) {
		const auditQ = `
			SELECT COALESCE(NULLIF(BTRIM(u.full_name), ''), 'Sistem'), al.action,
			       CASE WHEN al.entity_id IS NOT NULL THEN al.entity_type || ' #' || al.entity_id::text ELSE al.entity_type END,
			       al.created_at
			FROM audit_logs al
			LEFT JOIN users u ON u.id = al.actor_user_id
			ORDER BY al.created_at DESC
			LIMIT 4
		`
		auditRows, err := s.pool.Query(ctx, auditQ)
		if err != nil {
			onErr("super_admin_audit_logs", err)
		} else {
			defer auditRows.Close()
			for auditRows.Next() {
				var item web.DashboardAuditItem
				var createdAt time.Time
				if err := auditRows.Scan(&item.ActorName, &item.Action, &item.EntityType, &createdAt); err != nil {
					onErr("super_admin_audit_logs_scan", err)
					break
				}
				item.CreatedAt = s.formatDashboardDateID(createdAt, true)
				stats.RecentAuditLogs = append(stats.RecentAuditLogs, item)
			}
			if err := auditRows.Err(); err != nil {
				onErr("super_admin_audit_logs_iter", err)
			}
		}
	}
}

func (s *Service) loadInstructorDashboard(ctx context.Context, userID int64, stats *web.DashboardStats, onErr func(string, error)) {
	const instSummaryQ = `
		SELECT
			(SELECT COUNT(*)::int FROM course_instructors ci JOIN courses c ON c.id = ci.course_id WHERE ci.user_id = $1 AND c.status <> 'archived') AS course_count,
			(SELECT COUNT(*)::int FROM enrollments e JOIN course_instructors ci ON ci.course_id = e.course_id JOIN courses c ON c.id = e.course_id WHERE ci.user_id = $1 AND c.status <> 'archived' AND e.status = 'active') AS active_learners,
			(SELECT COUNT(*)::int FROM enrollments e JOIN course_instructors ci ON ci.course_id = e.course_id JOIN courses c ON c.id = e.course_id WHERE ci.user_id = $1 AND c.status <> 'archived' AND e.status = 'completed') AS completed_learners,
			(SELECT COUNT(*)::int FROM training_schedules ts
			 JOIN courses c ON c.id = ts.course_id
			 WHERE (ts.instructor_id = $1 OR EXISTS (SELECT 1 FROM course_instructors ci WHERE ci.course_id = ts.course_id AND ci.user_id = $1))
			   AND c.status <> 'archived'
			   AND ts.status IN ('scheduled', 'ongoing')
			   AND ts.ends_at >= NOW()) AS upcoming_count
	`
	if err := s.pool.QueryRow(ctx, instSummaryQ, userID).Scan(
		&stats.InstructorCourseCount,
		&stats.InstructorActiveLearners,
		&stats.InstructorCompletedLearners,
		&stats.InstructorUpcomingCount,
	); err != nil {
		onErr("instructor_summary", err)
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
		WHERE ci.user_id = $1 AND c.status <> 'archived'
		ORDER BY c.updated_at DESC
		LIMIT 5
	`
	courseRows, err := s.pool.Query(ctx, instCoursesQ, userID)
	if err != nil {
		onErr("instructor_courses", err)
	} else {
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
				onErr("instructor_courses_scan", err)
				break
			}
			stats.InstructorCourses = append(stats.InstructorCourses, item)
		}
		if err := courseRows.Err(); err != nil {
			onErr("instructor_courses_iter", err)
		}
	}

	const instSchedulesQ = `
		SELECT
			ts.id,
			ts.course_id,
			c.title,
			ts.title,
			ts.delivery_mode,
			ts.starts_at,
			(SELECT COUNT(*)::int FROM enrollments e WHERE e.schedule_id = ts.id AND e.status = 'active') AS enrolled_count
		FROM training_schedules ts
		JOIN courses c ON c.id = ts.course_id
		WHERE (ts.instructor_id = $1 OR EXISTS (SELECT 1 FROM course_instructors ci WHERE ci.course_id = ts.course_id AND ci.user_id = $1))
		  AND c.status <> 'archived'
		  AND ts.status IN ('scheduled', 'ongoing')
		  AND ts.ends_at >= NOW()
		ORDER BY ts.starts_at ASC
		LIMIT 4
	`
	schedRows, err := s.pool.Query(ctx, instSchedulesQ, userID)
	if err != nil {
		onErr("instructor_schedules", err)
	} else {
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
				onErr("instructor_schedules_scan", err)
				break
			}
			item.StartsAt = s.formatDashboardDateID(startsAt, true)
			stats.InstructorSchedules = append(stats.InstructorSchedules, item)
		}
		if err := schedRows.Err(); err != nil {
			onErr("instructor_schedules_iter", err)
		}
	}
}

func (s *Service) loadLearnerDashboard(ctx context.Context, userID int64, stats *web.DashboardStats, onErr func(string, error)) {
	const learnerQ = `
		SELECT
			(SELECT COUNT(*)::int FROM enrollments WHERE user_id = $1 AND status IN ('active', 'completed')) AS learner_courses,
			(SELECT COUNT(*)::int FROM enrollments WHERE user_id = $1 AND status = 'active') AS learner_active,
			(SELECT COUNT(*)::int FROM enrollments WHERE user_id = $1 AND status = 'completed') AS learner_completed,
			(SELECT COUNT(*)::int FROM certificates cert JOIN enrollments e ON e.id = cert.enrollment_id WHERE e.user_id = $1 AND cert.status = 'active') AS learner_certs
	`
	if err := s.pool.QueryRow(ctx, learnerQ, userID).Scan(
		&stats.LearnerCourses,
		&stats.LearnerActive,
		&stats.LearnerCompleted,
		&stats.LearnerCerts,
	); err != nil {
		onErr("learner_summary", err)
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
	lrnRows, err := s.pool.Query(ctx, learnerCoursesQ, userID)
	if err != nil {
		onErr("learner_courses", err)
		return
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
			onErr("learner_courses_scan", err)
			break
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
		onErr("learner_courses_iter", err)
	}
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
