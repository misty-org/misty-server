-- +goose Up

-- An ordinary chat asks Bots too. It is no Bot itself, so nobody is named; from_job_id says which of its runs asked.
ALTER TABLE public.owner_bot_exchanges ALTER COLUMN from_bot_id DROP NOT NULL;

-- The group a conversation belongs to. Each Bot of a group has one there, and what it reports is posted in the group.
ALTER TABLE public.owner_bot_conversations ADD COLUMN group_id text DEFAULT ''::text NOT NULL;
CREATE UNIQUE INDEX owner_bot_conversations_group_uidx ON public.owner_bot_conversations USING btree (owner_user_id, group_id, bot_id)
    WHERE (group_id <> ''::text);

-- The Spaces and pages a Bot had read when it said something, so the next Bot in the group keeps to their rules.
ALTER TABLE public.owner_bot_group_messages
    ADD COLUMN taint_sources jsonb DEFAULT '[]'::jsonb NOT NULL,
    ADD CONSTRAINT owner_bot_group_messages_taint_check CHECK ((jsonb_typeof(taint_sources) = 'array'::text));

-- +goose Down

ALTER TABLE public.owner_bot_group_messages DROP COLUMN taint_sources;
DROP INDEX public.owner_bot_conversations_group_uidx;
ALTER TABLE public.owner_bot_conversations DROP COLUMN group_id;
DELETE FROM public.owner_bot_exchanges WHERE from_bot_id IS NULL;
ALTER TABLE public.owner_bot_exchanges ALTER COLUMN from_bot_id SET NOT NULL;
