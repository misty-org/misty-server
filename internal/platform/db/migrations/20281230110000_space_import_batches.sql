-- +goose Up
-- What an import into a Space made, so that it can be undone and never runs twice.
CREATE TABLE public.space_import_batches (
  batch_id text NOT NULL,
  space_id text NOT NULL REFERENCES public.spaces(id) ON DELETE CASCADE,
  user_id text NOT NULL,
  kind text NOT NULL CHECK (kind IN ('tasks', 'social')),
  source text NOT NULL DEFAULT '',
  created_ids jsonb NOT NULL DEFAULT '[]'::jsonb,
  created_at timestamptz NOT NULL DEFAULT now(),
  undone_at timestamptz,
  PRIMARY KEY (space_id, batch_id)
);

CREATE INDEX idx_space_import_batches_space_user
  ON public.space_import_batches(space_id, user_id, created_at DESC);

-- Only the server reads and writes it, after it has checked who asks.
ALTER TABLE public.space_import_batches ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_import_batches FORCE ROW LEVEL SECURITY;
CREATE POLICY space_import_batches_service ON public.space_import_batches
  USING (public.misty_rls_is_service())
  WITH CHECK (public.misty_rls_is_service());

-- +goose Down
DROP TABLE IF EXISTS public.space_import_batches;
