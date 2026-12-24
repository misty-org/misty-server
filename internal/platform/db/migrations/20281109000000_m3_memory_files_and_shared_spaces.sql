-- +goose Up

-- Milestone 3: Unified Memory as Files (one folder per member inside each shared Space, private by
-- default, public switch, 20 versions, 30-day Trash, 30-day post-leave/deletion move window,
-- provenance & "I checked this", FTS), data migration from old memory tables, and removal of
-- Personal Spaces.

CREATE TABLE public.memory_files (
    id text NOT NULL,
    server_id text NOT NULL,
    space_id text,
    owner_user_id text NOT NULL,
    path text NOT NULL,
    content text NOT NULL,
    byte_size integer GENERATED ALWAYS AS (octet_length(content)) STORED,
    is_public boolean DEFAULT false NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    last_writer_kind text DEFAULT 'user'::text NOT NULL,
    last_writer_id text NOT NULL,
    origin text DEFAULT 'you'::text NOT NULL,
    source_detail text DEFAULT ''::text NOT NULL,
    checked_version bigint DEFAULT 0 NOT NULL,
    checked_at timestamp with time zone,
    departed_at timestamp with time zone,
    move_deadline_at timestamp with time zone,
    trashed_at timestamp with time zone,
    search_tsv tsvector GENERATED ALWAYS AS ((setweight(to_tsvector('english'::regconfig, COALESCE(path, ''::text)), 'A'::"char") || setweight(to_tsvector('english'::regconfig, COALESCE(content, ''::text)), 'B'::"char"))) STORED,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT memory_files_pkey PRIMARY KEY (id),
    CONSTRAINT memory_files_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT memory_files_server_id_check CHECK (((char_length(server_id) >= 1) AND (char_length(server_id) <= 128))),
    CONSTRAINT memory_files_path_check CHECK (((char_length(path) >= 1) AND (char_length(path) <= 512) AND (path !~ '(^/|/$|//|\.\.)'::text))),
    CONSTRAINT memory_files_content_size_check CHECK ((octet_length(content) <= 65536)),
    CONSTRAINT memory_files_version_check CHECK ((version >= 1)),
    CONSTRAINT memory_files_writer_kind_check CHECK ((last_writer_kind = ANY (ARRAY['user'::text, 'bot'::text]))),
    CONSTRAINT memory_files_origin_check CHECK ((origin = ANY (ARRAY['you'::text, 'agent'::text, 'website'::text, 'teammate'::text]))),
    CONSTRAINT memory_files_source_detail_check CHECK ((char_length(source_detail) <= 512)),
    CONSTRAINT memory_files_space_or_departed_check CHECK (((space_id IS NOT NULL) OR (departed_at IS NOT NULL))),
    CONSTRAINT memory_files_public_requires_active_check CHECK (((NOT is_public) OR ((space_id IS NOT NULL) AND (departed_at IS NULL) AND (trashed_at IS NULL)))),
    CONSTRAINT memory_files_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT memory_files_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE SET NULL
);

ALTER TABLE public.memory_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_files FORCE ROW LEVEL SECURITY;

CREATE POLICY memory_files_read ON public.memory_files
    FOR SELECT
    USING (
        public.misty_rls_is_service()
        OR (owner_user_id = public.misty_rls_user_id())
        OR (
            is_public
            AND trashed_at IS NULL
            AND departed_at IS NULL
            AND space_id IS NOT NULL
            AND public.misty_is_space_member(space_id)
        )
    );

CREATE POLICY memory_files_owner_write ON public.memory_files
    FOR ALL
    USING (public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id()))
    WITH CHECK (public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id()));

CREATE UNIQUE INDEX memory_files_active_path_uidx
    ON public.memory_files USING btree (space_id, owner_user_id, path)
    WHERE ((trashed_at IS NULL) AND (departed_at IS NULL) AND (space_id IS NOT NULL));

