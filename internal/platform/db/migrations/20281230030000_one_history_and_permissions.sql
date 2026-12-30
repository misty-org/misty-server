-- +goose Up
-- What someone set for all their Bots is part of their account's settings.
ALTER TABLE public.account_controls
  ADD COLUMN stop_all_bots_epoch bigint NOT NULL DEFAULT 0 CHECK (stop_all_bots_epoch >= 0),
  ADD COLUMN stop_all_bots_at timestamptz,
  ADD COLUMN bots_require_reconfirm boolean NOT NULL DEFAULT false,
  ADD COLUMN bot_to_bot_enabled boolean NOT NULL DEFAULT true,
  ADD COLUMN global_daily_minutes_limit integer NOT NULL DEFAULT 0 CHECK (global_daily_minutes_limit BETWEEN 0 AND 1440),
  ADD COLUMN bots_changed_at timestamptz NOT NULL DEFAULT now();
INSERT INTO public.account_controls(user_id, stop_all_bots_epoch, stop_all_bots_at, bots_require_reconfirm, bot_to_bot_enabled, global_daily_minutes_limit, bots_changed_at)
  SELECT user_id, stop_all_bots_epoch, stop_all_bots_at, bots_require_reconfirm, bot_to_bot_enabled, global_daily_minutes_limit, updated_at FROM public.account_bot_controls
  ON CONFLICT (user_id) DO UPDATE SET stop_all_bots_epoch = EXCLUDED.stop_all_bots_epoch, stop_all_bots_at = EXCLUDED.stop_all_bots_at,
    bots_require_reconfirm = EXCLUDED.bots_require_reconfirm, bot_to_bot_enabled = EXCLUDED.bot_to_bot_enabled,
    global_daily_minutes_limit = EXCLUDED.global_daily_minutes_limit, bots_changed_at = EXCLUDED.bots_changed_at;
DROP TABLE public.account_bot_controls;

-- Who or what may do what: what a channel changes for a role or a person, what a Space lets agents do on a page, and what
-- someone lets their own agents do, which a trusted device of theirs signs.
CREATE TABLE public.permissions (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  conversation_id text REFERENCES public.space_conversations(id) ON DELETE CASCADE,
  space_id text REFERENCES public.spaces(id) ON DELETE CASCADE,
  owner_user_id text REFERENCES public.users(id) ON DELETE CASCADE,
  role_id uuid REFERENCES public.space_roles(id) ON DELETE CASCADE,
  user_id text REFERENCES public.users(id) ON DELETE CASCADE,
  allow text[] NOT NULL DEFAULT '{}',
  deny text[] NOT NULL DEFAULT '{}',
  page text CHECK (page IN ('social', 'tasks', 'library', 'work', 'plain_policy') OR owner_user_id IS NOT NULL),
  rules jsonb CHECK (jsonb_typeof(rules) = 'object' AND octet_length(rules::text) <= 131072),
  revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
  summary text NOT NULL DEFAULT '' CHECK (char_length(summary) <= 280),
  signature text NOT NULL DEFAULT '',
  signed_by_device_id text NOT NULL DEFAULT '',
  updated_by text REFERENCES public.users(id) ON DELETE SET NULL,
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (conversation_id, role_id),
  UNIQUE (conversation_id, user_id),
  UNIQUE (space_id, page),
  UNIQUE (owner_user_id, page),
  CHECK (num_nonnulls(conversation_id, space_id, owner_user_id) = 1),
  CHECK (CASE WHEN conversation_id IS NULL THEN num_nonnulls(page, rules) = 2 AND num_nonnulls(role_id, user_id) = 0
    ELSE num_nonnulls(page, rules) = 0 AND num_nonnulls(role_id, user_id) = 1 END)
);
CREATE INDEX permissions_role_idx ON public.permissions (role_id) WHERE role_id IS NOT NULL;
CREATE INDEX permissions_user_idx ON public.permissions (user_id) WHERE user_id IS NOT NULL;
CREATE INDEX permissions_updated_by_idx ON public.permissions (updated_by) WHERE updated_by IS NOT NULL;
INSERT INTO public.permissions(conversation_id, role_id, user_id, allow, deny)
  SELECT conversation_id, role_id, user_id, allow, deny FROM public.space_conversation_overwrites;
INSERT INTO public.permissions(space_id, page, rules, revision, updated_by, updated_at)
  SELECT space_id, page, rules, revision, updated_by, updated_at FROM public.space_permission_documents;
INSERT INTO public.permissions(space_id, page, rules, revision, summary, updated_by, updated_at)
  SELECT space_id, 'plain_policy', plain_policy, revision, summary, updated_by, updated_at FROM public.space_team_approval_policies;
INSERT INTO public.permissions(owner_user_id, page, rules, revision, signature, signed_by_device_id, updated_at)
  SELECT owner_user_id, page, rules, revision, signature, signed_by_device_id, updated_at FROM public.owner_permission_documents;
ALTER TABLE public.permissions ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.permissions FORCE ROW LEVEL SECURITY;
CREATE POLICY permissions_service ON public.permissions USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());
CREATE POLICY permissions_policy_read ON public.permissions FOR SELECT
  USING (page = 'plain_policy' AND space_id IS NOT NULL AND public.misty_rls_user_id() <> '' AND public.misty_is_space_member(space_id));

