-- +goose Up

-- A chat or Bot that wakes up by itself goes on with an earlier run's job. first_run_id is the first run of that job, so
-- stopping one branch reaches all of it. lost_at is set on a run that only ended because its computer went quiet, so
-- the same computer can take it up again.
ALTER TABLE public.owner_runs
    ADD COLUMN first_run_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN lost_at timestamp with time zone;
UPDATE public.owner_runs SET first_run_id = id;
CREATE INDEX owner_runs_finished_idx ON public.owner_runs USING btree (finished_at) WHERE (finished_at IS NOT NULL);

-- Deleting a run looks for all of its passes, the revoked ones too.
DROP INDEX public.owner_run_passes_run_idx;
CREATE INDEX owner_run_passes_run_idx ON public.owner_run_passes USING btree (run_id, expires_at);
CREATE INDEX owner_run_passes_expires_idx ON public.owner_run_passes USING btree (expires_at);

CREATE INDEX owner_bot_questions_expires_idx ON public.owner_bot_questions USING btree (expires_at) WHERE (state = 'pending'::text);
CREATE INDEX owner_run_changes_created_idx ON public.owner_run_changes USING btree (created_at);

-- What a run's family already asked the server to change, by the key its computer gave it, so that asking again after a
-- lost answer doesn't do it twice.
CREATE TABLE public.owner_run_requests (
    root_run_id text NOT NULL,
    key text NOT NULL,
    owner_user_id text NOT NULL,
    route text NOT NULL,
    body_hash text NOT NULL,
    state text DEFAULT 'started'::text NOT NULL,
    busy_until timestamp with time zone NOT NULL,
    status integer DEFAULT 0 NOT NULL,
    content_type text DEFAULT ''::text NOT NULL,
    answer bytea,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_run_requests_pkey PRIMARY KEY (root_run_id, key),
    CONSTRAINT owner_run_requests_key_check CHECK (((char_length(key) >= 1) AND (char_length(key) <= 200))),
    CONSTRAINT owner_run_requests_state_check CHECK ((state = ANY (ARRAY['started'::text, 'done'::text, 'unknown'::text]))),
    CONSTRAINT owner_run_requests_run_fkey FOREIGN KEY (root_run_id) REFERENCES public.owner_runs(id) ON DELETE CASCADE,
    CONSTRAINT owner_run_requests_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);
CREATE INDEX owner_run_requests_created_idx ON public.owner_run_requests USING btree (created_at);
CREATE INDEX owner_run_requests_owner_idx ON public.owner_run_requests USING btree (owner_user_id);
ALTER TABLE public.owner_run_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_run_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY owner_run_requests_service ON public.owner_run_requests
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- +goose Down

DROP TABLE public.owner_run_requests;
DROP INDEX public.owner_run_changes_created_idx;
DROP INDEX public.owner_bot_questions_expires_idx;
DROP INDEX public.owner_run_passes_expires_idx;
DROP INDEX public.owner_run_passes_run_idx;
CREATE INDEX owner_run_passes_run_idx ON public.owner_run_passes USING btree (run_id) WHERE (revoked_at IS NULL);
DROP INDEX public.owner_runs_finished_idx;
ALTER TABLE public.owner_runs
    DROP COLUMN lost_at,
    DROP COLUMN first_run_id;
