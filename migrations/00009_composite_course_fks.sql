-- +goose Up
-- Composite FKs so cross-course references are impossible at the DB level,
-- not just in service validation. If legacy data already violates these,
-- the migration fails loudly instead of deleting data; fix the rows first
-- (check: assessments joined to modules of another course, attempts whose
-- enrollment course differs from the assessment course, attendances whose
-- enrollment course differs from the schedule course).
ALTER TABLE course_modules ADD CONSTRAINT uq_course_modules_id_course UNIQUE (id, course_id);
ALTER TABLE assessments DROP CONSTRAINT assessments_module_id_fkey;
ALTER TABLE assessments ADD CONSTRAINT fk_assessments_module_course
    FOREIGN KEY (module_id, course_id) REFERENCES course_modules (id, course_id)
    ON DELETE SET NULL (module_id);

ALTER TABLE assessments ADD CONSTRAINT uq_assessments_id_course UNIQUE (id, course_id);
ALTER TABLE enrollments ADD CONSTRAINT uq_enrollments_id_course UNIQUE (id, course_id);
-- training_schedules already has UNIQUE (id, course_id) from 00001.

ALTER TABLE assessment_attempts ADD COLUMN course_id BIGINT;
UPDATE assessment_attempts aa SET course_id = a.course_id
FROM assessments a WHERE a.id = aa.assessment_id;
ALTER TABLE assessment_attempts ALTER COLUMN course_id SET NOT NULL;
ALTER TABLE assessment_attempts ADD CONSTRAINT fk_attempts_assessment_course
    FOREIGN KEY (assessment_id, course_id) REFERENCES assessments (id, course_id) ON DELETE RESTRICT;
ALTER TABLE assessment_attempts ADD CONSTRAINT fk_attempts_enrollment_course
    FOREIGN KEY (enrollment_id, course_id) REFERENCES enrollments (id, course_id) ON DELETE CASCADE;

ALTER TABLE schedule_attendances ADD COLUMN course_id BIGINT;
UPDATE schedule_attendances sa SET course_id = ts.course_id
FROM training_schedules ts WHERE ts.id = sa.schedule_id;
ALTER TABLE schedule_attendances ALTER COLUMN course_id SET NOT NULL;
ALTER TABLE schedule_attendances ADD CONSTRAINT fk_attendances_schedule_course
    FOREIGN KEY (schedule_id, course_id) REFERENCES training_schedules (id, course_id) ON DELETE RESTRICT;
ALTER TABLE schedule_attendances ADD CONSTRAINT fk_attendances_enrollment_course
    FOREIGN KEY (enrollment_id, course_id) REFERENCES enrollments (id, course_id) ON DELETE CASCADE;

-- +goose Down
-- Reversible: composite FKs are replaced by the original single-column FK.
-- Data valid under the composite FKs is valid under the weaker FK, so this
-- cannot fail on existing rows; cross-course integrity is then enforced by
-- the application only (the pre-00009 state).
ALTER TABLE schedule_attendances DROP CONSTRAINT fk_attendances_enrollment_course;
ALTER TABLE schedule_attendances DROP CONSTRAINT fk_attendances_schedule_course;
ALTER TABLE schedule_attendances DROP COLUMN course_id;
ALTER TABLE assessment_attempts DROP CONSTRAINT fk_attempts_enrollment_course;
ALTER TABLE assessment_attempts DROP CONSTRAINT fk_attempts_assessment_course;
ALTER TABLE assessment_attempts DROP COLUMN course_id;
ALTER TABLE enrollments DROP CONSTRAINT uq_enrollments_id_course;
ALTER TABLE assessments DROP CONSTRAINT uq_assessments_id_course;
ALTER TABLE assessments DROP CONSTRAINT fk_assessments_module_course;
ALTER TABLE assessments ADD CONSTRAINT assessments_module_id_fkey
    FOREIGN KEY (module_id) REFERENCES course_modules (id) ON DELETE SET NULL;
ALTER TABLE course_modules DROP CONSTRAINT uq_course_modules_id_course;
