-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

-- Space-recommended pinned extension bundles. Members review and consent locally;
-- bundles never auto-install or auto-enable on Space join.
CREATE TABLE space_extension_bundles (
    space_id TEXT PRIMARY KEY REFERENCES spaces(id) ON DELETE CASCADE,
    items JSONB NOT NULL DEFAULT '[]'::jsonb
        CHECK (jsonb_typeof(items) = 'array' AND jsonb_array_length(items) <= 64),
    updated_by TEXT REFERENCES users(id) ON DELETE SET NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE space_extension_bundles ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_extension_bundles FORCE ROW LEVEL SECURITY;
CREATE POLICY space_extension_bundles_service ON space_extension_bundles
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'misty_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON space_extension_bundles TO misty_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
DROP TABLE IF EXISTS space_extension_bundles;
