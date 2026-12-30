-- +goose Up
-- The owner's own note on a Build chat.
ALTER TABLE public.owner_build_threads
    ADD COLUMN note text DEFAULT ''::text NOT NULL,
    ADD CONSTRAINT owner_build_threads_note_check CHECK ((char_length(note) <= 4000));

-- +goose Down
ALTER TABLE public.owner_build_threads DROP COLUMN IF EXISTS note;
