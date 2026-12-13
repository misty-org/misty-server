-- +goose Up
-- A Space's Home (plans/agents-t3-code-herdr.md, step 8). A run's lease names the computer it runs on (the device of
-- the connection that holds it) and what the turn is doing now: working, waiting for an approval or waiting for an
-- answer, set only by the connection that holds the lease and gone with it. A thread keeps how its last turn ended
-- (done, failed, limited until a time, or stopped) and who ran it. Each person pins threads for themselves alone, in an
-- order of their own, beside what they have read.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_agent_leases
    ADD COLUMN IF NOT EXISTS device_id text,
    ADD COLUMN IF NOT EXISTS run_state text NOT NULL DEFAULT 'working',
    ADD COLUMN IF NOT EXISTS run_state_since timestamptz NOT NULL DEFAULT now();
ALTER TABLE space_agent_leases DROP CONSTRAINT IF EXISTS space_agent_leases_run_state;
ALTER TABLE space_agent_leases ADD CONSTRAINT space_agent_leases_run_state
    CHECK (run_state IN ('working', 'approval', 'input'));

ALTER TABLE space_agent_threads
    ADD COLUMN IF NOT EXISTS last_outcome text,
    ADD COLUMN IF NOT EXISTS last_outcome_at timestamptz,
    ADD COLUMN IF NOT EXISTS last_outcome_by text,
    ADD COLUMN IF NOT EXISTS limited_until timestamptz;
ALTER TABLE space_agent_threads DROP CONSTRAINT IF EXISTS space_agent_threads_last_outcome;
ALTER TABLE space_agent_threads ADD CONSTRAINT space_agent_threads_last_outcome
    CHECK ((last_outcome IS NULL OR last_outcome IN ('done', 'failed', 'limited', 'stopped'))
        AND (last_outcome IS NULL) = (last_outcome_at IS NULL)
        AND (last_outcome IS NULL) = (last_outcome_by IS NULL)
        AND (limited_until IS NULL OR last_outcome = 'limited'));
CREATE INDEX IF NOT EXISTS space_agent_threads_space ON space_agent_threads(space_id, updated_at DESC, id);

ALTER TABLE space_agent_thread_reads
    ADD COLUMN IF NOT EXISTS pinned_at timestamptz,
    ADD COLUMN IF NOT EXISTS pin_order text;
ALTER TABLE space_agent_thread_reads DROP CONSTRAINT IF EXISTS space_agent_thread_reads_pin;
ALTER TABLE space_agent_thread_reads ADD CONSTRAINT space_agent_thread_reads_pin
    CHECK ((pinned_at IS NOT NULL OR pin_order IS NULL) AND (pin_order IS NULL OR pin_order ~ '^[0-9A-Za-z]{1,64}$'));
CREATE INDEX IF NOT EXISTS space_agent_thread_reads_pins ON space_agent_thread_reads(user_id, pinned_at)
    WHERE pinned_at IS NOT NULL;

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);

DROP INDEX IF EXISTS space_agent_thread_reads_pins;
ALTER TABLE space_agent_thread_reads DROP CONSTRAINT IF EXISTS space_agent_thread_reads_pin;
ALTER TABLE space_agent_thread_reads DROP COLUMN IF EXISTS pin_order, DROP COLUMN IF EXISTS pinned_at;
DROP INDEX IF EXISTS space_agent_threads_space;
ALTER TABLE space_agent_threads DROP CONSTRAINT IF EXISTS space_agent_threads_last_outcome;
ALTER TABLE space_agent_threads DROP COLUMN IF EXISTS limited_until, DROP COLUMN IF EXISTS last_outcome_by,
    DROP COLUMN IF EXISTS last_outcome_at, DROP COLUMN IF EXISTS last_outcome;
ALTER TABLE space_agent_leases DROP CONSTRAINT IF EXISTS space_agent_leases_run_state;
ALTER TABLE space_agent_leases DROP COLUMN IF EXISTS run_state_since, DROP COLUMN IF EXISTS run_state,
    DROP COLUMN IF EXISTS device_id;
