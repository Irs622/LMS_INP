package schedule

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/config"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/validate"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound        = errors.New("jadwal pelatihan tidak ditemukan")
	ErrValidation      = errors.New("data jadwal pelatihan tidak valid")
	ErrForbiddenManage = errors.New("Anda tidak ditugaskan pada kursus ini")
	ErrCancelled       = errors.New("absensi tidak dapat dicatat pada jadwal yang sudah dibatalkan")
)

// Schedule represents a training_schedules row joined with course & instructor display info.
type Schedule struct {
	ID             int64
	CourseID       int64
	CourseTitle    string
	CourseCode     string
	InstructorID   *int64
	InstructorName string
	Title          string
	DeliveryMode   string
	LocationOrLink string
	StartsAt       time.Time
	EndsAt         time.Time
	Capacity       *int
	Status         string
	EnrolledCount  int
	// LocationVisible is set by ListForViewer: LocationOrLink is blanked
	// unless the viewer is entitled to see it for this schedule.
	LocationVisible bool
}

// SaveInput holds validated form fields for creating or updating a training schedule.
type SaveInput struct {
	CourseID       int64
	InstructorID   *int64
	Title          string
	DeliveryMode   string
	LocationOrLink string
	StartsAtStr    string
	EndsAtStr      string
	CapacityStr    string
	Status         string
}

// AttendanceRow shows an eligible enrollment alongside its attendance status for a schedule.
type AttendanceRow struct {
	EnrollmentID int64
	UserID       int64
	FullName     string
	Email        string
	Status       string
	Notes        string
	MarkedAt     *time.Time
}

// CompletionEvaluator re-evaluates course completion policies inside an open transaction.
type CompletionEvaluator interface {
	EvaluateCompletionTx(ctx context.Context, tx pgx.Tx, enrollmentID int64, ip string) error
	RecomputeEnrollmentsTx(ctx context.Context, tx pgx.Tx, enrollmentIDs []int64, ip string) ([]int64, error)
	AfterCompletionCommit(ctx context.Context, enrollmentIDs ...int64)
}

// Service manages training schedules and manual attendance records.
type Service struct {
	pool           *pgxpool.Pool
	loc            *time.Location
	completionEval CompletionEvaluator
}

// NewService constructs a schedule Service. loc is the application timezone
// used to parse schedule form datetimes; nil means Asia/Jakarta.
// completionEval runs when attendance is marked present; pass literal nil
// only where completion evaluation is intentionally absent (some tests).
func NewService(pool *pgxpool.Pool, loc *time.Location, completionEval CompletionEvaluator) *Service {
	if loc == nil {
		loc = config.DefaultLocation()
	}
	return &Service{pool: pool, loc: loc, completionEval: completionEval}
}

// Location returns the application timezone used by this service.
func (s *Service) Location() *time.Location {
	if s.loc == nil {
		return config.DefaultLocation()
	}
	return s.loc
}

