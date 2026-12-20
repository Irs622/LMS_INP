-- +goose Up
-- +goose StatementBegin

-- 1. users
CREATE TABLE users (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    full_name TEXT NOT NULL,
    category TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'inactive',
    organization_name TEXT NOT NULL DEFAULT '',
    phone TEXT NOT NULL DEFAULT '',
    must_change_password BOOLEAN NOT NULL DEFAULT FALSE,
    created_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_users_email_normalized CHECK (email = LOWER(BTRIM(email)) AND email <> ''),
    CONSTRAINT chk_users_full_name_nonempty CHECK (BTRIM(full_name) <> ''),
    CONSTRAINT chk_users_category CHECK (category IN ('internal', 'external')),
    CONSTRAINT chk_users_status CHECK (status IN ('active', 'inactive', 'suspended'))
);

CREATE INDEX idx_users_status_category ON users (status, category);

-- 2. sessions
CREATE TABLE sessions (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT NOT NULL UNIQUE,
    csrf_token TEXT NOT NULL,
    ip_address TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_sessions_token_hash_nonempty CHECK (BTRIM(token_hash) <> ''),
    CONSTRAINT chk_sessions_csrf_token_nonempty CHECK (BTRIM(csrf_token) <> '')
);

CREATE INDEX idx_sessions_user_active ON sessions (user_id) WHERE revoked_at IS NULL;
CREATE INDEX idx_sessions_expires_at ON sessions (expires_at);

-- 3. roles
CREATE TABLE roles (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    code TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_roles_code CHECK (code IN ('super_admin', 'learning_admin', 'instructor', 'learner')),
    CONSTRAINT chk_roles_name_nonempty CHECK (BTRIM(name) <> '')
);

-- 4. user_roles
CREATE TABLE user_roles (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role_id BIGINT NOT NULL REFERENCES roles(id) ON DELETE RESTRICT,
    assigned_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    assigned_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, role_id)
);

CREATE INDEX idx_user_roles_role_id ON user_roles (role_id);

-- 5. registration_requests
CREATE TABLE registration_requests (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    status TEXT NOT NULL DEFAULT 'pending',
    applicant_notes TEXT NOT NULL DEFAULT '',
    reviewed_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at TIMESTAMPTZ NULL,
    review_notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_registration_requests_status CHECK (status IN ('pending', 'approved', 'rejected')),
    CONSTRAINT chk_registration_requests_review_state CHECK (
        (status = 'pending' AND reviewed_at IS NULL) OR
        (status IN ('approved', 'rejected') AND reviewed_at IS NOT NULL)
    )
);

CREATE UNIQUE INDEX uq_registration_requests_one_pending_per_user
    ON registration_requests (user_id)
    WHERE status = 'pending';

CREATE INDEX idx_registration_requests_status_created
    ON registration_requests (status, created_at DESC);

-- 6. courses
CREATE TABLE courses (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    code TEXT NOT NULL UNIQUE,
    slug TEXT NOT NULL UNIQUE,
    title TEXT NOT NULL,
    summary TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    thumbnail_storage_key TEXT NULL,
    status TEXT NOT NULL DEFAULT 'draft',
    audience TEXT NOT NULL DEFAULT 'all',
    enrollment_mode TEXT NOT NULL DEFAULT 'admin_only',
    require_mandatory_lessons BOOLEAN NOT NULL DEFAULT TRUE,
    require_assessments BOOLEAN NOT NULL DEFAULT TRUE,
    min_assessment_score NUMERIC(5,2) NULL,
    require_attendance BOOLEAN NOT NULL DEFAULT FALSE,
    created_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_courses_code_nonempty CHECK (BTRIM(code) <> ''),
    CONSTRAINT chk_courses_slug_normalized CHECK (slug = LOWER(BTRIM(slug)) AND slug <> ''),
    CONSTRAINT chk_courses_title_nonempty CHECK (BTRIM(title) <> ''),
    CONSTRAINT chk_courses_status CHECK (status IN ('draft', 'published', 'archived')),
    CONSTRAINT chk_courses_audience CHECK (audience IN ('all', 'internal_only')),
    CONSTRAINT chk_courses_enrollment_mode CHECK (enrollment_mode IN ('admin_only', 'self_enroll')),
    CONSTRAINT chk_courses_min_assessment_score CHECK (
        min_assessment_score IS NULL OR (min_assessment_score >= 0 AND min_assessment_score <= 100)
    )
);

