-- +goose Up
-- What a team does with tasks nobody touches any more (after so many months, 0 for never), and whether a task and
-- its subtasks finish together.
ALTER TABLE public.space_teams
  ADD COLUMN close_after_months smallint NOT NULL DEFAULT 0 CHECK (close_after_months BETWEEN 0 AND 12),
  ADD COLUMN archive_after_months smallint NOT NULL DEFAULT 0 CHECK (archive_after_months BETWEEN 0 AND 12),
  ADD COLUMN close_parents boolean NOT NULL DEFAULT false,
  ADD COLUMN close_subtasks boolean NOT NULL DEFAULT false;
-- What a cycle is about.
ALTER TABLE public.space_team_cycles
  ADD COLUMN description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 2000);
-- What a label is for, and the group it is one of. A task has one label of a group at most.
ALTER TABLE public.space_task_labels
  ADD COLUMN description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 200),
  ADD COLUMN group_name text NOT NULL DEFAULT '' CHECK (char_length(group_name) <= 40);

-- +goose Down
ALTER TABLE public.space_task_labels
  DROP COLUMN group_name,
  DROP COLUMN description;
ALTER TABLE public.space_team_cycles
  DROP COLUMN description;
ALTER TABLE public.space_teams
  DROP COLUMN close_subtasks,
  DROP COLUMN close_parents,
  DROP COLUMN archive_after_months,
  DROP COLUMN close_after_months;