CREATE INDEX memory_files_owner_space_idx ON public.memory_files USING btree (owner_user_id, space_id, trashed_at, updated_at DESC);
CREATE INDEX memory_files_space_public_idx ON public.memory_files USING btree (space_id, owner_user_id) WHERE ((is_public = true) AND (trashed_at IS NULL) AND (departed_at IS NULL));
CREATE INDEX memory_files_departed_idx ON public.memory_files USING btree (owner_user_id, move_deadline_at) WHERE (departed_at IS NOT NULL);
CREATE INDEX memory_files_trashed_idx ON public.memory_files USING btree (trashed_at) WHERE (trashed_at IS NOT NULL);
CREATE INDEX memory_files_search_gin_idx ON public.memory_files USING gin (search_tsv);

CREATE TABLE public.memory_file_versions (
    id text NOT NULL,
    file_id text NOT NULL,
    owner_user_id text NOT NULL,
    version bigint NOT NULL,
    path text NOT NULL,
    content text NOT NULL,
    writer_kind text DEFAULT 'user'::text NOT NULL,
    writer_id text NOT NULL,
    origin text DEFAULT 'you'::text NOT NULL,
    source_detail text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT memory_file_versions_pkey PRIMARY KEY (id),
    CONSTRAINT memory_file_versions_file_version_uidx UNIQUE (file_id, version),
    CONSTRAINT memory_file_versions_version_check CHECK ((version >= 1)),
    CONSTRAINT memory_file_versions_content_size_check CHECK ((octet_length(content) <= 65536)),
    CONSTRAINT memory_file_versions_writer_kind_check CHECK ((writer_kind = ANY (ARRAY['user'::text, 'bot'::text]))),
    CONSTRAINT memory_file_versions_origin_check CHECK ((origin = ANY (ARRAY['you'::text, 'agent'::text, 'website'::text, 'teammate'::text]))),
    CONSTRAINT memory_file_versions_file_fkey FOREIGN KEY (file_id) REFERENCES public.memory_files(id) ON DELETE CASCADE,
    CONSTRAINT memory_file_versions_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.memory_file_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.memory_file_versions FORCE ROW LEVEL SECURITY;

CREATE POLICY memory_file_versions_owner ON public.memory_file_versions
    USING (public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id()))
    WITH CHECK (public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id()));

CREATE INDEX memory_file_versions_file_idx ON public.memory_file_versions USING btree (file_id, version DESC);

-- Migrate existing private memory items into memory_files (placed in user's first active Space as
-- private; if user has no active Space, marked departed with 30-day move window). Deleted accounts'
-- leftovers are excluded.
WITH ranked_private AS (
    SELECT
        omi.id,
        omi.server_id,
        omi.owner_user_id,
        (
            SELECT sm.space_id
            FROM public.space_members sm
            JOIN public.spaces s ON s.id = sm.space_id
            WHERE sm.user_id = omi.owner_user_id
              AND s.lifecycle_state = 'active'
            ORDER BY s.is_personal ASC, sm.joined_at ASC
            LIMIT 1
        ) AS chosen_space_id,
        regexp_replace(lower(trim(omi.title)), '[^a-z0-9._-]+', '-', 'g') AS slug,
        omi.body,
        omi.source_ref,
        omi.revision,
        omi.deleted_at,
        omi.expires_at,
        omi.created_at,
        omi.updated_at,
        row_number() OVER (PARTITION BY omi.owner_user_id, regexp_replace(lower(trim(omi.title)), '[^a-z0-9._-]+', '-', 'g') ORDER BY omi.created_at, omi.id) AS rn
    FROM public.owner_memory_items omi
    JOIN public.users u ON u.id = omi.owner_user_id AND u.lifecycle_state <> 'deleted'
)
INSERT INTO public.memory_files (
    id, server_id, space_id, owner_user_id, path, content, is_public, version,
    last_writer_kind, last_writer_id, origin, source_detail,
    departed_at, move_deadline_at, trashed_at, created_at, updated_at
)
SELECT
    'mf_' || id,
    server_id,
    chosen_space_id,
    owner_user_id,
    CASE
        WHEN rn = 1 THEN COALESCE(NULLIF(trim(BOTH '-.' FROM slug), ''), 'note-' || left(id, 8)) || '.md'
        ELSE COALESCE(NULLIF(trim(BOTH '-.' FROM slug), ''), 'note') || '-' || rn::text || '.md'
    END,
    left(body, 65536),
    false,
    GREATEST(revision, 1),
    'user',
    owner_user_id,
    'you',
    left(COALESCE(source_ref, ''), 512),
    CASE WHEN chosen_space_id IS NULL THEN now() ELSE NULL END,
    CASE WHEN chosen_space_id IS NULL THEN now() + interval '30 days' ELSE NULL END,
    CASE
        WHEN deleted_at IS NOT NULL THEN deleted_at
        WHEN expires_at IS NOT NULL AND expires_at < now() THEN expires_at
        ELSE NULL
    END,
    created_at,
    updated_at
