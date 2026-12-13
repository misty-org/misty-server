-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_orchestrators
    ADD COLUMN IF NOT EXISTS appearance jsonb NOT NULL DEFAULT '{"eyes":"sparkle","mouth":"smile","color":"blue","accessory":"headphones"}'::jsonb,
    ADD COLUMN IF NOT EXISTS context_text text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS skills jsonb NOT NULL DEFAULT '["docs","sheets","slides","research","channels"]'::jsonb;

CREATE TABLE IF NOT EXISTS space_core_memories (
    id text PRIMARY KEY,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    title text NOT NULL,
    content text NOT NULL,
    category text NOT NULL DEFAULT 'general',
    created_by_user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS space_core_memories_space_idx
    ON space_core_memories(space_id, created_at DESC);

CREATE TABLE IF NOT EXISTS space_core_messages (
    id text PRIMARY KEY,
    space_id text NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    role text NOT NULL CHECK (role IN ('user', 'assistant')),
    sender_user_id text REFERENCES users(id) ON DELETE SET NULL,
    content text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS space_core_messages_space_idx
    ON space_core_messages(space_id, created_at ASC);

-- +goose StatementBegin
DO $$
DECLARE
    tbl text;
BEGIN
    FOREACH tbl IN ARRAY ARRAY['space_core_memories', 'space_core_messages'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', tbl);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', tbl);
        EXECUTE format('DROP POLICY IF EXISTS %I ON %I', tbl || '_service', tbl);
        EXECUTE format('CREATE POLICY %I ON %I USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service())',
            tbl || '_service', tbl);
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I TO misty_app', tbl);
        END IF;
    END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS space_core_messages;
DROP TABLE IF EXISTS space_core_memories;
ALTER TABLE space_orchestrators
    DROP COLUMN IF EXISTS skills,
    DROP COLUMN IF EXISTS context_text,
    DROP COLUMN IF EXISTS appearance;
