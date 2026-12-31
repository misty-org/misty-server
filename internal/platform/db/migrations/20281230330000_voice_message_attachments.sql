-- +goose Up
ALTER TABLE public.space_message_attachments
  ADD COLUMN IF NOT EXISTS duration_ms integer,
  ADD COLUMN IF NOT EXISTS waveform jsonb,
  ADD COLUMN IF NOT EXISTS transcript text NOT NULL DEFAULT '';

-- +goose StatementBegin
DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint WHERE conname = 'space_message_attachments_duration_check'
  ) THEN
    ALTER TABLE public.space_message_attachments
      ADD CONSTRAINT space_message_attachments_duration_check
      CHECK (duration_ms IS NULL OR (duration_ms >= 0 AND duration_ms <= 600000));
  END IF;
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint WHERE conname = 'space_message_attachments_transcript_check'
  ) THEN
    ALTER TABLE public.space_message_attachments
      ADD CONSTRAINT space_message_attachments_transcript_check
      CHECK (char_length(transcript) <= 4000);
  END IF;
END $$;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE public.space_message_attachments
  DROP CONSTRAINT IF EXISTS space_message_attachments_transcript_check,
  DROP CONSTRAINT IF EXISTS space_message_attachments_duration_check,
  DROP COLUMN IF EXISTS transcript,
  DROP COLUMN IF EXISTS waveform,
  DROP COLUMN IF EXISTS duration_ms;
