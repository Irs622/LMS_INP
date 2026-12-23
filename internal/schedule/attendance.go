package schedule

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/validate"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
)

// AttendancePageSize is the number of participants per attendance page.
const AttendancePageSize = 200

// ListAttendanceForSchedule returns one page of eligible enrollees for the
// schedule's course along with any marked attendance, plus the total number of
// eligible enrollees.
func (s *Service) ListAttendanceForSchedule(ctx context.Context, scheduleID int64, page int) (Schedule, []AttendanceRow, int, error) {
	sc, err := s.GetByID(ctx, scheduleID)
	if err != nil {
		return Schedule{}, nil, 0, err
	}

	const countQ = `
		SELECT COUNT(*)::int
		FROM enrollments e
		JOIN training_schedules ts ON ts.id = $2
		WHERE e.course_id = $1
		  AND e.status IN ('active', 'completed')
		  AND (e.schedule_id IS NULL OR e.schedule_id = $2)
		  AND e.enrolled_at <= ts.ends_at
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, sc.CourseID, scheduleID).Scan(&total); err != nil {
		return sc, nil, 0, fmt.Errorf("count attendance rows: %w", err)
	}

	const q = `
		SELECT e.id, u.id, u.full_name, u.email,
		       COALESCE(sa.status, ''), COALESCE(sa.notes, ''), sa.marked_at
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		LEFT JOIN schedule_attendances sa ON sa.enrollment_id = e.id AND sa.schedule_id = $2
		JOIN training_schedules ts ON ts.id = $2
		WHERE e.course_id = $1
		  AND e.status IN ('active', 'completed')
		  AND (e.schedule_id IS NULL OR e.schedule_id = $2)
		  AND e.enrolled_at <= ts.ends_at
		ORDER BY u.full_name ASC, e.id ASC
		LIMIT $3 OFFSET $4
	`
	rows, err := s.pool.Query(ctx, q, sc.CourseID, scheduleID, AttendancePageSize, (web.ClampPage(page)-1)*AttendancePageSize)
	if err != nil {
		return sc, nil, 0, fmt.Errorf("list attendance rows: %w", err)
	}
	defer rows.Close()

	var list []AttendanceRow
	for rows.Next() {
		var r AttendanceRow
		if err := rows.Scan(&r.EnrollmentID, &r.UserID, &r.FullName, &r.Email, &r.Status, &r.Notes, &r.MarkedAt); err != nil {
			return sc, nil, 0, fmt.Errorf("scan attendance row: %w", err)
		}
		list = append(list, r)
	}
	return sc, list, total, rows.Err()
}

// MarkAttendance upserts manual attendance for an enrollment in scheduleID.
func (s *Service) MarkAttendance(ctx context.Context, actorID, scheduleID, enrollmentID int64, status, notes, ip string) error {
	if status != "present" && status != "absent" && status != "excused" {
		return fmt.Errorf("%w: status kehadiran harus present, absent, atau excused", ErrValidation)
	}
	cleanNotes := strings.TrimSpace(notes)
	if err := validate.MaxLen("catatan kehadiran", cleanNotes, 1000); err != nil {
		return fmt.Errorf("%w: %s", ErrValidation, err.Error())
	}

	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			scheduleCourseID int64
			scheduleStatus   string
			scheduleStartsAt time.Time
			scheduleEndsAt   time.Time
		)
		// Lock the schedule row so a concurrent status change (e.g. cancel)
		// cannot slip between this validation and the attendance upsert.
		if err := tx.QueryRow(ctx, `SELECT course_id, status, starts_at, ends_at FROM training_schedules WHERE id = $1 FOR UPDATE`, scheduleID).Scan(&scheduleCourseID, &scheduleStatus, &scheduleStartsAt, &scheduleEndsAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup schedule course: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, scheduleCourseID); err != nil {
			return err
		}
		if scheduleStatus == "cancelled" {
			return ErrCancelled
		}
		// Attendance can be recorded while a schedule is scheduled/ongoing
		// once it has started, and corrected after it is completed; it can
		// never be recorded for a schedule that has not started yet.
		if scheduleStartsAt.After(time.Now()) {
			return fmt.Errorf("%w: absensi belum dapat dicatat untuk jadwal yang belum dimulai", ErrValidation)
		}

		var enrollCourseID int64
		var enrollStatus string
		var enrollScheduleID *int64
		var enrolledAt time.Time
		if err := tx.QueryRow(ctx, `SELECT course_id, status, schedule_id, enrolled_at FROM enrollments WHERE id = $1 FOR UPDATE`, enrollmentID).Scan(&enrollCourseID, &enrollStatus, &enrollScheduleID, &enrolledAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: enrollment peserta tidak ditemukan", ErrValidation)
			}
			return fmt.Errorf("lookup enrollment for attendance: %w", err)
		}
		if enrollCourseID != scheduleCourseID || (enrollStatus != "active" && enrollStatus != "completed") {
			return fmt.Errorf("%w: peserta tidak terdaftar aktif pada kursus jadwal ini", ErrValidation)
		}
		// An enrollment bound to a specific schedule may only be marked on
		// that schedule. A course-level enrollment (schedule_id NULL) may be
		// marked on any schedule of the course, matching ListAttendanceForSchedule.
		if enrolledAt.After(scheduleEndsAt) {
			return fmt.Errorf("%w: peserta terdaftar setelah sesi berakhir sehingga kehadiran tidak dapat dicatat mundur", ErrValidation)
		}
		if enrollScheduleID != nil && *enrollScheduleID != scheduleID {
			return fmt.Errorf("%w: peserta terdaftar pada jadwal lain untuk kursus ini", ErrValidation)
		}

		const upsertQ = `
			INSERT INTO schedule_attendances (schedule_id, enrollment_id, course_id, status, notes, marked_by, marked_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, NOW(), NOW())
			ON CONFLICT (schedule_id, enrollment_id) DO UPDATE
			  SET status = EXCLUDED.status,
			      notes = EXCLUDED.notes,
			      marked_by = EXCLUDED.marked_by,
			      marked_at = NOW(),
			      updated_at = NOW()
		`
		if _, err := tx.Exec(ctx, upsertQ, scheduleID, enrollmentID, scheduleCourseID, status, cleanNotes, actorID); err != nil {
			return fmt.Errorf("upsert schedule attendance: %w", err)
		}

		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "schedule.attendance_marked",
			EntityType:  "schedule_attendance",
			EntityID:    &enrollmentID,
			Metadata:    map[string]any{"schedule_id": scheduleID, "status": status},
			IPAddress:   ip,
		}); err != nil {
			return err
		}

		// Re-evaluate completion on every marking, including corrections
		// away from "present" after the schedule completed. Evaluation only
		// ever completes an eligible active enrollment; it never downgrades
		// a completed enrollment or revokes an issued certificate, so a
		// correction cannot silently undo a completion already granted.
		if s.completionEval != nil {
			if err := s.completionEval.EvaluateCompletionTx(ctx, tx, enrollmentID, ip); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if s.completionEval != nil {
		s.completionEval.AfterCompletionCommit(ctx, enrollmentID)
	}
	return nil
}

// affectedEnrollmentIDs lists enrollments whose completion state a
// schedule change can move: bound to this schedule, or with attendance
// recorded on it.
func affectedEnrollmentIDs(ctx context.Context, tx pgx.Tx, scheduleID int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `
		SELECT id FROM enrollments WHERE schedule_id = $1 AND status IN ('active', 'completed')
		UNION
		SELECT enrollment_id FROM schedule_attendances WHERE schedule_id = $1
		ORDER BY 1 ASC
	`, scheduleID)
	if err != nil {
		return nil, fmt.Errorf("list schedule-affected enrollments: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan schedule-affected enrollment: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// applyScheduleChangeEffectsTx runs after a schedule status/time change
// inside the same transaction: cancelling unbinds still-active enrollments
// (a bound enrollment on a dead schedule could never attend another
// session or be reactivated), and every affected enrollment is
// re-evaluated — attendance on a cancelled schedule no longer counts
// (progress snapshot joins schedule status), so eligible actives complete
// via other evidence and drifted completions are audit-flagged, never
// silently downgraded. Returns newly completed enrollment IDs.
func (s *Service) applyScheduleChangeEffectsTx(ctx context.Context, tx pgx.Tx, scheduleID int64, cancelled bool, ip string) ([]int64, error) {
	affected, err := affectedEnrollmentIDs(ctx, tx, scheduleID)
	if err != nil {
		return nil, err
	}
	if cancelled {
		if _, err := tx.Exec(ctx, `
			UPDATE enrollments SET schedule_id = NULL, updated_at = NOW()
			WHERE schedule_id = $1 AND status = 'active'
		`, scheduleID); err != nil {
			return nil, fmt.Errorf("unbind enrollments from cancelled schedule: %w", err)
		}
	}
	if s.completionEval == nil || len(affected) == 0 {
		return nil, nil
	}
	return s.completionEval.RecomputeEnrollmentsTx(ctx, tx, affected, ip)
}

func (s *Service) afterScheduleChange(ctx context.Context, newlyCompleted []int64) {
	if s.completionEval != nil && len(newlyCompleted) > 0 {
		s.completionEval.AfterCompletionCommit(ctx, newlyCompleted...)
	}
}

// validScheduleTransition: completed/cancelled are terminal (same-status
