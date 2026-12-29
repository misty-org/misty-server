-- +goose Up

-- What was read in a chat is looked up for every chat an agent lists or opens.
CREATE INDEX owner_runs_session_idx ON public.owner_runs USING btree (session_id);

-- +goose Down

DROP INDEX public.owner_runs_session_idx;