-- The channel rules are read by functions; they keep doing exactly what they did, on the new table.
-- +goose StatementBegin
DO $$ DECLARE f oid; BEGIN
  FOR f IN SELECT oid FROM pg_proc WHERE pronamespace = 'public'::regnamespace AND prosrc ~ '\mspace_conversation_overwrites\M' LOOP
    EXECUTE replace(pg_get_functiondef(f), 'space_conversation_overwrites', 'permissions');
  END LOOP;
END $$;
-- +goose StatementEnd
DROP TABLE public.space_conversation_overwrites;
CREATE TRIGGER permissions_access_added AFTER INSERT ON public.permissions
  REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION public.misty_space_access_changed('channel');
CREATE TRIGGER permissions_access_updated AFTER UPDATE ON public.permissions
  REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION public.misty_space_access_changed('channel');
CREATE TRIGGER permissions_access_removed AFTER DELETE ON public.permissions
  REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION public.misty_space_access_changed('channel');
DROP TABLE public.space_permission_documents;
DROP TABLE public.space_team_approval_policies;
DROP TABLE public.owner_permission_documents;

-- Everything that changed: a task, a Space's rules for agents, someone's calendar, and what a Bot did.
CREATE TABLE public.history (
  seq bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
  about text NOT NULL CHECK (about IN ('task', 'rules', 'calendar', 'bot')),
  id text UNIQUE,
  space_id text REFERENCES public.spaces(id) ON DELETE CASCADE,
  owner_user_id text REFERENCES public.users(id) ON DELETE CASCADE,
  task_id text REFERENCES public.space_tasks(id) ON DELETE CASCADE,
  page text,
  revision bigint,
  kind text NOT NULL,
  note text NOT NULL DEFAULT '',
  before jsonb,
  data jsonb NOT NULL DEFAULT '{}',
  state text NOT NULL DEFAULT '' CHECK (state IN ('', 'applied', 'suggested', 'accepted', 'declined', 'undone')),
  actor_kind text NOT NULL DEFAULT '',
  actor_user_id text REFERENCES public.users(id) ON DELETE SET NULL,
  actor_bot_id text NOT NULL DEFAULT '',
  run_id text NOT NULL DEFAULT '',
  device_id text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  resolved_at timestamptz,
  UNIQUE (space_id, page, revision),
  CHECK (CASE about WHEN 'task' THEN num_nonnulls(space_id, task_id) = 2
    WHEN 'rules' THEN num_nonnulls(space_id, page, revision, id) = 4
    WHEN 'calendar' THEN num_nonnulls(owner_user_id, id, before) = 3 AND jsonb_typeof(before) = 'array' AND jsonb_typeof(data) = 'array' AND state <> ''
    ELSE num_nonnulls(owner_user_id, id) = 2 AND jsonb_typeof(data) = 'object' END)
);
INSERT INTO public.history(seq, about, space_id, task_id, actor_user_id, kind, data, created_at, actor_bot_id, run_id)
  SELECT id, 'task', space_id, task_id, actor_user_id, kind, data, created_at, actor_bot_id, actor_run_id FROM public.space_task_activity;
SELECT setval(pg_get_serial_sequence('public.history', 'seq'), COALESCE((SELECT max(seq) FROM public.history), 0) + 1, false);
INSERT INTO public.history(about, kind, id, space_id, page, revision, data, note, actor_user_id, created_at)
  SELECT 'rules', 'changed', id, space_id, page, revision, CASE page WHEN 'plain_policy' THEN COALESCE(plain_policy, '{}') ELSE rules END, summary, updated_by, created_at
  FROM public.space_permission_document_history ORDER BY created_at;
INSERT INTO public.history(about, kind, id, owner_user_id, actor_kind, actor_bot_id, run_id, note, before, data, state, created_at, resolved_at)
  SELECT 'calendar', 'changed', id, owner_user_id, actor_kind, actor_bot_id, job_id, note, before_json, after_json, state, created_at, resolved_at
  FROM public.owner_calendar_changes ORDER BY created_at;
INSERT INTO public.history(about, id, owner_user_id, actor_bot_id, run_id, device_id, kind, note, data, created_at)
  SELECT 'bot', id, owner_user_id, bot_id, job_id, device_id, event_kind, summary, details_json, created_at
  FROM public.owner_bot_audit_log ORDER BY created_at;
CREATE INDEX history_task_idx ON public.history (task_id, seq) WHERE task_id IS NOT NULL;
CREATE INDEX history_rules_idx ON public.history (space_id, created_at DESC) WHERE about = 'rules';
CREATE INDEX history_calendar_idx ON public.history (owner_user_id, created_at DESC) WHERE about = 'calendar';
CREATE INDEX history_bot_idx ON public.history (owner_user_id, actor_bot_id, created_at DESC) WHERE about = 'bot';
CREATE INDEX history_bot_age_idx ON public.history (created_at) WHERE about = 'bot';
CREATE INDEX history_actor_idx ON public.history (actor_user_id) WHERE actor_user_id IS NOT NULL;
ALTER TABLE public.history ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.history FORCE ROW LEVEL SECURITY;
CREATE POLICY history_members ON public.history
  USING (public.misty_rls_is_service() OR (space_id IS NOT NULL AND public.misty_rls_user_id() <> '' AND public.misty_is_space_member(space_id)))
  WITH CHECK (public.misty_rls_is_service());
DROP TABLE public.space_task_activity;
DROP TABLE public.space_permission_document_history;
DROP TABLE public.owner_calendar_changes;
DROP TABLE public.owner_bot_audit_log;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'These tables were moved into others; go back by restoring a backup from before'; END $$;
-- +goose StatementEnd
