-- +goose Up
-- Space security and Project key groups (misty/docs/plans/projects-redesign.md, step 2).
-- A device is trusted for Projects only once confirmed: by a certificate an already confirmed device of the same
-- account signed, by the account's recovery key, or, for an account's very first device, by itself. Each Project's
-- members' confirmed devices form its MLS group; the server is only the delivery service: it keeps single-use key
-- packages, orders commits by epoch and relays welcomes and the sealed history of earlier epochs, none of which it
-- can read. Joining a shared Space may need an admin's approval, a Space may require a second factor, and every
-- invite, join, removal and membership change is written to an audit log its owner and moderators read.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE account_devices
    ADD COLUMN certificate bytea CHECK (certificate IS NULL OR octet_length(certificate) <= 4096),
    ADD COLUMN certificate_signature bytea CHECK (certificate_signature IS NULL OR octet_length(certificate_signature) = 64),
    ADD COLUMN confirmed_by text NOT NULL DEFAULT '' CHECK (char_length(confirmed_by) <= 128);

CREATE TABLE account_recovery_keys (
    user_id text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    signing_key bytea NOT NULL CHECK (octet_length(signing_key) = 32),
    sealing_key bytea NOT NULL CHECK (octet_length(sealing_key) = 32),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE account_sealed_project_keys (
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) <= 1024),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, project_id, epoch)
);

CREATE TABLE device_key_packages (
    id bigserial PRIMARY KEY,
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_id text NOT NULL,
    package bytea NOT NULL CHECK (octet_length(package) BETWEEN 1 AND 16384),
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (user_id, device_id) REFERENCES account_devices(user_id, device_id) ON DELETE CASCADE
);
CREATE INDEX device_key_packages_device ON device_key_packages(user_id, device_id, id);

CREATE TABLE project_mls_messages (
    id bigserial PRIMARY KEY,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('commit', 'welcome')),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sender_user_id text NOT NULL,
    sender_device_id text NOT NULL,
    recipient_user_id text,
    recipient_device_id text,
    payload bytea NOT NULL CHECK (octet_length(payload) BETWEEN 1 AND 1048576),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX project_mls_messages_project ON project_mls_messages(project_id, id);
CREATE INDEX project_mls_messages_recipient ON project_mls_messages(recipient_user_id, recipient_device_id, id) WHERE kind = 'welcome';

CREATE TABLE project_epoch_history (
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    epoch bigint NOT NULL CHECK (epoch >= 1),
    sealed bytea NOT NULL CHECK (octet_length(sealed) <= 1024),
    PRIMARY KEY (project_id, epoch)
);

ALTER TABLE project_key_state ADD COLUMN genesis_user_id text NOT NULL DEFAULT '';
ALTER TABLE project_key_state ADD COLUMN genesis_device_id text NOT NULL DEFAULT '';

ALTER TABLE spaces ADD COLUMN approve_joins boolean NOT NULL DEFAULT false;
ALTER TABLE spaces ADD COLUMN require_second_factor boolean NOT NULL DEFAULT false;

CREATE TABLE space_join_requests (
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    invited_by_user_id text REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (space_id, user_id)
);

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

