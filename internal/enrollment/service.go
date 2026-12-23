package enrollment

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
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound           = errors.New("data pendaftaran atau kursus tidak ditemukan")
	ErrAlreadyEnrolled    = errors.New("pengguna sudah terdaftar pada kursus ini")
	ErrCourseNotPublished = errors.New("pendaftaran hanya dapat dilakukan pada kursus yang sudah dipublikasikan")
	ErrAudienceForbidden  = errors.New("kursus ini hanya tersedia untuk pengguna internal")
	ErrSelfEnrollDisabled = errors.New("kursus ini hanya menerima pendaftaran melalui administrator")
	ErrScheduleInvalid    = errors.New("jadwal pelatihan tidak valid atau tidak tersedia untuk kursus ini")
	ErrScheduleFull       = errors.New("kuota jadwal pelatihan sudah penuh")
	ErrUserNotActive      = errors.New("akun pengguna harus aktif untuk didaftarkan ke kursus")
	ErrAccessDenied       = errors.New("Anda belum terdaftar aktif pada kursus ini")
	ErrInstructorConflict = errors.New("instruktur yang ditugaskan pada kursus ini tidak dapat mendaftar sebagai peserta tanpa role Peserta")
	ErrAlreadyCompleted   = errors.New("status pendaftaran yang sudah selesai tidak dapat diubah")
	ErrValidation         = errors.New("data pendaftaran tidak valid")
	ErrForbidden          = errors.New("Anda tidak memiliki izin untuk mengubah status pendaftaran ini")
)

// EnrollmentRow represents an enrollment joined with user, course, and optional schedule details.
type EnrollmentRow struct {
	ID            int64
	UserID        int64
	UserFullName  string
	UserEmail     string
	UserCategory  string
	CourseID      int64
	CourseCode    string
	CourseSlug    string
	CourseTitle   string
	ScheduleID    *int64
	ScheduleTitle string
	Status        string
	EnrolledAt    time.Time
	CompletedAt   *time.Time
}

// LearnerCourseCard represents a course displayed on the learner's My Courses page.
type LearnerCourseCard struct {
	EnrollmentID        int64
	CourseID            int64
	CourseCode          string
	CourseSlug          string
	CourseTitle         string
	CourseSummary       string
	ThumbnailStorageKey string
	Status              string
	ScheduleTitle       string
	EnrolledAt          time.Time
}

// ActiveUserOption provides active users for admin enrollment selection.
type ActiveUserOption struct {
	ID       int64
	FullName string
	Email    string
	Category string
}

// CourseProgressSnapshot summarizes an enrollment's completion progress and policy readiness.
type CourseProgressSnapshot struct {
	EnrollmentID              int64
	CompletedMandatoryLessons int
	TotalMandatoryLessons     int
	LessonPercent             int
	PassedRequiredAssessments int
	TotalRequiredAssessments  int
	AvgBestScore              *float64
	RequireMandatoryLessons   bool
	RequireAssessments        bool
	MinAssessmentScore        *float64
	RequireAttendance         bool
	AttendancePresent         bool
	Eligible                  bool
	LessonsMet                bool
	AssessmentsMet            bool
	AttendanceMet             bool
	IsCompleted               bool
	// Completable is false when the course is not published or the
	// learner no longer passes the course audience: policy Eligible may
	// be true, but completion/certificate issuance must not happen
	// (e.g. archiving a course must never publish certificates).
	Completable bool
	// HasCertificate lets batch recompute skip enrollments whose
	// certificate already exists instead of re-checking one by one.
	HasCertificate bool
}

// CourseAssessmentItem summarizes a published assessment for an enrolled learner.
type CourseAssessmentItem struct {
	ID               int64
	ModuleID         *int64
	Title            string
	IsRequired       bool
	TimeLimitMinutes int
	MaxAttempts      int
	PassingScore     float64
	AttemptsUsed     int
	BestPercentage   *float64
	HasPassed        bool
	HasInProgress    bool
	InProgressID     int64
}

// ProgressReader lets enrollment views track lesson visits and render progress snapshots without importing progress.
type ProgressReader interface {
	RecordLessonVisit(ctx context.Context, enrollmentID, courseID, lessonID int64) error
	GetLessonProgressMap(ctx context.Context, enrollmentID int64) (map[int64]string, error)
	GetCourseProgressSnapshot(ctx context.Context, enrollmentID int64) (CourseProgressSnapshot, error)
	GetCourseProgressSnapshots(ctx context.Context, enrollmentIDs []int64) (map[int64]CourseProgressSnapshot, error)
}

