package progress

import (
	"context"
	"errors"
	"fmt"

	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
)

// GetLessonProgressMap returns lesson_id -> status for enrollmentID.
func (s *Service) GetLessonProgressMap(ctx context.Context, enrollmentID int64) (map[int64]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT lesson_id, status FROM lesson_progress WHERE enrollment_id = $1`, enrollmentID)
	if err != nil {
		return nil, fmt.Errorf("query lesson progress map: %w", err)
	}
	defer rows.Close()

	res := make(map[int64]string)
	for rows.Next() {
		var lid int64
		var st string
		if err := rows.Scan(&lid, &st); err != nil {
			return nil, fmt.Errorf("scan lesson progress: %w", err)
		}
		res[lid] = st
	}
	return res, rows.Err()
}

// GetCourseProgressSnapshot computes the current CourseProgressSnapshot for enrollmentID.
func (s *Service) GetCourseProgressSnapshot(ctx context.Context, enrollmentID int64) (enrollment.CourseProgressSnapshot, error) {
	var (
		courseID   int64
		scheduleID *int64
		status     string
	)
	if err := s.pool.QueryRow(ctx, `SELECT course_id, schedule_id, status FROM enrollments WHERE id = $1`, enrollmentID).Scan(&courseID, &scheduleID, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return enrollment.CourseProgressSnapshot{}, ErrNotFound
		}
		return enrollment.CourseProgressSnapshot{}, fmt.Errorf("lookup enrollment snapshot: %w", err)
	}
	return loadSnapshotTx(ctx, s.pool, enrollmentID, courseID, scheduleID, status)
}

// GetCourseProgressSnapshots batch-loads progress snapshots for a slice of enrollment IDs.
func (s *Service) GetCourseProgressSnapshots(ctx context.Context, enrollmentIDs []int64) (map[int64]enrollment.CourseProgressSnapshot, error) {
	return loadSnapshotsTx(ctx, s.pool, enrollmentIDs)
}

type snapshotQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// loadSnapshotsTx is the batch snapshot query shared by the pool reader and
// in-transaction recompute. Attendance only counts on a schedule that was
// not cancelled and that the learner was enrolled for in time
// (enrolled_at <= ends_at): a cancelled session must not carry a
// certificate, and rescheduling a session earlier can invalidate a
// back-dated marking.
func loadSnapshotsTx(ctx context.Context, querier snapshotQuerier, enrollmentIDs []int64) (map[int64]enrollment.CourseProgressSnapshot, error) {
	res := make(map[int64]enrollment.CourseProgressSnapshot, len(enrollmentIDs))
	if len(enrollmentIDs) == 0 {
		return res, nil
	}

	q := `
		WITH target AS (
			SELECT e.id AS enrollment_id, e.course_id, e.schedule_id, e.status, e.enrolled_at,
			       c.require_mandatory_lessons, c.require_assessments,
			       c.min_assessment_score::float8 AS min_assessment_score, c.require_attendance,
			       (c.status = 'published' AND ` + web.AudienceAccessSQL("c", "u") + `) AS completable,
			       EXISTS (SELECT 1 FROM certificates cert WHERE cert.enrollment_id = e.id) AS has_certificate
			FROM enrollments e
			JOIN courses c ON c.id = e.course_id
			JOIN users u ON u.id = e.user_id
			WHERE e.id = ANY($1)
		),
		lesson_stats AS (
			SELECT t.enrollment_id,
			       COUNT(l.id)::int AS total_mandatory,
			       COUNT(lp.id) FILTER (WHERE lp.status = 'completed')::int AS completed_mandatory
			FROM target t
			LEFT JOIN course_modules cm ON cm.course_id = t.course_id AND cm.is_published = TRUE
			LEFT JOIN lessons l ON l.module_id = cm.id AND l.is_published = TRUE AND l.is_mandatory = TRUE
			LEFT JOIN lesson_progress lp ON lp.enrollment_id = t.enrollment_id AND lp.lesson_id = l.id
			GROUP BY t.enrollment_id
		),
		assess_best AS (
			SELECT t.enrollment_id,
			       a.id AS assessment_id,
			       MAX(aa.percentage)::float8 AS best_pct,
			       BOOL_OR(COALESCE(aa.passed, FALSE)) AS has_passed
			FROM target t
			JOIN assessments a ON a.course_id = t.course_id AND a.is_published = TRUE AND a.is_required = TRUE
			LEFT JOIN assessment_attempts aa ON aa.assessment_id = a.id AND aa.enrollment_id = t.enrollment_id AND aa.status = 'submitted'
			GROUP BY t.enrollment_id, a.id
		),
		assess_stats AS (
			SELECT enrollment_id,
			       COUNT(*)::int AS total_required,
			       COUNT(*) FILTER (WHERE has_passed)::int AS passed_required,
			       AVG(best_pct)::float8 AS avg_best
			FROM assess_best
			GROUP BY enrollment_id
		),
		att_stats AS (
			SELECT t.enrollment_id,
			       EXISTS (
			           SELECT 1
			           FROM schedule_attendances sa
			           JOIN training_schedules ts ON ts.id = sa.schedule_id
			           WHERE sa.enrollment_id = t.enrollment_id
			             AND sa.status = 'present'
			             AND ts.status <> 'cancelled'
			             AND t.enrolled_at <= ts.ends_at
			             AND (t.schedule_id IS NULL OR sa.schedule_id = t.schedule_id)
			       ) AS attendance_present
			FROM target t
		)
		SELECT t.enrollment_id,
		       t.status,
		       t.require_mandatory_lessons,
		       t.require_assessments,
		       t.min_assessment_score,
		       t.require_attendance,
		       COALESCE(ls.completed_mandatory, 0),
		       COALESCE(ls.total_mandatory, 0),
		       COALESCE(ast.passed_required, 0),
		       COALESCE(ast.total_required, 0),
		       ast.avg_best,
		       COALESCE(att.attendance_present, FALSE),
		       t.completable,
		       t.has_certificate
		FROM target t
		LEFT JOIN lesson_stats ls ON ls.enrollment_id = t.enrollment_id
		LEFT JOIN assess_stats ast ON ast.enrollment_id = t.enrollment_id
		LEFT JOIN att_stats att ON att.enrollment_id = t.enrollment_id
	`
	rows, err := querier.Query(ctx, q, enrollmentIDs)
	if err != nil {
		return nil, fmt.Errorf("batch load progress snapshots: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			snap   enrollment.CourseProgressSnapshot
			status string
		)
		if err := rows.Scan(
			&snap.EnrollmentID,
			&status,
			&snap.RequireMandatoryLessons,
			&snap.RequireAssessments,
			&snap.MinAssessmentScore,
			&snap.RequireAttendance,
			&snap.CompletedMandatoryLessons,
			&snap.TotalMandatoryLessons,
			&snap.PassedRequiredAssessments,
			&snap.TotalRequiredAssessments,
			&snap.AvgBestScore,
			&snap.AttendancePresent,
			&snap.Completable,
			&snap.HasCertificate,
		); err != nil {
			return nil, fmt.Errorf("scan progress snapshot: %w", err)
		}

		applyPolicyOutcome(&snap)
		snap.IsCompleted = status == "completed"
		res[snap.EnrollmentID] = snap
	}
	return res, rows.Err()
}

// ListLearnerProgress returns all active and completed enrollments with detailed progress snapshots for userID.
func (s *Service) ListLearnerProgress(ctx context.Context, userID int64) ([]LearnerProgressItem, error) {
	items, _, err := s.listLearnerProgress(ctx, userID, 0, 0)
	return items, err
}

// ListLearnerProgressPaged returns a single SQL-paginated page of active and
// completed enrollments with detailed progress snapshots for userID.
func (s *Service) ListLearnerProgressPaged(ctx context.Context, userID int64, page, pageSize int) ([]LearnerProgressItem, int, error) {
	if page < 1 {
		page = 1
	}
	if page > web.MaxPage {
		page = web.MaxPage
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return s.listLearnerProgress(ctx, userID, pageSize, (page-1)*pageSize)
}

func (s *Service) listLearnerProgress(ctx context.Context, userID int64, limit, offset int) ([]LearnerProgressItem, int, error) {
	whereSQL := `
		FROM enrollments e
		JOIN courses c ON c.id = e.course_id
		JOIN users u ON u.id = e.user_id
		WHERE e.user_id = $1 AND e.status IN ('active', 'completed') AND c.status = 'published'
		  AND ` + web.AudienceAccessSQL("c", "u")

	var total int
	if limit > 0 {
		if err := s.pool.QueryRow(ctx, `SELECT COUNT(*)::int `+whereSQL, userID).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count learner progress: %w", err)
		}
		if total == 0 {
			return nil, 0, nil
		}
	}

	q := `SELECT e.id, c.id, c.code, c.slug, c.title, e.status, e.enrolled_at, e.completed_at ` +
		whereSQL + ` ORDER BY e.enrolled_at DESC, e.id DESC`
	args := []any{userID}
	if limit > 0 {
		q += ` LIMIT $2 OFFSET $3`
		args = append(args, limit, offset)
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list learner progress: %w", err)
	}
	defer rows.Close()

	var items []LearnerProgressItem
	ids := make([]int64, 0)
	for rows.Next() {
		var it LearnerProgressItem
		if err := rows.Scan(
			&it.EnrollmentID, &it.CourseID, &it.CourseCode, &it.CourseSlug,
			&it.CourseTitle, &it.Status, &it.EnrolledAt, &it.CompletedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("scan learner progress: %w", err)
		}
		items = append(items, it)
		ids = append(ids, it.EnrollmentID)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if limit == 0 {
		total = len(items)
	}

	if len(ids) > 0 {
		snaps, err := s.GetCourseProgressSnapshots(ctx, ids)
		if err != nil {
			return nil, 0, err
		}
		for i := range items {
			items[i].Snapshot = snaps[items[i].EnrollmentID]
		}
	}
	return items, total, nil
}

type queryRunner interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func loadSnapshotTx(ctx context.Context, q queryRunner, enrollmentID, courseID int64, scheduleID *int64, status string) (enrollment.CourseProgressSnapshot, error) {
	snap := enrollment.CourseProgressSnapshot{
		EnrollmentID: enrollmentID,
		IsCompleted:  status == "completed",
	}

	policyQ := `
		SELECT c.require_mandatory_lessons, c.require_assessments, c.min_assessment_score::float8, c.require_attendance,
		       (c.status = 'published' AND ` + web.AudienceAccessSQL("c", "u") + `),
		       EXISTS (SELECT 1 FROM certificates cert WHERE cert.enrollment_id = $2)
		FROM courses c
		JOIN enrollments e ON e.id = $2 AND e.course_id = c.id
		JOIN users u ON u.id = e.user_id
		WHERE c.id = $1
	`
	if err := q.QueryRow(ctx, policyQ, courseID, enrollmentID).Scan(
		&snap.RequireMandatoryLessons,
		&snap.RequireAssessments,
		&snap.MinAssessmentScore,
		&snap.RequireAttendance,
		&snap.Completable,
		&snap.HasCertificate,
	); err != nil {
		return enrollment.CourseProgressSnapshot{}, fmt.Errorf("query course completion policy: %w", err)
	}

	const lessonQ = `
		SELECT COUNT(l.id)::int AS total_mandatory,
		       COUNT(lp.id) FILTER (WHERE lp.status = 'completed')::int AS completed_mandatory
		FROM course_modules cm
		JOIN lessons l ON l.module_id = cm.id
		LEFT JOIN lesson_progress lp ON lp.lesson_id = l.id AND lp.enrollment_id = $1
		WHERE cm.course_id = $2
		  AND cm.is_published = TRUE
		  AND l.is_published = TRUE
		  AND l.is_mandatory = TRUE
	`
	if err := q.QueryRow(ctx, lessonQ, enrollmentID, courseID).Scan(&snap.TotalMandatoryLessons, &snap.CompletedMandatoryLessons); err != nil {
		return enrollment.CourseProgressSnapshot{}, fmt.Errorf("query mandatory lesson progress: %w", err)
	}

	const assessQ = `
		WITH req_assess AS (
			SELECT a.id,
			       MAX(aa.percentage)::float8 AS best_pct,
			       BOOL_OR(COALESCE(aa.passed, FALSE)) AS has_passed
			FROM assessments a
			LEFT JOIN assessment_attempts aa ON aa.assessment_id = a.id AND aa.enrollment_id = $1 AND aa.status = 'submitted'
			WHERE a.course_id = $2 AND a.is_published = TRUE AND a.is_required = TRUE
			GROUP BY a.id
		)
		SELECT COUNT(*)::int,
		       COUNT(*) FILTER (WHERE has_passed)::int,
		       AVG(best_pct)::float8
		FROM req_assess
	`
	if err := q.QueryRow(ctx, assessQ, enrollmentID, courseID).Scan(&snap.TotalRequiredAssessments, &snap.PassedRequiredAssessments, &snap.AvgBestScore); err != nil {
		return enrollment.CourseProgressSnapshot{}, fmt.Errorf("query required assessment progress: %w", err)
	}

	if snap.RequireAttendance {
		const attQ = `
			SELECT EXISTS (
				SELECT 1
				FROM schedule_attendances sa
				JOIN training_schedules ts ON ts.id = sa.schedule_id
				JOIN enrollments e ON e.id = sa.enrollment_id
				WHERE sa.enrollment_id = $1
				  AND sa.status = 'present'
				  AND ts.status <> 'cancelled'
				  AND e.enrolled_at <= ts.ends_at
				  AND ($2::bigint IS NULL OR sa.schedule_id = $2)
			)
		`
		if err := q.QueryRow(ctx, attQ, enrollmentID, scheduleID).Scan(&snap.AttendancePresent); err != nil {
			return enrollment.CourseProgressSnapshot{}, fmt.Errorf("query attendance progress: %w", err)
		}
	}

	applyPolicyOutcome(&snap)

	return snap, nil
}

// applyPolicyOutcome evaluates the completion policy for snap in place.
// Note the single-snapshot loader only queries attendance when the course
// requires it, while the batch loader always does; AttendancePresent can
// therefore differ between the two paths for courses without an attendance
// requirement. That difference is intentional and displayed as-is.
func applyPolicyOutcome(snap *enrollment.CourseProgressSnapshot) {
	outcome := EvaluatePolicy(PolicyInput{
		CompletedMandatoryLessons: snap.CompletedMandatoryLessons,
		TotalMandatoryLessons:     snap.TotalMandatoryLessons,
		PassedRequiredAssessments: snap.PassedRequiredAssessments,
		TotalRequiredAssessments:  snap.TotalRequiredAssessments,
		AvgBestScore:              snap.AvgBestScore,
		RequireMandatoryLessons:   snap.RequireMandatoryLessons,
		RequireAssessments:        snap.RequireAssessments,
		MinAssessmentScore:        snap.MinAssessmentScore,
		RequireAttendance:         snap.RequireAttendance,
		AttendancePresent:         snap.AttendancePresent,
	})
	snap.LessonPercent = outcome.LessonPercent
	snap.Eligible = outcome.Eligible
	snap.LessonsMet = outcome.LessonsMet
	snap.AssessmentsMet = outcome.AssessmentsMet
	snap.AttendanceMet = outcome.AttendanceMet
}