CREATE TABLE account_second_factors (
    user_id text PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    totp_sealed bytea NOT NULL CHECK (octet_length(totp_sealed) <= 512),
    confirmed_at timestamptz,
    last_step bigint NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE account_backup_codes (
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash text NOT NULL CHECK (code_hash ~ '^[0-9a-f]{64}$'),
    used_at timestamptz,
    PRIMARY KEY (user_id, code_hash)
);

CREATE TABLE second_factor_challenges (
    id_hash text PRIMARY KEY CHECK (id_hash ~ '^[0-9a-f]{64}$'),
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    attempts integer NOT NULL DEFAULT 0,
    expires_at timestamptz NOT NULL
);
CREATE INDEX second_factor_challenges_user ON second_factor_challenges(user_id);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_rotate_projects_of(member_user_id text, only_space_id text) RETURNS void
LANGUAGE sql AS $$
    UPDATE project_key_state k SET min_epoch = k.epoch + 1, rotation_pending = true, updated_at = now()
    FROM project_members m
    WHERE m.project_id = k.project_id AND m.user_id = member_user_id
      AND (only_space_id IS NULL OR m.space_id = only_space_id)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_space_member_left() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM misty_rotate_projects_of(OLD.user_id, OLD.space_id);
    DELETE FROM project_members WHERE space_id = OLD.space_id AND user_id = OLD.user_id;
    UPDATE project_members pm SET role = 'admin'
    FROM (SELECT DISTINCT ON (m.project_id) m.project_id, m.user_id FROM project_members m
          WHERE m.space_id = OLD.space_id AND NOT EXISTS (
              SELECT 1 FROM project_members a WHERE a.project_id = m.project_id AND a.role = 'admin')
          ORDER BY m.project_id, m.created_at, m.user_id) heir
    WHERE pm.project_id = heir.project_id AND pm.user_id = heir.user_id;
    DELETE FROM space_join_requests WHERE space_id = OLD.space_id AND user_id = OLD.user_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER space_members_left_projects AFTER DELETE ON space_members
    FOR EACH ROW EXECUTE FUNCTION misty_space_member_left();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_project_member_removed() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE project_key_state SET min_epoch = epoch + 1, rotation_pending = true, updated_at = now()
    WHERE project_id = OLD.project_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER project_members_removed AFTER DELETE ON project_members
    FOR EACH ROW EXECUTE FUNCTION misty_project_member_removed();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_device_removed() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.confirmed_at IS NOT NULL THEN
        PERFORM misty_rotate_projects_of(OLD.user_id, NULL);
    END IF;
    RETURN OLD;
END $$;
-- +goose StatementEnd
CREATE TRIGGER account_devices_removed AFTER DELETE ON account_devices
    FOR EACH ROW EXECUTE FUNCTION misty_device_removed();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION misty_device_rekeyed() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.endpoint_id IS DISTINCT FROM OLD.endpoint_id THEN
        IF OLD.confirmed_at IS NOT NULL THEN
            PERFORM misty_rotate_projects_of(OLD.user_id, NULL);
        END IF;
        NEW.confirmed_at := NULL;
        NEW.certificate := NULL;
        NEW.certificate_signature := NULL;
        NEW.confirmed_by := '';
        DELETE FROM device_key_packages WHERE user_id = OLD.user_id AND device_id = OLD.device_id;
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER account_devices_rekeyed BEFORE UPDATE ON account_devices
    FOR EACH ROW EXECUTE FUNCTION misty_device_rekeyed();

-- +goose StatementBegin
DO $$
DECLARE name text;
BEGIN
    FOREACH name IN ARRAY ARRAY['account_recovery_keys', 'account_sealed_project_keys', 'device_key_packages',
        'project_mls_messages', 'project_epoch_history', 'space_join_requests', 'space_audit_log',
        'account_second_factors', 'account_backup_codes', 'second_factor_challenges'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', name);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', name);
        EXECUTE format('CREATE POLICY %I ON %I USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service())',
            name || '_service', name);
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO misty_app', name);
            IF name IN ('device_key_packages', 'project_mls_messages', 'space_audit_log') THEN
                EXECUTE format('GRANT USAGE ON SEQUENCE %I TO misty_app', name || '_id_seq');
            END IF;
        END IF;
    END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TRIGGER IF EXISTS project_members_removed ON project_members;
DROP TRIGGER IF EXISTS account_devices_rekeyed ON account_devices;
DROP TRIGGER IF EXISTS account_devices_removed ON account_devices;
DROP TRIGGER IF EXISTS space_members_left_projects ON space_members;
DROP FUNCTION IF EXISTS misty_project_member_removed(), misty_device_rekeyed(), misty_device_removed(), misty_space_member_left(),
    misty_rotate_projects_of(text, text);
DROP TABLE IF EXISTS second_factor_challenges, account_backup_codes, account_second_factors, space_audit_log,
    space_join_requests, project_epoch_history, project_mls_messages, device_key_packages,
    account_sealed_project_keys, account_recovery_keys;
ALTER TABLE spaces DROP COLUMN IF EXISTS approve_joins, DROP COLUMN IF EXISTS require_second_factor;
ALTER TABLE project_key_state DROP COLUMN IF EXISTS genesis_user_id, DROP COLUMN IF EXISTS genesis_device_id;
ALTER TABLE account_devices DROP COLUMN IF EXISTS certificate, DROP COLUMN IF EXISTS certificate_signature,
    DROP COLUMN IF EXISTS confirmed_by;
