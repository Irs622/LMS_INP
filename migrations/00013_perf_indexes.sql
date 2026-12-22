-- +goose Up
-- Performance indexes for background workers, FK cascades/restricts, and
-- dashboard/catalog aggregate scans. All indexes are additive and safe to
-- drop cleanly on rollback.

-- Partial index matching FinalizeExpiredAttempts expiry worker query.
CREATE INDEX IF NOT EXISTS idx_assessment_attempts_expiry
    ON assessment_attempts (expires_at ASC, id ASC)
    WHERE status IN ('in_progress', 'expired');

-- FK-leading indexes to avoid sequential scans when deleting or checking
-- lessons/questions referenced by progress, answers, or drafts.
CREATE INDEX IF NOT EXISTS idx_lesson_progress_lesson_id
    ON lesson_progress (lesson_id);

CREATE INDEX IF NOT EXISTS idx_assessment_answers_question_id
    ON assessment_answers (question_id);

CREATE INDEX IF NOT EXISTS idx_assessment_answer_drafts_question_id
    ON assessment_answer_drafts (question_id);

-- Status-leading index for dashboard enrollment counts.
CREATE INDEX IF NOT EXISTS idx_enrollments_status
    ON enrollments (status);

-- Partial index for open/upcoming training schedule lookups in catalog and dashboard.
CREATE INDEX IF NOT EXISTS idx_training_schedules_open_course_ends
    ON training_schedules (course_id, ends_at)
    WHERE status IN ('scheduled', 'ongoing');

-- +goose Down
DROP INDEX IF EXISTS idx_training_schedules_open_course_ends;
DROP INDEX IF EXISTS idx_enrollments_status;
DROP INDEX IF EXISTS idx_assessment_answer_drafts_question_id;
DROP INDEX IF EXISTS idx_assessment_answers_question_id;
DROP INDEX IF EXISTS idx_lesson_progress_lesson_id;
DROP INDEX IF EXISTS idx_assessment_attempts_expiry;
