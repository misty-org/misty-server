-- +goose Up
CREATE TABLE IF NOT EXISTS public.space_memory_files (
  id text PRIMARY KEY,
  space_id text NOT NULL REFERENCES public.spaces(id) ON DELETE CASCADE,
  channel_id text NOT NULL DEFAULT '',
  owner_handle text NOT NULL DEFAULT '',
  name text NOT NULL,
  content text NOT NULL DEFAULT '',
  updated_by text NOT NULL REFERENCES public.users(id),
  updated_by_name text NOT NULL DEFAULT '',
  updated_by_agent text NOT NULL DEFAULT '',
  version bigint NOT NULL DEFAULT 1,
  updated_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT space_memory_files_name_md CHECK (name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,120}\.md$'),
  CONSTRAINT space_memory_files_owner_valid CHECK (owner_handle = '' OR owner_handle ~ '^[a-z0-9][a-z0-9._-]{0,63}$')
);

CREATE UNIQUE INDEX IF NOT EXISTS space_memory_files_unique_path
  ON public.space_memory_files (space_id, channel_id, owner_handle, name);

CREATE INDEX IF NOT EXISTS space_memory_files_lookup_idx
  ON public.space_memory_files (space_id, channel_id);

-- +goose Down
DROP TABLE IF EXISTS public.space_memory_files;
