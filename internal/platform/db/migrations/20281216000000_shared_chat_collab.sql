-- +goose Up

-- File attachments, structured turn replies, and emoji reactions on shared workspace turns.
ALTER TABLE public.space_shared_turns
    ADD COLUMN attachments jsonb DEFAULT '[]'::jsonb NOT NULL,
    ADD COLUMN reply_to_turn_id text,
    ADD CONSTRAINT space_shared_turns_attachments_check CHECK (((jsonb_typeof(attachments) = 'array'::text) AND (octet_length((attachments)::text) <= 65536))),
    ADD CONSTRAINT space_shared_turns_reply_to_fkey FOREIGN KEY (reply_to_turn_id) REFERENCES public.space_shared_turns(id) ON DELETE SET NULL;

CREATE INDEX space_shared_turns_reply_to_idx ON public.space_shared_turns USING btree (reply_to_turn_id) WHERE (reply_to_turn_id IS NOT NULL);

-- Link uploaded Space attachments to the shared workspace turn they belong to so Space members can download them.
ALTER TABLE public.space_message_attachments
    ADD COLUMN shared_turn_id text,
    ADD CONSTRAINT space_message_attachments_shared_turn_fkey FOREIGN KEY (shared_turn_id) REFERENCES public.space_shared_turns(id) ON DELETE SET NULL;

CREATE INDEX space_message_attachments_shared_turn_idx ON public.space_message_attachments USING btree (shared_turn_id, created_at) WHERE (shared_turn_id IS NOT NULL);

-- Emoji reactions on shared workspace turns, synced across Space members.
CREATE TABLE public.space_shared_turn_reactions (
    turn_id text NOT NULL,
    workspace_id text NOT NULL,
    space_id text NOT NULL,
    user_id text NOT NULL,
    emoji text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_shared_turn_reactions_pkey PRIMARY KEY (turn_id, user_id, emoji),
    CONSTRAINT space_shared_turn_reactions_emoji_check CHECK (((char_length(emoji) >= 1) AND (char_length(emoji) <= 16) AND (octet_length(emoji) <= 64))),
    CONSTRAINT space_shared_turn_reactions_turn_fkey FOREIGN KEY (turn_id) REFERENCES public.space_shared_turns(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_turn_reactions_workspace_fkey FOREIGN KEY (workspace_id) REFERENCES public.space_shared_workspaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_turn_reactions_space_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_shared_turn_reactions_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

CREATE INDEX space_shared_turn_reactions_turn_idx ON public.space_shared_turn_reactions USING btree (turn_id, created_at);
CREATE INDEX space_shared_turn_reactions_workspace_idx ON public.space_shared_turn_reactions USING btree (workspace_id, turn_id);
CREATE INDEX space_shared_turn_reactions_space_idx ON public.space_shared_turn_reactions USING btree (space_id);
CREATE INDEX space_shared_turn_reactions_user_idx ON public.space_shared_turn_reactions USING btree (user_id);

ALTER TABLE public.space_shared_turn_reactions ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.space_shared_turn_reactions FORCE ROW LEVEL SECURITY;
CREATE POLICY space_shared_turn_reactions_member_policy ON public.space_shared_turn_reactions
    USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)))
    WITH CHECK ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_is_space_member(space_id))));

-- +goose Down
DROP TABLE public.space_shared_turn_reactions;

DROP INDEX IF EXISTS public.space_message_attachments_shared_turn_idx;
ALTER TABLE public.space_message_attachments
    DROP CONSTRAINT IF EXISTS space_message_attachments_shared_turn_fkey,
    DROP COLUMN IF EXISTS shared_turn_id;

DROP INDEX IF EXISTS public.space_shared_turns_reply_to_idx;
ALTER TABLE public.space_shared_turns
    DROP CONSTRAINT IF EXISTS space_shared_turns_reply_to_fkey,
    DROP CONSTRAINT IF EXISTS space_shared_turns_attachments_check,
    DROP COLUMN IF EXISTS reply_to_turn_id,
    DROP COLUMN IF EXISTS attachments;
