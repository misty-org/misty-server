-- +goose Up
ALTER TABLE public.space_message_attachments
  ADD COLUMN IF NOT EXISTS spoiler boolean NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS alt_text text NOT NULL DEFAULT '',
  ADD CONSTRAINT space_message_attachments_alt_text_check CHECK (char_length(alt_text) <= 1000);

-- +goose Down
ALTER TABLE public.space_message_attachments
  DROP CONSTRAINT IF EXISTS space_message_attachments_alt_text_check,
  DROP COLUMN IF EXISTS alt_text,
  DROP COLUMN IF EXISTS spoiler;
