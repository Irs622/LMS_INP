package progress

import (
	"context"
	"errors"
	"fmt"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/enrollment"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrAccessDenied = errors.New("Anda belum terdaftar aktif pada kursus ini")
	ErrNotFound     = errors.New("pelajaran atau data progres tidak ditemukan")
)

// CertificateIssuer allows Phase 6 certificate issuance to hook into course completion without creating an import cycle.
type CertificateIssuer interface {
	IssueOnCompletionTx(ctx context.Context, tx pgx.Tx, enrollmentID int64) (int64, bool, error)
	// ProcessPDFForEnrollment renders only that enrollment's certificate
	// PDF; the global backlog belongs to the background worker, never to a
	// learner request.
	ProcessPDFForEnrollment(ctx context.Context, enrollmentID int64) int
}

// PolicyInput holds the evaluated metrics and course policy flags for completion checking.
type PolicyInput struct {
	CompletedMandatoryLessons int
	TotalMandatoryLessons     int
	PassedRequiredAssessments int
	TotalRequiredAssessments  int
	AvgBestScore              *float64
	RequireMandatoryLessons   bool
	RequireAssessments        bool
	MinAssessmentScore        *float64
	RequireAttendance         bool
	AttendancePresent         bool
}

// PolicyOutcome holds per-rule evaluations and overall eligibility for course completion.
type PolicyOutcome struct {
	LessonPercent  int
	LessonsMet     bool
	AssessmentsMet bool
	AttendanceMet  bool
	Eligible       bool
}

// EvaluatePolicy evaluates course completion rules purely from aggregated policy inputs.
func EvaluatePolicy(in PolicyInput) PolicyOutcome {
	percent := 0
	if in.TotalMandatoryLessons > 0 {
		percent = (in.CompletedMandatoryLessons * 100) / in.TotalMandatoryLessons
		if percent > 100 {
			percent = 100
		}
	} else if in.CompletedMandatoryLessons > 0 {
		percent = 100
	}

	// A required rule with nothing configured yet is unmet, not vacuously
	// satisfied: this mirrors required assessments with a zero total below.
	// Only an explicitly disabled requirement counts as met with no items.
	lessonsMet := !in.RequireMandatoryLessons ||
		(in.TotalMandatoryLessons > 0 && in.CompletedMandatoryLessons >= in.TotalMandatoryLessons)

	assessmentsMet := true
	if in.RequireAssessments {
		if in.TotalRequiredAssessments == 0 || in.PassedRequiredAssessments < in.TotalRequiredAssessments {
			assessmentsMet = false
		}
		if assessmentsMet && in.MinAssessmentScore != nil {
			if in.AvgBestScore == nil || (*in.AvgBestScore+1e-9) < *in.MinAssessmentScore {
				assessmentsMet = false
			}
		}
	}

	attendanceMet := !in.RequireAttendance || in.AttendancePresent

	// A policy with every requirement disabled is not vacuously satisfied:
	// completion (and any certificate) needs at least one real requirement.
	// Course validation rejects saving such a policy; this guards legacy rows.
	anyRequirement := in.RequireMandatoryLessons || in.RequireAssessments || in.RequireAttendance

	return PolicyOutcome{
		LessonPercent:  percent,
		LessonsMet:     lessonsMet,
		AssessmentsMet: assessmentsMet,
		AttendanceMet:  attendanceMet,
		Eligible:       anyRequirement && lessonsMet && assessmentsMet && attendanceMet,
	}
}

// LearnerProgressItem summarizes a learner's progress across an enrolled course for /my-progress.
type LearnerProgressItem struct {
	EnrollmentID int64
	CourseID     int64
	CourseCode   string
	CourseSlug   string
	CourseTitle  string
	Status       string
	EnrolledAt   time.Time
	CompletedAt  *time.Time
	Snapshot     enrollment.CourseProgressSnapshot
}

