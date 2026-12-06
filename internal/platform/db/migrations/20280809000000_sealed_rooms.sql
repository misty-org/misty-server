-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

CREATE TABLE collab_sealed_updates (
    id bigserial PRIMARY KEY,
    room_id text NOT NULL REFERENCES collab_rooms(id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 13 AND 1048576 AND substring(sealed FROM 1 FOR 4) = '\x4d535931'::bytea),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX collab_sealed_updates_room ON collab_sealed_updates(room_id, id);

CREATE TABLE collab_sealed_snapshots (
    room_id text PRIMARY KEY REFERENCES collab_rooms(id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES space_projects(id) ON DELETE CASCADE,
    covers_id bigint NOT NULL CHECK (covers_id >= 0),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 13 AND 8454144 AND substring(sealed FROM 1 FOR 4) = '\x4d535931'::bytea),
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- +goose StatementBegin
DO $$
DECLARE name text;
BEGIN
    FOREACH name IN ARRAY ARRAY['collab_sealed_updates', 'collab_sealed_snapshots'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', name);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', name);
        EXECUTE format('CREATE POLICY %I ON %I USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service())', name || '_service', name);
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO misty_app', name);
        END IF;
    END LOOP;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT USAGE ON SEQUENCE collab_sealed_updates_id_seq TO misty_app;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS collab_sealed_snapshots, collab_sealed_updates;
