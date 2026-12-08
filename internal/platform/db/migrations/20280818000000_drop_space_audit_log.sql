-- +goose Up
-- A Space keeps no audit log: nothing writes or reads it any more.
SELECT set_config('app.rls_mode', 'service', true);

DROP TABLE IF EXISTS space_audit_log;

-- +goose Down
-- The table comes back empty; the old entries are not restored.
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE space_audit_log (
    id bigserial PRIMARY KEY,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    actor_user_id text,
    action text NOT NULL CHECK (char_length(action) BETWEEN 1 AND 64),
    subject_user_id text,
    subject_id text NOT NULL DEFAULT '' CHECK (char_length(subject_id) <= 128),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX space_audit_log_space ON space_audit_log(space_id, id DESC);

ALTER TABLE space_audit_log ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_audit_log FORCE ROW LEVEL SECURITY;
CREATE POLICY space_audit_log_service ON space_audit_log
    USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_audit_log TO misty_app;
        GRANT USAGE ON SEQUENCE space_audit_log_id_seq TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd
