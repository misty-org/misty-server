-- +goose Up
-- Custom display name for the person's Buddy (empty means the default "Buddy").
ALTER TABLE public.users
    ADD COLUMN buddy_name text DEFAULT ''::text NOT NULL,
    ADD CONSTRAINT users_buddy_name_check CHECK ((char_length(buddy_name) <= 40));

-- +goose Down
ALTER TABLE public.users DROP COLUMN IF EXISTS buddy_name;
