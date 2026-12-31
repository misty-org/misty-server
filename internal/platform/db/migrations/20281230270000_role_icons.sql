-- +goose Up
ALTER TABLE public.space_roles
  ADD COLUMN IF NOT EXISTS icon text NOT NULL DEFAULT '';

ALTER TABLE public.space_roles
  DROP CONSTRAINT IF EXISTS space_roles_icon_check;
ALTER TABLE public.space_roles
  ADD CONSTRAINT space_roles_icon_check CHECK (char_length(icon) <= 32);

-- +goose Down
ALTER TABLE public.space_roles
  DROP CONSTRAINT IF EXISTS space_roles_icon_check,
  DROP COLUMN IF EXISTS icon;