// Service tracks lesson progress and evaluates course completion policies.
type Service struct {
	pool       *pgxpool.Pool
	certIssuer CertificateIssuer
}

// NewService constructs a progress Service. certIssuer is invoked inside
// completion transactions; pass literal nil only where certificate issuance
// is intentionally absent (some tests) — a typed nil would slip past the
// nil guards and panic.
func NewService(pool *pgxpool.Pool, certIssuer CertificateIssuer) *Service {
	return &Service{pool: pool, certIssuer: certIssuer}
}

// RecordLessonVisit records an in_progress marker when an active learner views a published lesson, without downgrading completed lessons.
// The eligibility check and the upsert are a single statement: a separate
// check-then-upsert raced with enrollment drop / course archive between
// the two queries and recorded visits for enrollments no longer eligible.
func (s *Service) RecordLessonVisit(ctx context.Context, enrollmentID, courseID, lessonID int64) error {
	upsertQ := `
		INSERT INTO lesson_progress (enrollment_id, lesson_id, course_id, status, completed_at, updated_at)
		SELECT $1, $2, $3, 'in_progress', NULL, NOW()
		WHERE EXISTS (
			SELECT 1
			FROM lessons l
			JOIN course_modules cm ON cm.id = l.module_id
			JOIN courses c ON c.id = cm.course_id
			JOIN enrollments e ON e.id = $1 AND e.course_id = cm.course_id
			JOIN users u ON u.id = e.user_id
			WHERE cm.course_id = $3
			  AND l.id = $2
			  AND e.status IN ('active', 'completed')
			  AND c.status = 'published'
			  AND cm.is_published = TRUE
			  AND l.is_published = TRUE
			  AND ` + web.AudienceAccessSQL("c", "u") + `
		)
		ON CONFLICT (enrollment_id, lesson_id) DO UPDATE
		  SET status = CASE WHEN lesson_progress.status = 'completed' THEN 'completed' ELSE 'in_progress' END,
		      updated_at = NOW()
	`
	tag, err := s.pool.Exec(ctx, upsertQ, enrollmentID, lessonID, courseID)
	if err != nil {
		return fmt.Errorf("upsert lesson visit: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkLessonCompleted marks lessonID as completed for the user's enrollment and evaluates course completion atomically.
func (s *Service) MarkLessonCompleted(ctx context.Context, userID, courseID, lessonID int64, ip string) (enrollment.CourseProgressSnapshot, bool, error) {
	var (
		snap          enrollment.CourseProgressSnapshot
		justCompleted bool
		enrollmentID  int64
	)

	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var enrollStatus string
		const lockEnrollQ = `
			SELECT id, status
			FROM enrollments
			WHERE user_id = $1 AND course_id = $2
			FOR UPDATE
		`
		if err := tx.QueryRow(ctx, lockEnrollQ, userID, courseID).Scan(&enrollmentID, &enrollStatus); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrAccessDenied
			}
			return fmt.Errorf("lock enrollment for lesson completion: %w", err)
		}
		if enrollStatus != "active" && enrollStatus != "completed" {
			return ErrAccessDenied
		}

		var lessonExists bool
		lessonCheckQ := `
			SELECT EXISTS (
				SELECT 1
				FROM lessons l
				JOIN course_modules cm ON cm.id = l.module_id
				JOIN courses c ON c.id = cm.course_id
				JOIN users u ON u.id = $3
				WHERE l.id = $1
				  AND cm.course_id = $2
				  AND c.status = 'published'
				  AND cm.is_published = TRUE
				  AND l.is_published = TRUE
				  AND ` + web.AudienceAccessSQL("c", "u") + `
			)
		`
		if err := tx.QueryRow(ctx, lessonCheckQ, lessonID, courseID, userID).Scan(&lessonExists); err != nil {
			return fmt.Errorf("check lesson for completion: %w", err)
		}
		if !lessonExists {
			return ErrNotFound
		}

		const upsertQ = `
			INSERT INTO lesson_progress (enrollment_id, lesson_id, course_id, status, completed_at, updated_at)
			VALUES ($1, $2, $3, 'completed', NOW(), NOW())
			ON CONFLICT (enrollment_id, lesson_id) DO UPDATE
			  SET status = 'completed',
			      completed_at = COALESCE(lesson_progress.completed_at, NOW()),
			      updated_at = NOW()
		`
		if _, err := tx.Exec(ctx, upsertQ, enrollmentID, lessonID, courseID); err != nil {
			return fmt.Errorf("mark lesson completed: %w", err)
		}

		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "lesson_progress.completed",
			EntityType:  "lesson",
			EntityID:    &lessonID,
			Metadata:    map[string]any{"enrollment_id": enrollmentID, "course_id": courseID},
			IPAddress:   ip,
		}); err != nil {
			return err
		}

		var evalErr error
		snap, justCompleted, evalErr = s.evaluateCompletionTx(ctx, tx, enrollmentID, ip)
		return evalErr
	})
	if err != nil {
		return enrollment.CourseProgressSnapshot{}, false, err
	}
	if justCompleted {
		s.AfterCompletionCommit(ctx, enrollmentID)
	}
	return snap, justCompleted, nil
}