// AssessmentReader lets enrollment views list published assessments for a course without importing assessment.
type AssessmentReader interface {
	ListLearnerAssessments(ctx context.Context, enrollmentID, courseID int64) ([]CourseAssessmentItem, error)
}

// CompletionEvaluator re-evaluates completion after reactivation
// (progress.Service), wired via SetCompletionEvaluator to avoid an import
// cycle (progress imports enrollment for its snapshot type).
type CompletionEvaluator interface {
	RecomputeEnrollmentsTx(ctx context.Context, tx pgx.Tx, enrollmentIDs []int64, ip string) ([]int64, error)
	AfterCompletionCommit(ctx context.Context, enrollmentIDs ...int64)
}

// Service handles transactional course enrollments and access verification.
type Service struct {
	pool           *pgxpool.Pool
	completionEval CompletionEvaluator
}

// SetCompletionEvaluator wires the progress service after construction.
func (s *Service) SetCompletionEvaluator(e CompletionEvaluator) { s.completionEval = e }

// NewService constructs an enrollment Service.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// IsEnrolled implements lesson.EnrollmentChecker.
func (s *Service) IsEnrolled(ctx context.Context, userID, courseID int64) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM enrollments
			WHERE user_id = $1 AND course_id = $2 AND status IN ('active', 'completed')
		)
	`, userID, courseID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("check enrollment: %w", err)
	}
	return ok, nil
}

// GetStatus implements course.EnrollmentStatusChecker.
func (s *Service) GetStatus(ctx context.Context, userID, courseID int64) (bool, string, error) {
	var status string
	err := s.pool.QueryRow(ctx, `SELECT status FROM enrollments WHERE user_id = $1 AND course_id = $2`, userID, courseID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("get enrollment status: %w", err)
	}
	return true, status, nil
}

// Enroll executes transactional enrollment validating user status, course status/audience/mode, schedule capacity, and uniqueness.
// Whether this is a self-enrollment is DERIVED from actor vs target, never
// trusted from the caller-supplied bool (kept only for signature
// compatibility): enrolling someone else requires an active admin actor
// re-checked in the transaction, and enrolling yourself always goes
// through the self-enroll mode check.
func (s *Service) Enroll(ctx context.Context, actorID, targetUserID, courseID int64, scheduleID *int64, _ bool, ip string) (int64, error) {
	if targetUserID <= 0 || courseID <= 0 || actorID <= 0 {
		return 0, ErrValidation
	}
	isSelfEnroll := actorID == targetUserID

	var enrollmentID int64
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if !isSelfEnroll {
			if err := ensureAdminTx(ctx, tx, actorID); err != nil {
				return err
			}
		}
		if err := validateEnrollTx(ctx, tx, targetUserID, courseID, scheduleID, isSelfEnroll, 0); err != nil {
			return err
		}
		if scheduleID != nil && *scheduleID <= 0 {
			scheduleID = nil
		}

		const insertQ = `
			INSERT INTO enrollments (user_id, course_id, schedule_id, status, enrolled_by)
			VALUES ($1, $2, $3, 'active', $4)
			RETURNING id
		`
		if err := tx.QueryRow(ctx, insertQ, targetUserID, courseID, scheduleID, actorID).Scan(&enrollmentID); err != nil {
			if database.IsUniqueViolation(err) {
				return ErrAlreadyEnrolled
			}
			if database.IsForeignKeyViolation(err) {
				return ErrScheduleInvalid
			}
			return fmt.Errorf("insert enrollment: %w", err)
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "enrollment.created",
			EntityType:  "enrollment",
			EntityID:    &enrollmentID,
			Metadata: map[string]any{
				"user_id":     targetUserID,
				"course_id":   courseID,
				"schedule_id": scheduleID,
				"self_enroll": isSelfEnroll,
			},
			IPAddress: ip,
		})
	})
	return enrollmentID, err
}

// validateEnrollTx applies every enrollment eligibility rule inside tx: the
// target user must be active, the course published and audience-compatible,
// self-enroll mode respected, assigned instructors need a learner role, and
// the schedule (when bound) must belong to the course, be open, and have
// capacity left. Enroll and enrollment reactivation share it so the rules
// cannot drift. excludeEnrollmentID is the reactivating enrollment itself,
// excluded from the capacity count; pass 0 for a fresh enrollment. The user
// row and schedule row are locked, serializing capacity checks.
func validateEnrollTx(ctx context.Context, tx pgx.Tx, targetUserID, courseID int64, scheduleID *int64, isSelfEnroll bool, excludeEnrollmentID int64) error {
	var userCategory, userStatus string
	if err := tx.QueryRow(ctx, `SELECT category, status FROM users WHERE id = $1 FOR UPDATE`, targetUserID).Scan(&userCategory, &userStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("lock target user: %w", err)
	}
	if userStatus != "active" {
		return ErrUserNotActive
	}

	var courseStatus, audience, enrollMode string
	if err := tx.QueryRow(ctx, `SELECT status, audience, enrollment_mode FROM courses WHERE id = $1 FOR SHARE`, courseID).Scan(&courseStatus, &audience, &enrollMode); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("lookup course for enrollment: %w", err)
	}
	if courseStatus != "published" {
		return ErrCourseNotPublished
	}
	// ADR-009: assigned instructor cannot enroll as a learner in the same course without an explicit learner role.
	var isAssignedInstructor bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM course_instructors ci
		JOIN user_roles ur ON ur.user_id = ci.user_id
		JOIN roles r ON r.id = ur.role_id AND r.code = 'instructor'
		WHERE ci.course_id = $1 AND ci.user_id = $2)`, courseID, targetUserID).Scan(&isAssignedInstructor); err != nil {
		return fmt.Errorf("check course instructor conflict: %w", err)
	}
	if audience == web.AudienceInternalOnly && userCategory != "internal" && !isAssignedInstructor {
		// External admins keep audience access everywhere else
		// (CanAccessAudience); enrollment must not be the exception.
		var isAdmin bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
			               WHERE ur.user_id = $1 AND r.code IN ('super_admin', 'learning_admin'))
		`, targetUserID).Scan(&isAdmin); err != nil {
			return fmt.Errorf("check admin audience exception: %w", err)
		}
		if !isAdmin {
			return ErrAudienceForbidden
		}
	}
	if isSelfEnroll && enrollMode != "self_enroll" {
		return ErrSelfEnrollDisabled
	}

	if isAssignedInstructor {
		var hasLearnerRole bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM user_roles ur
				JOIN roles r ON r.id = ur.role_id
				WHERE ur.user_id = $1 AND r.code = $2
			)
		`, targetUserID, web.RoleLearner).Scan(&hasLearnerRole); err != nil {
			return fmt.Errorf("check learner role for assigned instructor: %w", err)
		}
		if !hasLearnerRole {
			return ErrInstructorConflict
		}
	}

	if scheduleID != nil && *scheduleID > 0 {
		var (
			schedCourseID int64
			schedCapacity *int
			schedStatus   string
			schedEndsAt   time.Time
		)
		if err := tx.QueryRow(ctx, `SELECT course_id, capacity, status, ends_at FROM training_schedules WHERE id = $1 FOR UPDATE`, *scheduleID).Scan(&schedCourseID, &schedCapacity, &schedStatus, &schedEndsAt); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrScheduleInvalid
			}
			return fmt.Errorf("lock training schedule: %w", err)
		}
		// A session that already ended cannot be enrolled into, even if
		// nobody flipped its status to completed.
		if schedCourseID != courseID || (schedStatus != "scheduled" && schedStatus != "ongoing") || !schedEndsAt.After(time.Now()) {
			return ErrScheduleInvalid
		}
		if schedCapacity != nil {
			// Capacity counts seats still to be taken (active only);
			// completed enrollments must not block new participants.
			var count int
			if err := tx.QueryRow(ctx, `
				SELECT COUNT(*)::int FROM enrollments
				WHERE schedule_id = $1 AND status = 'active' AND id <> $2
			`, *scheduleID, excludeEnrollmentID).Scan(&count); err != nil {
				return fmt.Errorf("count schedule enrollments: %w", err)
			}
			if count >= *schedCapacity {
				return ErrScheduleFull
			}
		}
	}
	return nil
}

