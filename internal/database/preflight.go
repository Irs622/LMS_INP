package database

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// preflightCheck is one data-integrity probe that must pass before the
// migration that would otherwise fail halfway through applying.
type preflightCheck struct {
	// beforeVersion: run only when current schema version < this.
	beforeVersion int64
	name          string
	// query returns a single count of violating rows. It must be safe to
	// run on the pre-migration schema; column-existence guards live in SQL.
	query string
	fix   string
}

var preflightChecks = []preflightCheck{
	{
		beforeVersion: 8,
		name:          "duplicate certificate verification tokens (00008 hashes them under a UNIQUE constraint)",
		query: `SELECT COUNT(*)::int FROM (
			SELECT verification_token FROM certificates
			GROUP BY verification_token HAVING COUNT(*) > 1
		) d`,
		fix: "deduplicate certificates.verification_token before migrating",
	},
	{
		beforeVersion: 9,
		name:          "assessments bound to a module of another course (00009 composite FK)",
		query: `SELECT COUNT(*)::int FROM assessments a
			JOIN course_modules cm ON cm.id = a.module_id
			WHERE cm.course_id <> a.course_id`,
		fix: "fix assessments.module_id / course_id mismatches",
	},
	{
		beforeVersion: 9,
		name:          "attempts whose enrollment course differs from the assessment course (00009 composite FK)",
		query: `SELECT COUNT(*)::int FROM assessment_attempts aa
			JOIN assessments a ON a.id = aa.assessment_id
			JOIN enrollments e ON e.id = aa.enrollment_id
			WHERE e.course_id <> a.course_id`,
		fix: "fix assessment_attempts enrollment/assessment course mismatches",
	},
	{
		beforeVersion: 9,
		name:          "attendances whose enrollment course differs from the schedule course (00009 composite FK)",
		query: `SELECT COUNT(*)::int FROM schedule_attendances sa
			JOIN training_schedules ts ON ts.id = sa.schedule_id
			JOIN enrollments e ON e.id = sa.enrollment_id
			WHERE e.course_id <> ts.course_id`,
		fix: "fix schedule_attendances enrollment/schedule course mismatches",
	},
	{
		beforeVersion: 10,
		name:          "lesson progress whose lesson belongs to another course than the enrollment (00010 composite FK)",
		query: `SELECT COUNT(*)::int FROM lesson_progress lp
			JOIN enrollments e ON e.id = lp.enrollment_id
			JOIN lessons l ON l.id = lp.lesson_id
			JOIN course_modules cm ON cm.id = l.module_id
			WHERE cm.course_id <> e.course_id`,
		fix: "fix lesson_progress enrollment/lesson course mismatches",
	},
	{
		beforeVersion: 10,
		name:          "answers whose question belongs to another assessment than the attempt (00010 composite FK)",
		query: `SELECT COUNT(*)::int FROM assessment_answers ans
			JOIN assessment_attempts aa ON aa.id = ans.attempt_id
			JOIN questions q ON q.id = ans.question_id
			WHERE q.assessment_id <> aa.assessment_id`,
		fix: "fix assessment_answers attempt/question assessment mismatches",
	},
	{
		beforeVersion: 10,
		name:          "answer drafts whose question belongs to another assessment than the attempt (00010 composite FK)",
		query: `SELECT COUNT(*)::int FROM assessment_answer_drafts d
			JOIN assessment_attempts aa ON aa.id = d.attempt_id
			JOIN questions q ON q.id = d.question_id
			WHERE q.assessment_id <> aa.assessment_id`,
		fix: "fix assessment_answer_drafts attempt/question assessment mismatches",
	},
	{
		beforeVersion: 11,
		name:          "attempt scores outside 0..max_score (00011 CHECK constraint)",
		query: `SELECT COUNT(*)::int FROM assessment_attempts
			WHERE (score IS NOT NULL AND score < 0)
			   OR (max_score IS NOT NULL AND max_score < 0)
			   OR (score IS NOT NULL AND max_score IS NOT NULL AND score > max_score)`,
		fix: "fix assessment_attempts score/max_score values",
	},
	{
		beforeVersion: 11,
		name:          "sessions expiring before they were created (00011 CHECK constraint)",
		query:         `SELECT COUNT(*)::int FROM sessions WHERE expires_at <= created_at`,
		fix:           "delete or fix sessions with expires_at <= created_at",
	},
}

// PreflightMigrations checks live data against the constraints upcoming
// migrations will add, so `migrate up` fails fast with an actionable
// message instead of dying mid-migration (goose applies each migration in
// its own transaction, but a half-upgraded schema still blocks deploy).
// Checks whose tables/columns do not exist yet (fresh database) are
// skipped: there is no legacy data to violate anything.
func PreflightMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	current, err := SchemaVersion(ctx, pool)
	if err != nil {
		return fmt.Errorf("preflight: read schema version: %w", err)
	}
	if current == 0 {
		return nil
	}
	var problems []string
	for _, chk := range preflightChecks {
		if current >= chk.beforeVersion {
			continue
		}
		var n int
		if err := pool.QueryRow(ctx, chk.query).Scan(&n); err != nil {
			// Missing table/column on an unexpected schema shape: the
			// migration itself will surface the real problem.
			continue
		}
		if n > 0 {
			problems = append(problems, fmt.Sprintf("%s: %d row(s) — %s", chk.name, n, chk.fix))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("migration preflight failed (schema version %d), fix data first:\n- %s",
			current, strings.Join(problems, "\n- "))
	}
	return nil
}
