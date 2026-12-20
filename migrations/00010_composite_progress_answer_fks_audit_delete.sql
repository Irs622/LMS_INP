-- +goose Up
-- Composite FKs closing the remaining cross-course / cross-assessment
-- references at the DB level (continuing 00009), plus a DELETE guard so
-- audit_logs is append-only against DELETE as well as UPDATE (00008).
-- If legacy data already violates these, the migration fails loudly
-- instead of deleting data; fix the rows first (check: lesson_progress
-- whose lesson belongs to another course than the enrollment, answers /
-- drafts whose question belongs to another assessment than the attempt).

-- lessons gain their course so progress can bind (lesson, course).
ALTER TABLE lessons ADD COLUMN course_id BIGINT;
UPDATE lessons l SET course_id = cm.course_id
FROM course_modules cm WHERE cm.id = l.module_id;
ALTER TABLE lessons ALTER COLUMN course_id SET NOT NULL;
ALTER TABLE lessons DROP CONSTRAINT lessons_module_id_fkey;
ALTER TABLE lessons ADD CONSTRAINT fk_lessons_module_course
    FOREIGN KEY (module_id, course_id) REFERENCES course_modules (id, course_id)
    ON DELETE CASCADE;
ALTER TABLE lessons ADD CONSTRAINT uq_lessons_id_course UNIQUE (id, course_id);

-- lesson_progress: enrollment and lesson must share one course.
-- enrollments already has UNIQUE (id, course_id) from 00009.
ALTER TABLE lesson_progress ADD COLUMN course_id BIGINT;
UPDATE lesson_progress lp SET course_id = e.course_id
FROM enrollments e WHERE e.id = lp.enrollment_id;
ALTER TABLE lesson_progress ALTER COLUMN course_id SET NOT NULL;
ALTER TABLE lesson_progress DROP CONSTRAINT lesson_progress_enrollment_id_fkey;
ALTER TABLE lesson_progress DROP CONSTRAINT lesson_progress_lesson_id_fkey;
ALTER TABLE lesson_progress ADD CONSTRAINT fk_lesson_progress_enrollment_course
    FOREIGN KEY (enrollment_id, course_id) REFERENCES enrollments (id, course_id)
    ON DELETE CASCADE;
ALTER TABLE lesson_progress ADD CONSTRAINT fk_lesson_progress_lesson_course
    FOREIGN KEY (lesson_id, course_id) REFERENCES lessons (id, course_id)
    ON DELETE RESTRICT;

-- answers/drafts: attempt and question must share one assessment.
ALTER TABLE assessment_attempts ADD CONSTRAINT uq_attempts_id_assessment UNIQUE (id, assessment_id);
ALTER TABLE questions ADD CONSTRAINT uq_questions_id_assessment UNIQUE (id, assessment_id);

ALTER TABLE assessment_answers ADD COLUMN assessment_id BIGINT;
UPDATE assessment_answers aa SET assessment_id = at.assessment_id
FROM assessment_attempts at WHERE at.id = aa.attempt_id;
ALTER TABLE assessment_answers ALTER COLUMN assessment_id SET NOT NULL;
ALTER TABLE assessment_answers DROP CONSTRAINT assessment_answers_attempt_id_fkey;
ALTER TABLE assessment_answers DROP CONSTRAINT assessment_answers_question_id_fkey;
ALTER TABLE assessment_answers ADD CONSTRAINT fk_answers_attempt_assessment
    FOREIGN KEY (attempt_id, assessment_id) REFERENCES assessment_attempts (id, assessment_id)
    ON DELETE CASCADE;
ALTER TABLE assessment_answers ADD CONSTRAINT fk_answers_question_assessment
    FOREIGN KEY (question_id, assessment_id) REFERENCES questions (id, assessment_id)
    ON DELETE RESTRICT;

ALTER TABLE assessment_answer_drafts ADD COLUMN assessment_id BIGINT;
UPDATE assessment_answer_drafts ad SET assessment_id = at.assessment_id
FROM assessment_attempts at WHERE at.id = ad.attempt_id;
ALTER TABLE assessment_answer_drafts ALTER COLUMN assessment_id SET NOT NULL;
ALTER TABLE assessment_answer_drafts DROP CONSTRAINT assessment_answer_drafts_attempt_id_fkey;
ALTER TABLE assessment_answer_drafts DROP CONSTRAINT assessment_answer_drafts_question_id_fkey;
ALTER TABLE assessment_answer_drafts ADD CONSTRAINT fk_drafts_attempt_assessment
    FOREIGN KEY (attempt_id, assessment_id) REFERENCES assessment_attempts (id, assessment_id)
    ON DELETE CASCADE;