// ListAdmin returns filtered, searched, and paginated training schedules for admin management.
func (s *Service) ListAdmin(ctx context.Context, courseID int64, statusFilter, search string, page, pageSize int) ([]Schedule, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	status := strings.TrimSpace(statusFilter)
	if status != "scheduled" && status != "ongoing" && status != "completed" && status != "cancelled" {
		status = "all"
	}
	searchLike := validate.LikePattern(search)

	const countQ = `
		SELECT COUNT(*)::int
		FROM training_schedules ts
		JOIN courses c ON c.id = ts.course_id
		LEFT JOIN users u ON u.id = ts.instructor_id
		WHERE ($1::bigint = 0 OR ts.course_id = $1)
		  AND ($2 = 'all' OR ts.status = $2)
		  AND ($3 = '' OR LOWER(ts.title) LIKE $3 OR LOWER(c.title) LIKE $3 OR LOWER(c.code) LIKE $3 OR LOWER(ts.location_or_link) LIKE $3 OR LOWER(COALESCE(u.full_name, '')) LIKE $3)
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, courseID, status, searchLike).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count admin schedules: %w", err)
	}

	const listQ = `
		SELECT ts.id, ts.course_id, c.title, c.code, ts.instructor_id, COALESCE(u.full_name, ''),
		       ts.title, ts.delivery_mode, ts.location_or_link, ts.starts_at, ts.ends_at, ts.capacity, ts.status,
		       COUNT(e.id) FILTER (WHERE e.status IN ('active', 'completed'))::int AS enrolled_count
		FROM training_schedules ts
		JOIN courses c ON c.id = ts.course_id
		LEFT JOIN users u ON u.id = ts.instructor_id
		LEFT JOIN enrollments e ON e.schedule_id = ts.id
		WHERE ($1::bigint = 0 OR ts.course_id = $1)
		  AND ($2 = 'all' OR ts.status = $2)
		  AND ($3 = '' OR LOWER(ts.title) LIKE $3 OR LOWER(c.title) LIKE $3 OR LOWER(c.code) LIKE $3 OR LOWER(ts.location_or_link) LIKE $3 OR LOWER(COALESCE(u.full_name, '')) LIKE $3)
		GROUP BY ts.id, c.title, c.code, u.full_name
		ORDER BY ts.starts_at DESC, ts.id DESC
		LIMIT $4 OFFSET $5
	`
	rows, err := s.pool.Query(ctx, listQ, courseID, status, searchLike, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("list admin schedules: %w", err)
	}
	defer rows.Close()

	items, err := scanSchedules(rows)
	return items, total, err
}

// ListAll returns training schedules optionally filtered by courseID and status.
func (s *Service) ListAll(ctx context.Context, courseID int64, statusFilter string) ([]Schedule, error) {
	status := strings.TrimSpace(statusFilter)
	if status != "scheduled" && status != "ongoing" && status != "completed" && status != "cancelled" {
		status = "all"
	}

	const q = `
		SELECT ts.id, ts.course_id, c.title, c.code, ts.instructor_id, COALESCE(u.full_name, ''),
		       ts.title, ts.delivery_mode, ts.location_or_link, ts.starts_at, ts.ends_at, ts.capacity, ts.status,
		       COUNT(e.id) FILTER (WHERE e.status IN ('active', 'completed'))::int AS enrolled_count
		FROM training_schedules ts
		JOIN courses c ON c.id = ts.course_id
		LEFT JOIN users u ON u.id = ts.instructor_id
		LEFT JOIN enrollments e ON e.schedule_id = ts.id
		WHERE ($1::bigint = 0 OR ts.course_id = $1)
		  AND ($2 = 'all' OR ts.status = $2)
		GROUP BY ts.id, c.title, c.code, u.full_name
		ORDER BY ts.starts_at DESC, ts.id DESC
	`
	rows, err := s.pool.Query(ctx, q, courseID, status)
	if err != nil {
		return nil, fmt.Errorf("list schedules: %w", err)
	}
	defer rows.Close()
	return scanSchedules(rows)
}

// ListByCourse returns schedules for a single course ordered chronologically.
func (s *Service) ListByCourse(ctx context.Context, courseID int64) ([]Schedule, error) {
	const q = `
		SELECT ts.id, ts.course_id, c.title, c.code, ts.instructor_id, COALESCE(u.full_name, ''),
		       ts.title, ts.delivery_mode, ts.location_or_link, ts.starts_at, ts.ends_at, ts.capacity, ts.status,
		       COUNT(e.id) FILTER (WHERE e.status IN ('active', 'completed'))::int AS enrolled_count
		FROM training_schedules ts
		JOIN courses c ON c.id = ts.course_id
		LEFT JOIN users u ON u.id = ts.instructor_id
		LEFT JOIN enrollments e ON e.schedule_id = ts.id
		WHERE ts.course_id = $1
		GROUP BY ts.id, c.title, c.code, u.full_name
		ORDER BY ts.starts_at ASC, ts.id ASC
	`
	rows, err := s.pool.Query(ctx, q, courseID)
	if err != nil {
		return nil, fmt.Errorf("list schedules by course: %w", err)
	}
	defer rows.Close()
	return scanSchedules(rows)
}

// ListAdminPaged is ListAdmin with an upcoming filter pushed into SQL, so
// API pagination never loads every schedule into memory.
func (s *Service) ListAdminPaged(ctx context.Context, courseID int64, statusFilter string, upcoming bool, page, pageSize int) ([]Schedule, int, error) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	status := strings.TrimSpace(statusFilter)
	if status != "scheduled" && status != "ongoing" && status != "completed" && status != "cancelled" {
		status = "all"
	}
	const countQ = `
		SELECT COUNT(*)::int FROM training_schedules ts
		WHERE ($1::bigint = 0 OR ts.course_id = $1)
		  AND ($2 = 'all' OR ts.status = $2)
		  AND (NOT $3::bool OR ts.ends_at > NOW())
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, courseID, status, upcoming).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count admin schedules paged: %w", err)
	}
	const listQ = `
		SELECT ts.id, ts.course_id, c.title, c.code, ts.instructor_id, COALESCE(u.full_name, ''),
		       ts.title, ts.delivery_mode, ts.location_or_link, ts.starts_at, ts.ends_at, ts.capacity, ts.status,
		       COUNT(e.id) FILTER (WHERE e.status IN ('active', 'completed'))::int AS enrolled_count
		FROM training_schedules ts
		JOIN courses c ON c.id = ts.course_id
		LEFT JOIN users u ON u.id = ts.instructor_id
		LEFT JOIN enrollments e ON e.schedule_id = ts.id
		WHERE ($1::bigint = 0 OR ts.course_id = $1)
		  AND ($2 = 'all' OR ts.status = $2)
		  AND (NOT $3::bool OR ts.ends_at > NOW())
		GROUP BY ts.id, c.title, c.code, u.full_name
		ORDER BY ts.starts_at DESC, ts.id DESC
		LIMIT $4 OFFSET $5
	`
	rows, err := s.pool.Query(ctx, listQ, courseID, status, upcoming, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("list admin schedules paged: %w", err)
	}
	defer rows.Close()
	items, err := scanSchedules(rows)
	for i := range items {
		items[i].LocationVisible = true
	}
	return items, total, err
}