// UpdateStatus toggles an enrollment between active and dropped.
func (s *Service) UpdateStatus(ctx context.Context, actorID, enrollmentID int64, newStatus, ip string) error {
	if newStatus != "active" && newStatus != "dropped" {
		return fmt.Errorf("%w: status enrollment hanya boleh active atau dropped", ErrValidation)
	}

	var newlyCompleted []int64
	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := ensureAdminTx(ctx, tx, actorID); err != nil {
			return err
		}
		// Read the enrollment identity first so reactivation validation can
		// take locks in the same order as Enroll (user, then schedule)
		// before locking the enrollment row itself.
		var (
			targetUserID int64
			courseID     int64
			scheduleID   *int64
		)
		var observedStatus string
		if err := tx.QueryRow(ctx, `SELECT user_id, course_id, schedule_id, status FROM enrollments WHERE id = $1`, enrollmentID).Scan(&targetUserID, &courseID, &scheduleID, &observedStatus); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lookup enrollment: %w", err)
		}

		// Reactivation must pass the same eligibility checks as a fresh
		// enrollment: active user, published course, audience, instructor
		// conflict, and an open schedule with capacity left. Validation runs
		// before the enrollment row lock to keep Enroll's lock order
		// (user, then schedule); the status is rechecked under lock below.
		reactivating := observedStatus == "dropped" && newStatus == "active"
		if reactivating && scheduleID != nil {
			// A bound schedule that is cancelled/completed/already ended
			// must not make reactivation impossible forever: unbind and
			// reactivate at course level instead.
			var schedStatus string
			var schedEndsAt time.Time
			err := tx.QueryRow(ctx, `SELECT status, ends_at FROM training_schedules WHERE id = $1`, *scheduleID).Scan(&schedStatus, &schedEndsAt)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil &&
				((schedStatus != "scheduled" && schedStatus != "ongoing") || !schedEndsAt.After(time.Now()))) {
				scheduleID = nil
			} else if err != nil {
				return fmt.Errorf("check bound schedule for reactivation: %w", err)
			}
		}
		if reactivating {
			if err := validateEnrollTx(ctx, tx, targetUserID, courseID, scheduleID, false, enrollmentID); err != nil {
				return err
			}
		}

		var currentStatus string
		var lockedScheduleID *int64
		if err := tx.QueryRow(ctx, `SELECT status, schedule_id FROM enrollments WHERE id = $1 FOR UPDATE`, enrollmentID).Scan(&currentStatus, &lockedScheduleID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("lock enrollment: %w", err)
		}
		if currentStatus == "completed" {
			return ErrAlreadyCompleted
		}
		if currentStatus == "dropped" && newStatus == "active" && observedStatus != "dropped" {
			// Status changed to dropped after the unlocked read, so the
			// reactivation checks above were skipped; run them now. Locks
			// already held make this safe, if less ideally ordered.
			if err := validateEnrollTx(ctx, tx, targetUserID, courseID, scheduleID, false, enrollmentID); err != nil {
				return err
			}
		}

		// Reactivation restarts the enrollment clock: enrolled_at drives
		// attendance validity (enrolled_at <= schedule ends_at), so a
		// stale pre-drop timestamp would let attendance be back-dated
		// into sessions held while the learner was dropped. schedule_id
		// comes from the locked row (never the unlocked read, which a
		// concurrent schedule cancel may have unbound since), except the
		// deliberate dead-schedule unbind above.
		reactivatingNow := currentStatus == "dropped" && newStatus == "active"
		finalScheduleID := lockedScheduleID
		if reactivatingNow && scheduleID == nil {
			finalScheduleID = nil
		}
		tag, err := tx.Exec(ctx, `
			UPDATE enrollments
			SET status = $1, completed_at = NULL, updated_at = NOW(),
			    schedule_id = $3,
			    enrolled_at = CASE WHEN $4 THEN NOW() ELSE enrolled_at END
			WHERE id = $2
		`, newStatus, enrollmentID, finalScheduleID, reactivatingNow)
		if err != nil {
			return fmt.Errorf("update enrollment status: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}

		if err := audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "enrollment.status_changed",
			EntityType:  "enrollment",
			EntityID:    &enrollmentID,
			Metadata:    map[string]any{"status": newStatus},
			IPAddress:   ip,
		}); err != nil {
			return err
		}
		// Reactivation can immediately complete: prior lesson/assessment/
		// attendance evidence survives a drop, and no other event may
		// ever re-evaluate this enrollment.
		if currentStatus == "dropped" && newStatus == "active" && s.completionEval != nil {
			var rerr error
			newlyCompleted, rerr = s.completionEval.RecomputeEnrollmentsTx(ctx, tx, []int64{enrollmentID}, ip)
			return rerr
		}
		return nil
	})
	if err == nil && s.completionEval != nil && len(newlyCompleted) > 0 {
		s.completionEval.AfterCompletionCommit(ctx, newlyCompleted...)
	}
	return err
}