// AfterCompletionCommit renders certificate PDFs for exactly the given
// enrollments (the ones this request completed). With no IDs it does
// nothing: the global pending backlog is the background worker's job, so a
// learner request never renders other learners' certificates.
func (s *Service) AfterCompletionCommit(ctx context.Context, enrollmentIDs ...int64) {
	if s.certIssuer == nil {
		return
	}
	for _, id := range enrollmentIDs {
		if id > 0 {
			s.certIssuer.ProcessPDFForEnrollment(ctx, id)
		}
	}
}

// recomputeBatchSize bounds how many enrollments one recompute pass loads
// at a time (keyset pagination on id), so a course with tens of thousands
// of enrollments never materializes them all or holds unbounded state in
// the caller's transaction. Snapshots for a batch load in ONE query; only
// enrollments that can actually change state (newly completable, missing
// certificate, or drifted) go through the locked per-enrollment evaluation.
const recomputeBatchSize = 200

// RecomputeCourseTx re-evaluates completion for every active/completed
// enrollment of a course after its policy or content changed, inside the
// caller's transaction. It only ever completes newly eligible enrollments
// (issuing certificates); a completed enrollment that no longer meets the
// policy is flagged in the audit log for admin review, never silently
// downgraded and its certificate is never revoked here. Returns the
// enrollment IDs that newly completed (for scoped PDF rendering after
// commit) and how many completed enrollments drifted out of eligibility.
func (s *Service) RecomputeCourseTx(ctx context.Context, tx pgx.Tx, courseID int64, ip string) (newlyCompleted []int64, drifted int, err error) {
	var lastID int64
	for {
		rows, err := tx.Query(ctx, `
			SELECT id, status FROM enrollments
			WHERE course_id = $1 AND status IN ('active', 'completed') AND id > $2
			ORDER BY id ASC
			LIMIT $3
		`, courseID, lastID, recomputeBatchSize)
		if err != nil {
			return nil, 0, fmt.Errorf("list enrollments for completion recompute: %w", err)
		}
		type target struct {
			id     int64
			status string
		}
		var targets []target
		for rows.Next() {
			var t target
			if err := rows.Scan(&t.id, &t.status); err != nil {
				rows.Close()
				return nil, 0, fmt.Errorf("scan enrollment for recompute: %w", err)
			}
			targets = append(targets, t)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, 0, err
		}
		if len(targets) == 0 {
			return newlyCompleted, drifted, nil
		}
		lastID = targets[len(targets)-1].id

		ids := make([]int64, len(targets))
		for i, t := range targets {
			ids[i] = t.id
		}
		snaps, err := loadSnapshotsTx(ctx, tx, ids)
		if err != nil {
			return nil, 0, err
		}
		for _, t := range targets {
			snap, ok := snaps[t.id]
			if !ok {
				continue
			}
			actionable := (snap.Eligible && snap.Completable &&
				(t.status == "active" || !snap.HasCertificate)) ||
				(t.status == "completed" && !snap.Eligible)
			if t.status == "completed" && !snap.Eligible {
				drifted++
			}
			if !actionable {
				continue
			}
			// Re-evaluated under the enrollment row lock; the batch
			// snapshot only decides where work is needed.
			_, justCompleted, err := s.evaluateCompletionTx(ctx, tx, t.id, ip)
			if err != nil {
				return nil, 0, err
			}
			if justCompleted {
				newlyCompleted = append(newlyCompleted, t.id)
			}
		}
		if len(targets) < recomputeBatchSize {
			return newlyCompleted, drifted, nil
		}
	}
}

