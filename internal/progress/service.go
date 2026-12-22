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

// AfterCompletionCommit renders the certificate PDF immediately for a single
// enrollment completion (learner request UX). Bulk completions (>1 ID from
// course recompute) are left pending for the background PDF worker so HTTP
// requests never block rendering many certificates sequentially.
func (s *Service) AfterCompletionCommit(ctx context.Context, enrollmentIDs ...int64) {
	if s.certIssuer == nil || len(enrollmentIDs) == 0 {
		return
	}
	if len(enrollmentIDs) > 1 {
		return
	}
	if id := enrollmentIDs[0]; id > 0 {
		s.certIssuer.ProcessPDFForEnrollment(ctx, id)
	}
}

// recomputeBatchSize bounds how many enrollments one recompute pass loads
// at a time (keyset pagination on id), so a course with tens of thousands
// of enrollments never materializes them all or holds unbounded state in
// the caller's transaction. Snapshots for a batch load in ONE query; only
// enrollments that can actually change state (newly completable, missing
// certificate, or drifted) go through the locked per-enrollment evaluation.
const recomputeBatchSize = 200

// RecomputeCourse re-evaluates completion for every active/completed enrollment
// of a course using separate short transactions per keyset batch
// (recomputeBatchSize), avoiding one giant transaction that holds locks or
// hits the 30s request timeout on large courses. Safe to re-run/resume.
func (s *Service) RecomputeCourse(ctx context.Context, courseID int64, ip string) (newlyCompleted []int64, drifted int, err error) {
	var lastID int64
	for {
		var (
			batchNew     []int64
			batchDrifted int
			batchCount   int
			nextLastID   int64
		)
		err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
			var berr error
			batchNew, batchDrifted, batchCount, nextLastID, berr = s.recomputeBatchTx(ctx, tx, courseID, lastID, ip)
			return berr
		})
		if err != nil {
			return newlyCompleted, drifted, err
		}
		newlyCompleted = append(newlyCompleted, batchNew...)
		drifted += batchDrifted
		if batchCount < recomputeBatchSize {
			return newlyCompleted, drifted, nil
		}
		lastID = nextLastID
	}
}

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
		batchNew, batchDrifted, batchCount, nextLastID, err := s.recomputeBatchTx(ctx, tx, courseID, lastID, ip)
		if err != nil {
			return nil, 0, err
		}
		newlyCompleted = append(newlyCompleted, batchNew...)
		drifted += batchDrifted
		if batchCount < recomputeBatchSize {
			return newlyCompleted, drifted, nil
		}
		lastID = nextLastID
	}
}

func (s *Service) recomputeBatchTx(ctx context.Context, tx pgx.Tx, courseID, lastID int64, ip string) (newlyCompleted []int64, drifted int, count int, nextLastID int64, err error) {
	rows, err := tx.Query(ctx, `
		SELECT id, status FROM enrollments
		WHERE course_id = $1 AND status IN ('active', 'completed') AND id > $2
		ORDER BY id ASC
		LIMIT $3
	`, courseID, lastID, recomputeBatchSize)
	if err != nil {
		return nil, 0, 0, lastID, fmt.Errorf("list enrollments for completion recompute: %w", err)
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
			return nil, 0, 0, lastID, fmt.Errorf("scan enrollment for recompute: %w", err)
		}
		targets = append(targets, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, 0, lastID, err
	}
	if len(targets) == 0 {
		return nil, 0, 0, lastID, nil
	}
	nextLastID = targets[len(targets)-1].id

	ids := make([]int64, len(targets))
	for i, t := range targets {
		ids[i] = t.id
	}
	snaps, err := loadSnapshotsTx(ctx, tx, ids)
	if err != nil {
		return nil, 0, 0, lastID, err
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
			return nil, 0, 0, lastID, err
		}
		if justCompleted {
			newlyCompleted = append(newlyCompleted, t.id)
		}
	}
	return newlyCompleted, drifted, len(targets), nextLastID, nil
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