// ListForViewer returns course schedules scoped to the viewer:
//   - admins and instructors assigned to the course (or teaching the
//     schedule) see every schedule including location/link;
//   - actively enrolled learners see only relevant schedules (their bound
//     schedule, or unbound: scheduled/ongoing not yet ended) with the link;
//   - everyone else (including completed/dropped enrollments) sees only
//     upcoming scheduled/ongoing schedules and never the location/link, so
//     meeting links of other cohorts cannot be harvested.
func (s *Service) ListForViewer(ctx context.Context, courseID int64, viewer *web.Principal) ([]Schedule, error) {
	var viewerID int64
	isAdmin := false
	if viewer != nil {
		viewerID = viewer.UserID
		isAdmin = viewer.IsAdmin()
	}
	const q = `
		SELECT ts.id, ts.course_id, c.title, c.code, ts.instructor_id, COALESCE(u.full_name, ''),
		       ts.title, ts.delivery_mode, ts.location_or_link, ts.starts_at, ts.ends_at, ts.capacity, ts.status,
		       COUNT(e.id) FILTER (WHERE e.status IN ('active', 'completed'))::int AS enrolled_count,
		       ($3::bool
		        OR (EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		                    WHERE ur.user_id = $2 AND r.code = 'instructor')
		            AND (EXISTS (SELECT 1 FROM course_instructors ci WHERE ci.course_id = ts.course_id AND ci.user_id = $2)
		                 OR ts.instructor_id = $2))) AS privileged,
		       EXISTS (SELECT 1 FROM enrollments en
		               WHERE en.course_id = ts.course_id AND en.user_id = $2 AND en.status = 'active'
		                 AND (en.schedule_id IS NULL OR en.schedule_id = ts.id)) AS enrolled_relevant
		FROM training_schedules ts
		JOIN courses c ON c.id = ts.course_id
		LEFT JOIN users u ON u.id = ts.instructor_id
		LEFT JOIN enrollments e ON e.schedule_id = ts.id
		WHERE ts.course_id = $1
		GROUP BY ts.id, c.title, c.code, u.full_name
		ORDER BY ts.starts_at ASC, ts.id ASC
	`
	rows, err := s.pool.Query(ctx, q, courseID, viewerID, isAdmin)
	if err != nil {
		return nil, fmt.Errorf("list schedules for viewer: %w", err)
	}
	defer rows.Close()
	now := time.Now()
	var out []Schedule
	for rows.Next() {
		var sc Schedule
		var privileged, enrolledRelevant bool
		if err := rows.Scan(
			&sc.ID, &sc.CourseID, &sc.CourseTitle, &sc.CourseCode, &sc.InstructorID, &sc.InstructorName,
			&sc.Title, &sc.DeliveryMode, &sc.LocationOrLink, &sc.StartsAt, &sc.EndsAt, &sc.Capacity, &sc.Status,
			&sc.EnrolledCount, &privileged, &enrolledRelevant,
		); err != nil {
			return nil, fmt.Errorf("scan schedule for viewer: %w", err)
		}
		relevant := (sc.Status == "scheduled" || sc.Status == "ongoing") && sc.EndsAt.After(now)
		switch {
		case privileged:
			sc.LocationVisible = true
			out = append(out, sc)
		case enrolledRelevant && relevant:
			sc.LocationVisible = true
			out = append(out, sc)
		case relevant:
			sc.LocationOrLink = ""
			out = append(out, sc)
		}
	}
	return out, rows.Err()
}