// ListAdmin returns filtered, paginated enrollments for admin management.
func (s *Service) ListAdmin(ctx context.Context, courseID int64, statusFilter, search string, page, pageSize int) ([]EnrollmentRow, int, error) {
	page = web.ClampPage(page)
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}
	status := strings.TrimSpace(statusFilter)
	if status != "active" && status != "completed" && status != "dropped" {
		status = "all"
	}
	searchLike := validate.LikePattern(search)

	const countQ = `
		SELECT COUNT(*)::int
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		JOIN courses c ON c.id = e.course_id
		WHERE ($1::bigint = 0 OR e.course_id = $1)
		  AND ($2 = 'all' OR e.status = $2)
		  AND ($3 = '' OR LOWER(u.full_name) LIKE $3 OR LOWER(u.email) LIKE $3 OR LOWER(c.title) LIKE $3)
	`
	var total int
	if err := s.pool.QueryRow(ctx, countQ, courseID, status, searchLike).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count enrollments: %w", err)
	}

	const listQ = `
		SELECT e.id, e.user_id, u.full_name, u.email, u.category,
		       e.course_id, c.code, c.slug, c.title,
		       e.schedule_id, COALESCE(ts.title, ''), e.status, e.enrolled_at, e.completed_at
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		JOIN courses c ON c.id = e.course_id
		LEFT JOIN training_schedules ts ON ts.id = e.schedule_id
		WHERE ($1::bigint = 0 OR e.course_id = $1)
		  AND ($2 = 'all' OR e.status = $2)
		  AND ($3 = '' OR LOWER(u.full_name) LIKE $3 OR LOWER(u.email) LIKE $3 OR LOWER(c.title) LIKE $3)
		ORDER BY e.enrolled_at DESC, e.id DESC
		LIMIT $4 OFFSET $5
	`
	rows, err := s.pool.Query(ctx, listQ, courseID, status, searchLike, pageSize, (page-1)*pageSize)
	if err != nil {
		return nil, 0, fmt.Errorf("list enrollments: %w", err)
	}
	defer rows.Close()

	items, err := scanEnrollmentRows(rows)
	return items, total, err
}

