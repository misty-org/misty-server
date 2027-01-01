-- +goose Up
-- A run carries what it was started with, as one value: the agent and model, the mode, the rights, Spaces, folders and
-- websites it is kept to, its limits, and what started it (internal/permit, Given). The Spaces and limits it had in
-- columns of their own move in. Everything older runs didn't say was open, and stays so for them.
ALTER TABLE public.owner_runs ADD COLUMN given jsonb;
UPDATE public.owner_runs SET given = jsonb_build_object(
    'mode', 'full', 'rules', '{}'::jsonb, 'minutes', minutes_limit, 'cents', cents_limit,
    'reach', '{"project": {"any": true}, "folder_read": {"any": true}, "folder_write": {"any": true}, "mcp_server": {"any": true},
        "host": {"any": true}, "site": {"any": true}, "secret": {"any": true}}'::jsonb
      || jsonb_build_object('space', CASE WHEN space_ids IS NULL THEN '{"any": true}'::jsonb
        ELSE jsonb_build_object('these', to_jsonb(space_ids)) END));
ALTER TABLE public.owner_runs
    ALTER COLUMN given SET NOT NULL,
    DROP CONSTRAINT owner_runs_limits_check,
    DROP COLUMN space_ids,
    DROP COLUMN minutes_limit,
    DROP COLUMN cents_limit,
    ADD CONSTRAINT owner_runs_used_check CHECK (seconds_used >= 0 AND cents_used >= 0),
    ADD CONSTRAINT owner_runs_given_check CHECK (jsonb_typeof(given) = 'object');

-- +goose Down
ALTER TABLE public.owner_runs
    ADD COLUMN space_ids text[],
    ADD COLUMN minutes_limit integer DEFAULT 0 NOT NULL,
    ADD COLUMN cents_limit integer DEFAULT 0 NOT NULL;
-- A run that can't be read, or that is kept to some Spaces, is never given every Space again.
UPDATE public.owner_runs SET minutes_limit = COALESCE((given->>'minutes')::int, 0), cents_limit = COALESCE((given->>'cents')::int, 0),
    space_ids = CASE WHEN given @> '{"reach": {"space": {"any": true}}}' THEN NULL
        ELSE ARRAY(SELECT jsonb_array_elements_text(COALESCE(NULLIF(given->'reach'->'space'->'these', 'null'), '[]'))) END;
ALTER TABLE public.owner_runs
    DROP CONSTRAINT owner_runs_used_check,
    DROP COLUMN given,
    ADD CONSTRAINT owner_runs_limits_check CHECK (minutes_limit >= 0 AND cents_limit >= 0 AND seconds_used >= 0 AND cents_used >= 0);