FROM ranked_private;

-- Migrate existing Space memory publications under whoever wrote the current text as public
-- (or Space owner as private if that writer has left the Space; withdrawn entries go to Trash).
WITH ranked_shared AS (
    SELECT
        smp.id,
        smp.server_id,
        smp.space_id,
        CASE
            WHEN EXISTS (SELECT 1 FROM public.space_members sm WHERE sm.space_id = smp.space_id AND sm.user_id = smp.published_by)
                THEN smp.published_by
            ELSE s.owner_user_id
        END AS target_owner_id,
        EXISTS (SELECT 1 FROM public.space_members sm WHERE sm.space_id = smp.space_id AND sm.user_id = smp.published_by) AS writer_still_member,
        regexp_replace(lower(trim(smp.title)), '[^a-z0-9._-]+', '-', 'g') AS slug,
        smp.body,
        smp.source_ref,
        smp.revision,
        smp.withdrawn_at,
        smp.expires_at,
        smp.created_at,
        smp.updated_at,
        row_number() OVER (PARTITION BY smp.space_id, smp.published_by, regexp_replace(lower(trim(smp.title)), '[^a-z0-9._-]+', '-', 'g') ORDER BY smp.created_at, smp.id) AS rn
    FROM public.space_memory_publications smp
    JOIN public.spaces s ON s.id = smp.space_id
    JOIN public.users u ON u.id = s.owner_user_id AND u.lifecycle_state <> 'deleted'
    WHERE smp.superseded_by IS NULL
)
INSERT INTO public.memory_files (
    id, server_id, space_id, owner_user_id, path, content, is_public, version,
    last_writer_kind, last_writer_id, origin, source_detail, trashed_at, created_at, updated_at
)
SELECT
    'mfs_' || id,
    server_id,
    space_id,
    target_owner_id,
    CASE
        WHEN NOT writer_still_member THEN 'from-people-who-left/' || COALESCE(NULLIF(trim(BOTH '-.' FROM slug), ''), 'note-' || left(id, 8)) || '-' || left(id, 6) || '.md'
        WHEN rn = 1 THEN 'shared/' || COALESCE(NULLIF(trim(BOTH '-.' FROM slug), ''), 'note-' || left(id, 8)) || '.md'
        ELSE 'shared/' || COALESCE(NULLIF(trim(BOTH '-.' FROM slug), ''), 'note') || '-' || rn::text || '.md'
    END,
    left(body, 65536),
    (writer_still_member AND withdrawn_at IS NULL AND (expires_at IS NULL OR expires_at >= now())),
    GREATEST(revision, 1),
    'user',
    target_owner_id,
    'you',
    left(COALESCE(source_ref, ''), 512),
    CASE
        WHEN withdrawn_at IS NOT NULL THEN withdrawn_at
        WHEN expires_at IS NOT NULL AND expires_at < now() THEN expires_at
        ELSE NULL
    END,
    created_at,
    updated_at
FROM ranked_shared
ON CONFLICT DO NOTHING;

-- Seed initial version rows for all migrated files.
INSERT INTO public.memory_file_versions (
    id, file_id, owner_user_id, version, path, content, writer_kind, writer_id, origin, source_detail, created_at
)
SELECT
    'mfv_' || id,
    id,
    owner_user_id,
    version,
    path,
    content,
    last_writer_kind,
    last_writer_id,
    origin,
    source_detail,
    updated_at
