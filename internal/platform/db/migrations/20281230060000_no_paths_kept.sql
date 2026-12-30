-- +goose Up
-- Paths on a person's computer were never kept, so the columns for them were always empty.
ALTER TABLE public.owner_build_threads DROP COLUMN folder_path, DROP COLUMN checkout_path;

-- +goose Down
ALTER TABLE public.owner_build_threads ADD COLUMN folder_path text NOT NULL DEFAULT '', ADD COLUMN checkout_path text NOT NULL DEFAULT '';