// RecomputeEnrollmentsTx re-evaluates specific enrollments (schedule
// cancel/reschedule, enrollment reactivation) inside the caller's
// transaction and returns those that newly completed.
func (s *Service) RecomputeEnrollmentsTx(ctx context.Context, tx pgx.Tx, enrollmentIDs []int64, ip string) ([]int64, error) {
	var newlyCompleted []int64
	seen := make(map[int64]bool, len(enrollmentIDs))
	for _, id := range enrollmentIDs {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		_, justCompleted, err := s.evaluateCompletionTx(ctx, tx, id, ip)
		if err != nil {
			return nil, err
		}
		if justCompleted {
			newlyCompleted = append(newlyCompleted, id)
		}
	}
	return newlyCompleted, nil
}

// EvaluateCompletionTx evaluates completion policies for enrollmentID inside an existing transaction.
func (s *Service) EvaluateCompletionTx(ctx context.Context, tx pgx.Tx, enrollmentID int64, ip string) error {
	_, _, err := s.evaluateCompletionTx(ctx, tx, enrollmentID, ip)
	return err
}

func (s *Service) evaluateCompletionTx(ctx context.Context, tx pgx.Tx, enrollmentID int64, ip string) (enrollment.CourseProgressSnapshot, bool, error) {
	var (
		userID     int64
		courseID   int64
		scheduleID *int64
		status     string
	)
	const lockQ = `
		SELECT user_id, course_id, schedule_id, status
		FROM enrollments
		WHERE id = $1
		FOR UPDATE
	`
	if err := tx.QueryRow(ctx, lockQ, enrollmentID).Scan(&userID, &courseID, &scheduleID, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return enrollment.CourseProgressSnapshot{}, false, ErrNotFound
		}
		return enrollment.CourseProgressSnapshot{}, false, fmt.Errorf("lock enrollment for evaluation: %w", err)
	}
	if status == "dropped" {
		return enrollment.CourseProgressSnapshot{EnrollmentID: enrollmentID}, false, nil
	}

	snap, err := loadSnapshotTx(ctx, tx, enrollmentID, courseID, scheduleID, status)
	if err != nil {
		return enrollment.CourseProgressSnapshot{}, false, err
	}

	justCompleted := false
	// Completion and certificate issuance require a published course the
	// learner still passes the audience for. Archiving a course (or
	// tightening its audience) triggers a recompute, and that recompute
	// must never be the thing that publishes certificates.
	eligible := snap.Eligible && snap.Completable
	if status == "completed" && !snap.Eligible {
		if err := s.auditDriftOnceTx(ctx, tx, enrollmentID, courseID, snap, ip); err != nil {
			return enrollment.CourseProgressSnapshot{}, false, err
		}
	}
	if eligible {
		if status == "active" {
			if _, err := tx.Exec(ctx, `
				UPDATE enrollments
				SET status = 'completed',
				    completed_at = COALESCE(completed_at, NOW()),
				    updated_at = NOW()
				WHERE id = $1
			`, enrollmentID); err != nil {
				return enrollment.CourseProgressSnapshot{}, false, fmt.Errorf("mark enrollment completed: %w", err)
			}
			if err := audit.Write(ctx, tx, audit.Entry{
				ActorUserID: &userID,
				Action:      "enrollment.completed",
				EntityType:  "enrollment",
				EntityID:    &enrollmentID,
				Metadata:    map[string]any{"course_id": courseID},
				IPAddress:   ip,
			}); err != nil {
				return enrollment.CourseProgressSnapshot{}, false, err
			}
			snap.IsCompleted = true
			justCompleted = true
		}

		if s.certIssuer != nil {
			if _, _, err := s.certIssuer.IssueOnCompletionTx(ctx, tx, enrollmentID); err != nil {
				return enrollment.CourseProgressSnapshot{}, false, fmt.Errorf("issue completion certificate: %w", err)
			}
		}
	}

	return snap, justCompleted, nil
}

