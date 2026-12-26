-- +goose Up

-- A team can ask for a priority before a task leaves its triage.
ALTER TABLE public.space_team_setups ADD COLUMN triage_priority boolean DEFAULT false NOT NULL;
-- Work that is started or finished outside a cycle joins the current one.
ALTER TABLE public.space_team_setups ADD COLUMN cycle_started boolean DEFAULT true NOT NULL;
ALTER TABLE public.space_team_setups ADD COLUMN cycle_done boolean DEFAULT true NOT NULL;

-- +goose Down

ALTER TABLE public.space_team_setups DROP COLUMN cycle_done;
ALTER TABLE public.space_team_setups DROP COLUMN cycle_started;
ALTER TABLE public.space_team_setups DROP COLUMN triage_priority;