CREATE INDEX idx_courses_status_audience ON courses (status, audience);

-- 7. course_instructors
CREATE TABLE course_instructors (
    course_id BIGINT NOT NULL REFERENCES courses(id) ON DELETE CASCADE,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    assigned_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    assigned_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (course_id, user_id)
);

CREATE INDEX idx_course_instructors_user_id ON course_instructors (user_id);

-- 8. course_modules
CREATE TABLE course_modules (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    course_id BIGINT NOT NULL REFERENCES courses(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    sort_order INT NOT NULL,
    is_published BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_course_modules_title_nonempty CHECK (BTRIM(title) <> ''),
    CONSTRAINT chk_course_modules_sort_order CHECK (sort_order > 0)
);

CREATE INDEX idx_course_modules_course_sort ON course_modules (course_id, sort_order);

-- 9. lessons
CREATE TABLE lessons (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    module_id BIGINT NOT NULL REFERENCES course_modules(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    content_type TEXT NOT NULL,
    body_markdown TEXT NOT NULL DEFAULT '',
    video_url TEXT NOT NULL DEFAULT '',
    external_url TEXT NOT NULL DEFAULT '',
    sort_order INT NOT NULL,
    is_mandatory BOOLEAN NOT NULL DEFAULT TRUE,
    is_published BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_lessons_title_nonempty CHECK (BTRIM(title) <> ''),
    CONSTRAINT chk_lessons_content_type CHECK (content_type IN ('article', 'video_embed', 'document', 'link', 'mixed')),
    CONSTRAINT chk_lessons_sort_order CHECK (sort_order > 0)
);

CREATE INDEX idx_lessons_module_sort ON lessons (module_id, sort_order);

-- 10. lesson_materials
CREATE TABLE lesson_materials (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    lesson_id BIGINT NOT NULL REFERENCES lessons(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    original_filename TEXT NOT NULL,
    storage_key TEXT NOT NULL UNIQUE,
    mime_type TEXT NOT NULL,
    size_bytes BIGINT NOT NULL,
    uploaded_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_lesson_materials_title_nonempty CHECK (BTRIM(title) <> ''),
    CONSTRAINT chk_lesson_materials_size_positive CHECK (size_bytes > 0)
);

CREATE INDEX idx_lesson_materials_lesson_id ON lesson_materials (lesson_id);

-- 11. training_schedules
CREATE TABLE training_schedules (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    course_id BIGINT NOT NULL REFERENCES courses(id) ON DELETE RESTRICT,
    instructor_id BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    title TEXT NOT NULL,
    delivery_mode TEXT NOT NULL,
    location_or_link TEXT NOT NULL DEFAULT '',
    starts_at TIMESTAMPTZ NOT NULL,
    ends_at TIMESTAMPTZ NOT NULL,
    capacity INT NULL,
    status TEXT NOT NULL DEFAULT 'scheduled',
    created_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_training_schedules_id_course UNIQUE (id, course_id),
    CONSTRAINT chk_training_schedules_title_nonempty CHECK (BTRIM(title) <> ''),
    CONSTRAINT chk_training_schedules_delivery_mode CHECK (delivery_mode IN ('online', 'onsite', 'hybrid')),
    CONSTRAINT chk_training_schedules_time_range CHECK (ends_at > starts_at),
    CONSTRAINT chk_training_schedules_capacity CHECK (capacity IS NULL OR capacity > 0),
    CONSTRAINT chk_training_schedules_status CHECK (status IN ('scheduled', 'ongoing', 'completed', 'cancelled'))
);

CREATE INDEX idx_training_schedules_course_starts ON training_schedules (course_id, starts_at);

-- 12. enrollments
CREATE TABLE enrollments (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    course_id BIGINT NOT NULL REFERENCES courses(id) ON DELETE RESTRICT,
    schedule_id BIGINT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    enrolled_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    enrolled_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    completed_at TIMESTAMPTZ NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_enrollments_user_course UNIQUE (user_id, course_id),
    CONSTRAINT fk_enrollments_schedule_course FOREIGN KEY (schedule_id, course_id)
        REFERENCES training_schedules(id, course_id) ON DELETE RESTRICT,
    CONSTRAINT chk_enrollments_status CHECK (status IN ('active', 'completed', 'dropped')),
    CONSTRAINT chk_enrollments_completed_state CHECK (
        (status = 'completed' AND completed_at IS NOT NULL) OR
        (status IN ('active', 'dropped') AND completed_at IS NULL)
    )
);

CREATE INDEX idx_enrollments_course_status ON enrollments (course_id, status);
CREATE INDEX idx_enrollments_schedule_id ON enrollments (schedule_id) WHERE schedule_id IS NOT NULL;

-- 13. lesson_progress
CREATE TABLE lesson_progress (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    enrollment_id BIGINT NOT NULL REFERENCES enrollments(id) ON DELETE CASCADE,
    lesson_id BIGINT NOT NULL REFERENCES lessons(id) ON DELETE RESTRICT,
    status TEXT NOT NULL DEFAULT 'not_started',
    completed_at TIMESTAMPTZ NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_lesson_progress_enrollment_lesson UNIQUE (enrollment_id, lesson_id),
    CONSTRAINT chk_lesson_progress_status CHECK (status IN ('not_started', 'in_progress', 'completed')),
    CONSTRAINT chk_lesson_progress_completed_state CHECK (
        (status = 'completed' AND completed_at IS NOT NULL) OR
        (status IN ('not_started', 'in_progress') AND completed_at IS NULL)
    )
);

CREATE INDEX idx_lesson_progress_enrollment_status ON lesson_progress (enrollment_id, status);

-- 14. schedule_attendances
CREATE TABLE schedule_attendances (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    schedule_id BIGINT NOT NULL REFERENCES training_schedules(id) ON DELETE RESTRICT,
    enrollment_id BIGINT NOT NULL REFERENCES enrollments(id) ON DELETE CASCADE,
    status TEXT NOT NULL,
    notes TEXT NOT NULL DEFAULT '',
    marked_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    marked_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_schedule_attendances_schedule_enrollment UNIQUE (schedule_id, enrollment_id),
    CONSTRAINT chk_schedule_attendances_status CHECK (status IN ('present', 'absent', 'excused'))
);

CREATE INDEX idx_schedule_attendances_enrollment_status ON schedule_attendances (enrollment_id, status);

-- 15. assessments
CREATE TABLE assessments (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    course_id BIGINT NOT NULL REFERENCES courses(id) ON DELETE RESTRICT,
    module_id BIGINT NULL REFERENCES course_modules(id) ON DELETE SET NULL,
    title TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    is_required BOOLEAN NOT NULL DEFAULT TRUE,
    time_limit_minutes INT NOT NULL,
    max_attempts INT NOT NULL DEFAULT 3,
    passing_score NUMERIC(5,2) NOT NULL DEFAULT 70.00,
    is_published BOOLEAN NOT NULL DEFAULT FALSE,
    created_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_assessments_title_nonempty CHECK (BTRIM(title) <> ''),
    CONSTRAINT chk_assessments_time_limit_positive CHECK (time_limit_minutes > 0),
    CONSTRAINT chk_assessments_max_attempts_positive CHECK (max_attempts > 0),
    CONSTRAINT chk_assessments_passing_score CHECK (passing_score >= 0 AND passing_score <= 100)
);

CREATE INDEX idx_assessments_course_published ON assessments (course_id, is_published);

-- 16. questions
CREATE TABLE questions (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    assessment_id BIGINT NOT NULL REFERENCES assessments(id) ON DELETE CASCADE,
    question_type TEXT NOT NULL,
    prompt TEXT NOT NULL,
    points NUMERIC(6,2) NOT NULL DEFAULT 1.00,
    sort_order INT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_questions_type CHECK (question_type IN ('single_choice', 'true_false')),
    CONSTRAINT chk_questions_prompt_nonempty CHECK (BTRIM(prompt) <> ''),
    CONSTRAINT chk_questions_points_positive CHECK (points > 0),
    CONSTRAINT chk_questions_sort_order CHECK (sort_order > 0)
);

CREATE INDEX idx_questions_assessment_sort ON questions (assessment_id, sort_order);

-- 17. question_options
CREATE TABLE question_options (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    question_id BIGINT NOT NULL REFERENCES questions(id) ON DELETE CASCADE,
    option_text TEXT NOT NULL,
    is_correct BOOLEAN NOT NULL DEFAULT FALSE,
    sort_order INT NOT NULL,
    CONSTRAINT uq_question_options_id_question UNIQUE (id, question_id),
    CONSTRAINT chk_question_options_text_nonempty CHECK (BTRIM(option_text) <> ''),
    CONSTRAINT chk_question_options_sort_order CHECK (sort_order > 0)
);

CREATE UNIQUE INDEX uq_question_options_one_correct_per_question
    ON question_options (question_id)
    WHERE is_correct = TRUE;

CREATE INDEX idx_question_options_question_sort ON question_options (question_id, sort_order);

-- 18. assessment_attempts
CREATE TABLE assessment_attempts (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    assessment_id BIGINT NOT NULL REFERENCES assessments(id) ON DELETE RESTRICT,
    enrollment_id BIGINT NOT NULL REFERENCES enrollments(id) ON DELETE CASCADE,
    attempt_number INT NOT NULL,
    status TEXT NOT NULL DEFAULT 'in_progress',
    score NUMERIC(8,2) NULL,
    max_score NUMERIC(8,2) NULL,
    percentage NUMERIC(5,2) NULL,
    passed BOOLEAN NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    submitted_at TIMESTAMPTZ NULL,
    CONSTRAINT uq_assessment_attempts_number UNIQUE (assessment_id, enrollment_id, attempt_number),
    CONSTRAINT chk_assessment_attempts_number_positive CHECK (attempt_number > 0),
    CONSTRAINT chk_assessment_attempts_status CHECK (status IN ('in_progress', 'submitted', 'expired')),
    CONSTRAINT chk_assessment_attempts_percentage CHECK (
        percentage IS NULL OR (percentage >= 0 AND percentage <= 100)
    ),
    CONSTRAINT chk_assessment_attempts_expires_after_start CHECK (expires_at > started_at),
    CONSTRAINT chk_assessment_attempts_submitted_fields CHECK (
        (status = 'submitted' AND submitted_at IS NOT NULL AND score IS NOT NULL AND max_score IS NOT NULL AND percentage IS NOT NULL AND passed IS NOT NULL) OR
        (status IN ('in_progress', 'expired'))
    )
);

CREATE UNIQUE INDEX uq_assessment_attempts_one_in_progress
    ON assessment_attempts (assessment_id, enrollment_id)
    WHERE status = 'in_progress';

CREATE INDEX idx_assessment_attempts_enrollment
    ON assessment_attempts (enrollment_id, assessment_id, attempt_number);

-- 19. assessment_answers
CREATE TABLE assessment_answers (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    attempt_id BIGINT NOT NULL REFERENCES assessment_attempts(id) ON DELETE CASCADE,
    question_id BIGINT NOT NULL REFERENCES questions(id) ON DELETE RESTRICT,
    selected_option_id BIGINT NOT NULL,
    is_correct BOOLEAN NOT NULL,
    points_awarded NUMERIC(6,2) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_assessment_answers_attempt_question UNIQUE (attempt_id, question_id),
    CONSTRAINT fk_assessment_answers_option_question FOREIGN KEY (selected_option_id, question_id)
        REFERENCES question_options(id, question_id) ON DELETE RESTRICT,
    CONSTRAINT chk_assessment_answers_points_nonnegative CHECK (points_awarded >= 0)
);

-- 20. certificate_sequences
CREATE TABLE certificate_sequences (
    year INT PRIMARY KEY,
    last_number INT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_certificate_sequences_year CHECK (year >= 2024 AND year <= 2100),
    CONSTRAINT chk_certificate_sequences_last_number CHECK (last_number >= 0)
);

-- 21. certificates
CREATE TABLE certificates (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    enrollment_id BIGINT NOT NULL UNIQUE REFERENCES enrollments(id) ON DELETE RESTRICT,
    certificate_number TEXT NOT NULL UNIQUE,
    verification_token TEXT NOT NULL UNIQUE,
    recipient_name_snapshot TEXT NOT NULL,
    recipient_org_snapshot TEXT NOT NULL DEFAULT '',
    course_title_snapshot TEXT NOT NULL,
    signatory_name_snapshot TEXT NOT NULL,
    signatory_title_snapshot TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    pdf_status TEXT NOT NULL DEFAULT 'pending',
    pdf_storage_key TEXT NULL,
    pdf_error TEXT NOT NULL DEFAULT '',
    issued_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    issued_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    revoked_at TIMESTAMPTZ NULL,
    revoked_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    revocation_reason TEXT NOT NULL DEFAULT '',
    CONSTRAINT chk_certificates_number_nonempty CHECK (BTRIM(certificate_number) <> ''),
    CONSTRAINT chk_certificates_token_length CHECK (LENGTH(verification_token) >= 32),
    CONSTRAINT chk_certificates_status CHECK (status IN ('active', 'revoked')),
    CONSTRAINT chk_certificates_pdf_status CHECK (pdf_status IN ('pending', 'generated', 'failed')),
    CONSTRAINT chk_certificates_revocation_state CHECK (
        (status = 'active' AND revoked_at IS NULL) OR
        (status = 'revoked' AND revoked_at IS NOT NULL AND BTRIM(revocation_reason) <> '')
    ),
    CONSTRAINT chk_certificates_pdf_key_state CHECK (
        (pdf_status = 'generated' AND pdf_storage_key IS NOT NULL AND BTRIM(pdf_storage_key) <> '') OR
        (pdf_status IN ('pending', 'failed'))
    )
);

CREATE INDEX idx_certificates_pdf_retry ON certificates (pdf_status, issued_at) WHERE pdf_status = 'failed';
CREATE INDEX idx_certificates_status_issued ON certificates (status, issued_at DESC);

-- 22. audit_logs
CREATE TABLE audit_logs (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    actor_user_id BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    action TEXT NOT NULL,
    entity_type TEXT NOT NULL,
    entity_id BIGINT NULL,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    ip_address TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_audit_logs_action_nonempty CHECK (BTRIM(action) <> ''),
    CONSTRAINT chk_audit_logs_entity_type_nonempty CHECK (BTRIM(entity_type) <> '')
);

CREATE INDEX idx_audit_logs_created_at ON audit_logs (created_at DESC);
CREATE INDEX idx_audit_logs_actor ON audit_logs (actor_user_id, created_at DESC);
CREATE INDEX idx_audit_logs_entity ON audit_logs (entity_type, entity_id, created_at DESC);

-- 23. system_settings
CREATE TABLE system_settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    updated_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_system_settings_key_nonempty CHECK (BTRIM(key) <> '')
);

-- +goose StatementEnd

-- +goose Down
-- Destructive-down guard: this Down destroys data that cannot be
-- reconstructed. It refuses to run while such data exists unless the
-- operator has explicitly acknowledged the loss for THIS migration:
--   INSERT INTO system_settings (key, value, description)
--   VALUES ('allow_destructive_migration_down', '00001', 'operator ack')
--   ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;
-- The acknowledgement row is consumed (deleted) by the Down. Prefer
-- rolling forward or restoring a verified backup over crossing this.
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM system_settings
                   WHERE key = 'allow_destructive_migration_down' AND value = '00001') THEN
        RAISE EXCEPTION 'refusing down 00001: drops all 23 LMS tables and all data. Restore a backup instead, or acknowledge via system_settings allow_destructive_migration_down=00001';
    END IF;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin

DROP TABLE IF EXISTS system_settings;
DROP TABLE IF EXISTS audit_logs;
DROP TABLE IF EXISTS certificates;
DROP TABLE IF EXISTS certificate_sequences;
DROP TABLE IF EXISTS assessment_answers;
DROP TABLE IF EXISTS assessment_attempts;
DROP TABLE IF EXISTS question_options;
DROP TABLE IF EXISTS questions;
DROP TABLE IF EXISTS assessments;
DROP TABLE IF EXISTS schedule_attendances;
DROP TABLE IF EXISTS lesson_progress;
DROP TABLE IF EXISTS enrollments;
DROP TABLE IF EXISTS training_schedules;
DROP TABLE IF EXISTS lesson_materials;
DROP TABLE IF EXISTS lessons;
DROP TABLE IF EXISTS course_modules;
DROP TABLE IF EXISTS course_instructors;
DROP TABLE IF EXISTS courses;
DROP TABLE IF EXISTS registration_requests;
DROP TABLE IF EXISTS user_roles;
DROP TABLE IF EXISTS roles;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS users;

-- +goose StatementEnd