// auditDriftOnceTx records enrollment.completion_policy_drift at most once
// per distinct policy state (fingerprint of the snapshot counts/flags), so
// repeated recomputes of a drifted course do not spam the audit log with
// identical rows. A changed state (different counts/flags) audits again.
func (s *Service) auditDriftOnceTx(ctx context.Context, tx pgx.Tx, enrollmentID, courseID int64, snap enrollment.CourseProgressSnapshot, ip string) error {
	minScore := ""
	if snap.MinAssessmentScore != nil {
		minScore = fmt.Sprintf("%.4f", *snap.MinAssessmentScore)
	}
	fingerprint := fmt.Sprintf("lessons=%d/%d req=%v assessments=%d/%d req=%v min=%s attendance=%v req=%v",
		snap.CompletedMandatoryLessons, snap.TotalMandatoryLessons, snap.RequireMandatoryLessons,
		snap.PassedRequiredAssessments, snap.TotalRequiredAssessments, snap.RequireAssessments,
		minScore, snap.AttendancePresent, snap.RequireAttendance)
	var exists bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM audit_logs
			WHERE action = 'enrollment.completion_policy_drift'
			  AND entity_type = 'enrollment' AND entity_id = $1
			  AND metadata->>'fingerprint' = $2
		)
	`, enrollmentID, fingerprint).Scan(&exists); err != nil {
		return fmt.Errorf("check drift audit dedupe: %w", err)
	}
	if exists {
		return nil
	}
	return audit.Write(ctx, tx, audit.Entry{
		Action:     "enrollment.completion_policy_drift",
		EntityType: "enrollment",
		EntityID:   &enrollmentID,
		Metadata:   map[string]any{"course_id": courseID, "fingerprint": fingerprint},
		IPAddress:  ip,
	})
}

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
	q := `
		SELECT e.id, c.id, c.code, c.slug, c.title, e.status, e.enrolled_at, e.completed_at
		FROM enrollments e
		JOIN courses c ON c.id = e.course_id
		JOIN users u ON u.id = e.user_id
		WHERE e.user_id = $1 AND e.status IN ('active', 'completed') AND c.status = 'published'
		  AND ` + web.AudienceAccessSQL("c", "u") + `
		ORDER BY e.enrolled_at DESC, e.id DESC
	`
	rows, err := s.pool.Query(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("list learner progress: %w", err)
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
			return nil, fmt.Errorf("scan learner progress: %w", err)
		}
		items = append(items, it)
		ids = append(ids, it.EnrollmentID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(ids) > 0 {
		snaps, err := s.GetCourseProgressSnapshots(ctx, ids)
		if err != nil {
			return nil, err
		}
		for i := range items {
			items[i].Snapshot = snaps[items[i].EnrollmentID]
		}
	}
	return items, nil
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