FROM public.memory_files;

-- Delete old two-table memory schema.
DROP TABLE IF EXISTS public.space_memory_publications;
DROP TABLE IF EXISTS public.owner_memory_items;

-- Remove Personal Space support: every Space is shared.
DROP TRIGGER IF EXISTS guard_personal_space ON public.spaces;
DROP TRIGGER IF EXISTS personal_space_invites ON public.space_invitations;
DROP TRIGGER IF EXISTS personal_space_joins ON public.space_join_requests;
DROP TRIGGER IF EXISTS personal_space_members ON public.space_members;
DROP INDEX IF EXISTS public.one_personal_space_per_owner;
DROP FUNCTION IF EXISTS public.guard_personal_space();
DROP FUNCTION IF EXISTS public.guard_personal_space_access();
ALTER TABLE public.spaces DROP COLUMN IF EXISTS is_personal;

-- +goose Down

ALTER TABLE public.spaces ADD COLUMN IF NOT EXISTS is_personal boolean DEFAULT false NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS one_personal_space_per_owner ON public.spaces USING btree (owner_user_id) WHERE is_personal;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.guard_personal_space() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
  IF OLD.is_personal AND (NOT NEW.is_personal OR NEW.owner_user_id <> OLD.owner_user_id) THEN
    RAISE EXCEPTION 'personal space ownership is fixed' USING ERRCODE='42501';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.guard_personal_space_access() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE
  target spaces%ROWTYPE;
BEGIN
  SELECT * INTO target FROM spaces WHERE id=NEW.space_id FOR SHARE;
  IF target.is_personal THEN
    IF TG_TABLE_NAME='space_members' AND NEW.user_id=target.owner_user_id AND NEW.role='owner' THEN
      RETURN NEW;
    END IF;
    RAISE EXCEPTION 'personal spaces are owner only' USING ERRCODE='42501';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

CREATE TRIGGER guard_personal_space BEFORE UPDATE OF is_personal, owner_user_id ON public.spaces FOR EACH ROW EXECUTE FUNCTION public.guard_personal_space();
CREATE TRIGGER personal_space_invites BEFORE INSERT OR UPDATE OF space_id, expires_at, revoked_at, consumed_at ON public.space_invitations FOR EACH ROW WHEN (((new.revoked_at IS NULL) AND (new.consumed_at IS NULL))) EXECUTE FUNCTION public.guard_personal_space_access();
CREATE TRIGGER personal_space_joins BEFORE INSERT OR UPDATE OF space_id ON public.space_join_requests FOR EACH ROW EXECUTE FUNCTION public.guard_personal_space_access();
CREATE TRIGGER personal_space_members BEFORE INSERT OR UPDATE OF space_id, user_id, role ON public.space_members FOR EACH ROW EXECUTE FUNCTION public.guard_personal_space_access();

CREATE TABLE IF NOT EXISTS public.owner_memory_items (
    id text NOT NULL PRIMARY KEY,
    server_id text NOT NULL,
    owner_user_id text NOT NULL REFERENCES public.users(id) ON DELETE CASCADE,
    visibility text DEFAULT 'private'::text NOT NULL,
    source_ref text DEFAULT ''::text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    superseded_by text,
    expires_at timestamp with time zone,
    deleted_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    title text NOT NULL,
    body text NOT NULL
);

CREATE TABLE IF NOT EXISTS public.space_memory_publications (
    id text NOT NULL PRIMARY KEY,
    server_id text NOT NULL,
    space_id text NOT NULL REFERENCES public.spaces(id) ON DELETE CASCADE,
    published_by text NOT NULL REFERENCES public.users(id) ON DELETE CASCADE,
    title text NOT NULL,
    body text NOT NULL,
    source_ref text DEFAULT ''::text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    superseded_by text,
    expires_at timestamp with time zone,
    withdrawn_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

DROP TABLE IF EXISTS public.memory_file_versions;
DROP TABLE IF EXISTS public.memory_files;