// ListByCourse returns enrollments for courseID (for instructor participant oversight).
func (s *Service) ListByCourse(ctx context.Context, courseID int64) ([]EnrollmentRow, error) {
	const q = `
		SELECT e.id, e.user_id, u.full_name, u.email, u.category,
		       e.course_id, c.code, c.slug, c.title,
		       e.schedule_id, COALESCE(ts.title, ''), e.status, e.enrolled_at, e.completed_at
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		JOIN courses c ON c.id = e.course_id
		LEFT JOIN training_schedules ts ON ts.id = e.schedule_id
		WHERE e.course_id = $1
		ORDER BY u.full_name ASC
	`
	rows, err := s.pool.Query(ctx, q, courseID)
	if err != nil {
		return nil, fmt.Errorf("list enrollments by course: %w", err)
	}
	defer rows.Close()
	return scanEnrollmentRows(rows)
}

// ListLearnerCourses returns active and completed courses for userID.
func (s *Service) ListLearnerCourses(ctx context.Context, userID int64) ([]LearnerCourseCard, error) {
	q := `
		SELECT e.id, c.id, c.code, c.slug, c.title, c.summary, COALESCE(c.thumbnail_storage_key, ''),
		       e.status, COALESCE(ts.title, ''), e.enrolled_at
		FROM enrollments e
		JOIN courses c ON c.id = e.course_id
		JOIN users u ON u.id = e.user_id
		LEFT JOIN training_schedules ts ON ts.id = e.schedule_id
		WHERE e.user_id = $1 AND e.status IN ('active', 'completed') AND c.status = 'published'
		  AND ` + web.AudienceAccessSQL("c", "u") + `
		ORDER BY e.enrolled_at DESC, e.id DESC
	`
	rows, err := s.pool.Query(ctx, q, userID)
	if err != nil {
		return nil, fmt.Errorf("list learner courses: %w", err)
	}
	defer rows.Close()

	var cards []LearnerCourseCard
	for rows.Next() {
		var card LearnerCourseCard
		if err := rows.Scan(
			&card.EnrollmentID, &card.CourseID, &card.CourseCode, &card.CourseSlug,
			&card.CourseTitle, &card.CourseSummary, &card.ThumbnailStorageKey,
			&card.Status, &card.ScheduleTitle, &card.EnrolledAt,
		); err != nil {
			return nil, fmt.Errorf("scan learner course card: %w", err)
		}
		cards = append(cards, card)
	}
	return cards, rows.Err()
}

