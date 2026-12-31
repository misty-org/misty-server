-- +goose Up
-- Where a calendar item is, a color of its own (a tag's number, 0 for its kind's), and how long
-- before its start its owner is told (0 is never, -1 is as their settings say).
ALTER TABLE public.owner_calendar_events
  ADD COLUMN IF NOT EXISTS location text NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS color smallint NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS reminder_minutes integer NOT NULL DEFAULT -1,
  ADD CONSTRAINT owner_calendar_events_location_check CHECK (char_length(location) <= 512),
  ADD CONSTRAINT owner_calendar_events_color_check CHECK (color BETWEEN 0 AND 7),
  ADD CONSTRAINT owner_calendar_events_reminder_check CHECK (reminder_minutes BETWEEN -1 AND 40320);

-- +goose Down
ALTER TABLE public.owner_calendar_events
  DROP COLUMN IF EXISTS reminder_minutes,
  DROP COLUMN IF EXISTS color,
  DROP COLUMN IF EXISTS location;