// GetByID fetches a single schedule.
func (s *Service) GetByID(ctx context.Context, id int64) (Schedule, error) {
	const q = `
		SELECT ts.id, ts.course_id, c.title, c.code, ts.instructor_id, COALESCE(u.full_name, ''),
		       ts.title, ts.delivery_mode, ts.location_or_link, ts.starts_at, ts.ends_at, ts.capacity, ts.status,
		       COUNT(e.id) FILTER (WHERE e.status IN ('active', 'completed'))::int AS enrolled_count
		FROM training_schedules ts
		JOIN courses c ON c.id = ts.course_id
		LEFT JOIN users u ON u.id = ts.instructor_id
		LEFT JOIN enrollments e ON e.schedule_id = ts.id
		WHERE ts.id = $1
		GROUP BY ts.id, c.title, c.code, u.full_name
	`
	var sc Schedule
	err := s.pool.QueryRow(ctx, q, id).Scan(
		&sc.ID, &sc.CourseID, &sc.CourseTitle, &sc.CourseCode, &sc.InstructorID, &sc.InstructorName,
		&sc.Title, &sc.DeliveryMode, &sc.LocationOrLink, &sc.StartsAt, &sc.EndsAt, &sc.Capacity, &sc.Status,
		&sc.EnrolledCount,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Schedule{}, ErrNotFound
	}
	if err != nil {
		return Schedule{}, fmt.Errorf("get schedule: %w", err)
	}
	return sc, nil
}

