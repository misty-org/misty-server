-- +goose Up
ALTER TABLE public.space_conversations
  ADD COLUMN IF NOT EXISTS avatar_version bigint NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS avatar_object_key text;

ALTER TABLE public.space_members
  ADD COLUMN IF NOT EXISTS dm_policy text NOT NULL DEFAULT 'everyone',
  ADD COLUMN IF NOT EXISTS dm_min_member_days integer NOT NULL DEFAULT 0;

ALTER TABLE public.space_members
  DROP CONSTRAINT IF EXISTS space_members_dm_policy_check,
  DROP CONSTRAINT IF EXISTS space_members_dm_min_days_check;
ALTER TABLE public.space_members
  ADD CONSTRAINT space_members_dm_policy_check CHECK (dm_policy IN ('everyone', 'shared_role', 'none')),
  ADD CONSTRAINT space_members_dm_min_days_check CHECK (dm_min_member_days >= 0 AND dm_min_member_days <= 365);

-- +goose Down
ALTER TABLE public.space_members
  DROP CONSTRAINT IF EXISTS space_members_dm_min_days_check,
  DROP CONSTRAINT IF EXISTS space_members_dm_policy_check,
  DROP COLUMN IF EXISTS dm_min_member_days,
  DROP COLUMN IF EXISTS dm_policy;
ALTER TABLE public.space_conversations
  DROP COLUMN IF EXISTS avatar_object_key,
  DROP COLUMN IF EXISTS avatar_version;
