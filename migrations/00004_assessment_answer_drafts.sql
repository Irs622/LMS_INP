-- +goose Up
-- Autosaved (ungraded) answers for an in-progress assessment attempt. Drafts
-- are deliberately separate from assessment_answers, which only ever holds
-- server-graded answers of a submitted attempt, so a draft can never leak a
-- grade or answer key. Drafts are deleted when the attempt is submitted;
-- attempts cascade-delete their drafts.
CREATE TABLE assessment_answer_drafts (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    attempt_id BIGINT NOT NULL REFERENCES assessment_attempts(id) ON DELETE CASCADE,
    question_id BIGINT NOT NULL REFERENCES questions(id) ON DELETE RESTRICT,
    selected_option_id BIGINT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_assessment_answer_drafts_attempt_question UNIQUE (attempt_id, question_id),
    CONSTRAINT fk_assessment_answer_drafts_option_question FOREIGN KEY (selected_option_id, question_id)
        REFERENCES question_options(id, question_id) ON DELETE RESTRICT
);

-- +goose Down
-- Destructive-down guard: refuses while unrecoverable data exists unless
-- the operator acknowledged this exact migration in system_settings
-- (allow_destructive_migration_down='00004'); the ack row is consumed.
-- +goose StatementBegin
DO $$
BEGIN
    IF (EXISTS (SELECT 1 FROM assessment_answer_drafts))
       AND NOT EXISTS (SELECT 1 FROM system_settings
                       WHERE key = 'allow_destructive_migration_down' AND value = '00004') THEN
        RAISE EXCEPTION 'refusing down 00004: autosaved assessment drafts would be destroyed. Acknowledge via system_settings allow_destructive_migration_down=00004 (row is consumed), or roll forward / restore a backup instead.';
    END IF;
    DELETE FROM system_settings
    WHERE key = 'allow_destructive_migration_down' AND value = '00004';
END $$;
-- +goose StatementEnd

DROP TABLE IF EXISTS assessment_answer_drafts;