// GetActiveEnrollment verifies userID has an active/completed enrollment in a published course.
func (s *Service) GetActiveEnrollment(ctx context.Context, userID, courseID int64) (EnrollmentRow, error) {
	q := `
		SELECT e.id, e.user_id, u.full_name, u.email, u.category,
		       e.course_id, c.code, c.slug, c.title,
		       e.schedule_id, COALESCE(ts.title, ''), e.status, e.enrolled_at, e.completed_at
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		JOIN courses c ON c.id = e.course_id
		LEFT JOIN training_schedules ts ON ts.id = e.schedule_id
		WHERE e.user_id = $1 AND e.course_id = $2
		  AND e.status IN ('active', 'completed')
		  AND c.status = 'published'
		  AND ` + web.AudienceAccessSQL("c", "u") + `
	`
	var row EnrollmentRow
	err := s.pool.QueryRow(ctx, q, userID, courseID).Scan(
		&row.ID, &row.UserID, &row.UserFullName, &row.UserEmail, &row.UserCategory,
		&row.CourseID, &row.CourseCode, &row.CourseSlug, &row.CourseTitle,
		&row.ScheduleID, &row.ScheduleTitle, &row.Status, &row.EnrolledAt, &row.CompletedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return EnrollmentRow{}, ErrAccessDenied
	}
	if err != nil {
		return EnrollmentRow{}, fmt.Errorf("get active enrollment: %w", err)
	}
	return row, nil
}

// activeUserOptionLimit bounds the participant dropdown; anyone beyond it is
// reachable through the search box.
const activeUserOptionLimit = 500

// ListActiveUsersMinimal returns active users whose name or email matches
// search (all when empty) for the admin enrollment dropdown. truncated reports
// that more users matched than were returned, so the page can say so instead
// of silently hiding them.
func (s *Service) ListActiveUsersMinimal(ctx context.Context, search string) (list []ActiveUserOption, truncated bool, err error) {
	const q = `
		SELECT id, full_name, email, category
		FROM users
		WHERE status = 'active'
		  AND ($1 = '' OR LOWER(full_name) LIKE $1 OR LOWER(email) LIKE $1)
		ORDER BY full_name ASC, id ASC
		LIMIT $2
	`
	rows, err := s.pool.Query(ctx, q, validate.LikePattern(search), activeUserOptionLimit+1)
	if err != nil {
		return nil, false, fmt.Errorf("list active users minimal: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var u ActiveUserOption
		if err := rows.Scan(&u.ID, &u.FullName, &u.Email, &u.Category); err != nil {
			return nil, false, fmt.Errorf("scan active user option: %w", err)
		}
		list = append(list, u)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate active user options: %w", err)
	}
	if len(list) > activeUserOptionLimit {
		return list[:activeUserOptionLimit], true, nil
	}
	return list, false, nil
}

func scanEnrollmentRows(rows pgx.Rows) ([]EnrollmentRow, error) {
	var items []EnrollmentRow
	for rows.Next() {
		var r EnrollmentRow
		if err := rows.Scan(
			&r.ID, &r.UserID, &r.UserFullName, &r.UserEmail, &r.UserCategory,
			&r.CourseID, &r.CourseCode, &r.CourseSlug, &r.CourseTitle,
			&r.ScheduleID, &r.ScheduleTitle, &r.Status, &r.EnrolledAt, &r.CompletedAt,
		); err != nil {
			return nil, fmt.Errorf("scan enrollment row: %w", err)
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

// ensureAdminTx enforces the admin-only rule for enrollment status
// changes inside the mutation transaction, for every actor (the route
// guard alone is not the authorization boundary).
func ensureAdminTx(ctx context.Context, tx pgx.Tx, actorID int64) error {
	var ok bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM users u
			JOIN user_roles ur ON ur.user_id = u.id
			JOIN roles r ON r.id = ur.role_id
			WHERE u.id = $1 AND u.status = 'active'
			  AND r.code IN ('super_admin', 'learning_admin')
		)
	`, actorID).Scan(&ok)
	if err != nil {
		return fmt.Errorf("recheck admin rights: %w", err)
	}
	if !ok {
		return ErrForbidden
	}
	return nil
}