ALTER TABLE assessment_answer_drafts ADD CONSTRAINT fk_drafts_question_assessment
    FOREIGN KEY (question_id, assessment_id) REFERENCES questions (id, assessment_id)
    ON DELETE RESTRICT;

-- Audit append-only against DELETE. The only sanctioned mutation of an
-- existing audit row remains the FK-driven actor nullification on user
-- deletion (an UPDATE, allowed by the 00008 trigger); deleting the row
-- itself is refused for every role the application connects as. Table
-- DROP / pg_restore --clean are unaffected (DDL, not row DELETE).
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION audit_logs_block_delete() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'audit_logs is append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER trg_audit_logs_no_delete
BEFORE DELETE ON audit_logs
FOR EACH ROW EXECUTE FUNCTION audit_logs_block_delete();

-- +goose Down
-- Reversible: composite FKs are replaced by the original single-column
-- FKs and the audit DELETE guard is dropped. Data valid under the
-- composite FKs is valid under the weaker FKs, so this cannot fail on
-- existing rows; cross-course / cross-assessment integrity is then
-- enforced by the application only (the pre-00010 state), and audit
-- rows become deletable again.
DROP TRIGGER IF EXISTS trg_audit_logs_no_delete ON audit_logs;
DROP FUNCTION IF EXISTS audit_logs_block_delete();

ALTER TABLE assessment_answer_drafts DROP CONSTRAINT fk_drafts_question_assessment;
ALTER TABLE assessment_answer_drafts DROP CONSTRAINT fk_drafts_attempt_assessment;
ALTER TABLE assessment_answer_drafts DROP COLUMN assessment_id;
ALTER TABLE assessment_answer_drafts ADD CONSTRAINT assessment_answer_drafts_attempt_id_fkey
    FOREIGN KEY (attempt_id) REFERENCES assessment_attempts (id) ON DELETE CASCADE;
ALTER TABLE assessment_answer_drafts ADD CONSTRAINT assessment_answer_drafts_question_id_fkey
    FOREIGN KEY (question_id) REFERENCES questions (id) ON DELETE RESTRICT;

ALTER TABLE assessment_answers DROP CONSTRAINT fk_answers_question_assessment;
ALTER TABLE assessment_answers DROP CONSTRAINT fk_answers_attempt_assessment;
ALTER TABLE assessment_answers DROP COLUMN assessment_id;
ALTER TABLE assessment_answers ADD CONSTRAINT assessment_answers_attempt_id_fkey
    FOREIGN KEY (attempt_id) REFERENCES assessment_attempts (id) ON DELETE CASCADE;
ALTER TABLE assessment_answers ADD CONSTRAINT assessment_answers_question_id_fkey
    FOREIGN KEY (question_id) REFERENCES questions (id) ON DELETE RESTRICT;

ALTER TABLE questions DROP CONSTRAINT uq_questions_id_assessment;
ALTER TABLE assessment_attempts DROP CONSTRAINT uq_attempts_id_assessment;

ALTER TABLE lesson_progress DROP CONSTRAINT fk_lesson_progress_lesson_course;
ALTER TABLE lesson_progress DROP CONSTRAINT fk_lesson_progress_enrollment_course;
ALTER TABLE lesson_progress DROP COLUMN course_id;
ALTER TABLE lesson_progress ADD CONSTRAINT lesson_progress_enrollment_id_fkey
    FOREIGN KEY (enrollment_id) REFERENCES enrollments (id) ON DELETE CASCADE;
ALTER TABLE lesson_progress ADD CONSTRAINT lesson_progress_lesson_id_fkey
    FOREIGN KEY (lesson_id) REFERENCES lessons (id) ON DELETE RESTRICT;

ALTER TABLE lessons DROP CONSTRAINT uq_lessons_id_course;
ALTER TABLE lessons DROP CONSTRAINT fk_lessons_module_course;
ALTER TABLE lessons DROP COLUMN course_id;
ALTER TABLE lessons ADD CONSTRAINT lessons_module_id_fkey
    FOREIGN KEY (module_id) REFERENCES course_modules (id) ON DELETE CASCADE;