// Create inserts a new training schedule.
func (s *Service) Create(ctx context.Context, actorID int64, in SaveInput, ip string) (int64, error) {
	title, loc, startsAt, endsAt, capacity, err := s.parseAndValidate(in)
	if err != nil {
		return 0, err
	}

	var id int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var courseID int64
		if err := tx.QueryRow(ctx, `SELECT id FROM courses WHERE id = $1 FOR SHARE`, in.CourseID).Scan(&courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: kursus yang dipilih tidak ditemukan", ErrValidation)
			}
			return fmt.Errorf("lock course for schedule create: %w", err)
		}
		if err := validateInstructorEligibleTx(ctx, tx, in.InstructorID); err != nil {
			return err
		}

		const q = `
			INSERT INTO training_schedules (course_id, instructor_id, title, delivery_mode, location_or_link, starts_at, ends_at, capacity, status, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, q,
			in.CourseID, in.InstructorID, title, in.DeliveryMode, loc, startsAt, endsAt, capacity, in.Status, actorID,
		).Scan(&id); err != nil {
			if database.IsForeignKeyViolation(err) {
				return fmt.Errorf("%w: kursus atau instruktur tidak valid", ErrValidation)
			}
			return fmt.Errorf("insert schedule: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, in.CourseID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "schedule.created",
			EntityType:  "training_schedule",
			EntityID:    &id,
			Metadata:    map[string]any{"course_id": in.CourseID},
			IPAddress:   ip,
		})
	})
	return id, err
}

// Update modifies an existing training schedule.
func (s *Service) Update(ctx context.Context, actorID, scheduleID int64, in SaveInput, ip string) error {
	title, loc, startsAt, endsAt, capacity, err := s.parseAndValidate(in)
	if err != nil {
		return err
	}

	var newlyCompleted []int64
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var curCourseID int64
		var curStatus string
		var curStartsAt, curEndsAt time.Time
		if err := tx.QueryRow(ctx, `SELECT course_id, status, starts_at, ends_at FROM training_schedules WHERE id = $1 FOR UPDATE`, scheduleID).Scan(&curCourseID, &curStatus, &curStartsAt, &curEndsAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock schedule for update: %w", err)
		}
		if in.CourseID != curCourseID {
			return fmt.Errorf("%w: jadwal tidak dapat dipindahkan ke kursus lain", ErrValidation)
		}
		if !validScheduleTransition(curStatus, in.Status) {
			return fmt.Errorf("%w: transisi status jadwal %s ke %s tidak diizinkan", ErrValidation, curStatus, in.Status)
		}
		if capacity != nil {
			// Capacity binds seats still to be taken: completed
			// enrollments no longer consume one.
			var enrolled int
			if err := tx.QueryRow(ctx, `SELECT COUNT(*)::int FROM enrollments WHERE schedule_id = $1 AND status = 'active'`, scheduleID).Scan(&enrolled); err != nil {
				return fmt.Errorf("count schedule enrollments for capacity: %w", err)
			}
			if *capacity < enrolled {
				return fmt.Errorf("%w: kapasitas tidak boleh lebih kecil dari peserta terdaftar (%d)", ErrValidation, enrolled)
			}
		}
		if err := validateInstructorEligibleTx(ctx, tx, in.InstructorID); err != nil {
			return err
		}

		const q = `
			UPDATE training_schedules
			SET instructor_id = $1, title = $2, delivery_mode = $3, location_or_link = $4,
			    starts_at = $5, ends_at = $6, capacity = $7, status = $8, updated_at = NOW()
			WHERE id = $9
		`
		if _, err := tx.Exec(ctx, q, in.InstructorID, title, in.DeliveryMode, loc, startsAt, endsAt, capacity, in.Status, scheduleID); err != nil {
			return fmt.Errorf("update schedule: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, curCourseID); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "schedule.updated",
			EntityType:  "training_schedule",
			EntityID:    &scheduleID,
			Metadata:    map[string]any{"status": in.Status},
			IPAddress:   ip,
		}); err != nil {
			return err
		}
		if curStatus != in.Status || !curStartsAt.Equal(startsAt) || !curEndsAt.Equal(endsAt) {
			var rerr error
			newlyCompleted, rerr = s.applyScheduleChangeEffectsTx(ctx, tx, scheduleID, in.Status == "cancelled", ip)
			return rerr
		}
		return nil
	})
	if err == nil {
		s.afterScheduleChange(ctx, newlyCompleted)
	}
	return err
}

// UpdateStatus changes a schedule status (e.g. cancelled/completed).
func (s *Service) UpdateStatus(ctx context.Context, actorID, scheduleID int64, newStatus, ip string) error {
	if newStatus != "scheduled" && newStatus != "ongoing" && newStatus != "completed" && newStatus != "cancelled" {
		return fmt.Errorf("%w: status jadwal tidak valid", ErrValidation)
	}
	var newlyCompleted []int64
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var curStatus string
		var courseID int64
		if err := tx.QueryRow(ctx, `SELECT status, course_id FROM training_schedules WHERE id = $1 FOR UPDATE`, scheduleID).Scan(&curStatus, &courseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock schedule for status update: %w", err)
		}
		if !validScheduleTransition(curStatus, newStatus) {
			return fmt.Errorf("%w: transisi status jadwal %s ke %s tidak diizinkan", ErrValidation, curStatus, newStatus)
		}
		if _, err := tx.Exec(ctx, `UPDATE training_schedules SET status = $1, updated_at = NOW() WHERE id = $2`, newStatus, scheduleID); err != nil {
			return fmt.Errorf("update schedule status: %w", err)
		}
		if err := ensureCanManageTx(ctx, tx, actorID, courseID); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "schedule.status_changed",
			EntityType:  "training_schedule",
			EntityID:    &scheduleID,
			Metadata:    map[string]any{"status": newStatus},
			IPAddress:   ip,
		}); err != nil {
			return err
		}
		if curStatus != newStatus {
			var rerr error
			newlyCompleted, rerr = s.applyScheduleChangeEffectsTx(ctx, tx, scheduleID, newStatus == "cancelled", ip)
			return rerr
		}
		return nil
	})
	if err == nil {
		s.afterScheduleChange(ctx, newlyCompleted)
	}
	return err
}

// ListAttendanceForSchedule returns eligible enrollees for the schedule's course along with any marked attendance.
func (s *Service) ListAttendanceForSchedule(ctx context.Context, scheduleID int64) (Schedule, []AttendanceRow, error) {
	sc, err := s.GetByID(ctx, scheduleID)
	if err != nil {
		return Schedule{}, nil, err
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
		ORDER BY u.full_name ASC
	`
	rows, err := s.pool.Query(ctx, q, sc.CourseID, scheduleID)
	if err != nil {
		return sc, nil, fmt.Errorf("list attendance rows: %w", err)
	}
	defer rows.Close()

	var list []AttendanceRow
	for rows.Next() {
		var r AttendanceRow
		if err := rows.Scan(&r.EnrollmentID, &r.UserID, &r.FullName, &r.Email, &r.Status, &r.Notes, &r.MarkedAt); err != nil {
			return sc, nil, fmt.Errorf("scan attendance row: %w", err)
		}
		list = append(list, r)
	}
	return sc, list, rows.Err()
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

		if err := ensureCanManageTx(ctx, tx, actorID, scheduleCourseID); err != nil {
			return err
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
// edits still allowed); a cancelled cohort must be recreated, not revived,
// so its attendance/enrollment history stays unambiguous.
func validScheduleTransition(from, to string) bool {
	if from == to {
		return true
	}
	switch from {
	case "scheduled":
		return to == "ongoing" || to == "completed" || to == "cancelled"
	case "ongoing":
		return to == "completed" || to == "cancelled"
	default:
		return false
	}
}

func validateInstructorEligibleTx(ctx context.Context, tx pgx.Tx, instructorID *int64) error {
	if instructorID == nil || *instructorID <= 0 {
		return nil
	}
	var eligible bool
	const q = `
		SELECT EXISTS (
			SELECT 1
			FROM users u
			JOIN user_roles ur ON ur.user_id = u.id
			JOIN roles r ON r.id = ur.role_id
			WHERE u.id = $1 AND u.status = 'active' AND r.code = $2
		)
	`
	if err := tx.QueryRow(ctx, q, *instructorID, web.RoleInstructor).Scan(&eligible); err != nil {
		return fmt.Errorf("check schedule instructor eligibility: %w", err)
	}
	if !eligible {
		return fmt.Errorf("%w: instruktur jadwal harus pengguna aktif dengan role Instruktur", ErrValidation)
	}
	return nil
}

func scanSchedules(rows pgx.Rows) ([]Schedule, error) {
	var list []Schedule
	for rows.Next() {
		var sc Schedule
		if err := rows.Scan(
			&sc.ID, &sc.CourseID, &sc.CourseTitle, &sc.CourseCode, &sc.InstructorID, &sc.InstructorName,
			&sc.Title, &sc.DeliveryMode, &sc.LocationOrLink, &sc.StartsAt, &sc.EndsAt, &sc.Capacity, &sc.Status,
			&sc.EnrolledCount,
		); err != nil {
			return nil, fmt.Errorf("scan schedule: %w", err)
		}
		list = append(list, sc)
	}
	return list, rows.Err()
}

func (s *Service) parseAndValidate(in SaveInput) (title, loc string, startsAt, endsAt time.Time, capacity *int, err error) {
	title = strings.TrimSpace(in.Title)
	loc = strings.TrimSpace(in.LocationOrLink)

	if in.CourseID < 0 {
		err = fmt.Errorf("%w: kursus yang dipilih tidak valid", ErrValidation)
		return
	}
	if in.CourseID == 0 {
		err = fmt.Errorf("%w: kursus wajib dipilih", ErrValidation)
		return
	}
	if in.InstructorID != nil && *in.InstructorID <= 0 {
		err = fmt.Errorf("%w: instruktur yang dipilih tidak valid", ErrValidation)
		return
	}
	if title == "" {
		err = fmt.Errorf("%w: judul jadwal wajib diisi", ErrValidation)
		return
	}
	for _, chk := range []error{
		validate.MaxLen("judul jadwal", title, 200),
		validate.MaxLen("lokasi atau tautan", loc, 500),
	} {
		if chk != nil {
			err = fmt.Errorf("%w: %s", ErrValidation, chk.Error())
			return
		}
	}
	if in.DeliveryMode != "online" && in.DeliveryMode != "onsite" && in.DeliveryMode != "hybrid" {
		err = fmt.Errorf("%w: metode pelaksanaan tidak valid", ErrValidation)
		return
	}
	if in.Status != "scheduled" && in.Status != "ongoing" && in.Status != "completed" && in.Status != "cancelled" {
		err = fmt.Errorf("%w: status jadwal tidak valid", ErrValidation)
		return
	}

	startsAt, err = parseDateTimeLocal(in.StartsAtStr, s.Location())
	if err != nil {
		err = fmt.Errorf("%w: waktu mulai tidak valid", ErrValidation)
		return
	}
	endsAt, err = parseDateTimeLocal(in.EndsAtStr, s.Location())
	if err != nil {
		err = fmt.Errorf("%w: waktu selesai tidak valid", ErrValidation)
		return
	}
	if !endsAt.After(startsAt) {
		err = fmt.Errorf("%w: waktu selesai harus lebih lambat dari waktu mulai", ErrValidation)
		return
	}

	if capStr := strings.TrimSpace(in.CapacityStr); capStr != "" {
		c, convErr := strconv.Atoi(capStr)
		if convErr != nil || c <= 0 {
			err = fmt.Errorf("%w: kapasitas peserta harus bilangan bulat positif", ErrValidation)
			return
		}
		capacity = &c
	}
	return
}

func parseDateTimeLocal(raw string, loc *time.Location) (time.Time, error) {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("invalid datetime")
}

// ensureCanManageTx re-checks course management rights inside the mutation
// transaction (closing the handler check-then-act race with instructor
// removal) for EVERY actor, mirroring course.CanManageCourse: an active
// admin, or an active instructor still assigned to the course. There is
// no trusted-internal-caller bypass: a service mutation with an actorID
// that could not pass the handler check fails here too.
func ensureCanManageTx(ctx context.Context, tx pgx.Tx, actorID, courseID int64) error {
	var isActive, isAdmin, isInstructor, assigned bool
	err := tx.QueryRow(ctx, `
		SELECT
		  COALESCE((SELECT status = 'active' FROM users WHERE id = $1), FALSE),
		  EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		          WHERE ur.user_id = $1 AND r.code IN ('super_admin', 'learning_admin')),
		  EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		          WHERE ur.user_id = $1 AND r.code = 'instructor'),
		  EXISTS (SELECT 1 FROM course_instructors WHERE course_id = $2 AND user_id = $1)
	`, actorID, courseID).Scan(&isActive, &isAdmin, &isInstructor, &assigned)
	if err != nil {
		return fmt.Errorf("recheck course management rights: %w", err)
	}
	if !isActive || (!isAdmin && !(isInstructor && assigned)) {
		return ErrForbiddenManage
	}
	return nil
}
