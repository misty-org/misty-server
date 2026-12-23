-- +goose Up

-- When a turn last changed state, so a notice counts what is new and not what was only saved again.
ALTER TABLE public.owner_agent_turns ADD COLUMN state_at timestamp with time zone DEFAULT now() NOT NULL;

UPDATE public.owner_agent_turns SET state_at = updated_at;

CREATE INDEX owner_agent_turns_state_idx ON public.owner_agent_turns USING btree (owner_user_id, state_at DESC);

-- When the owner last had Misty open on this phone. What agents did before then is not news.
ALTER TABLE public.session_push_targets ADD COLUMN agents_seen_at timestamp with time zone DEFAULT now() NOT NULL;

ALTER TABLE public.session_push_filters ADD COLUMN agents text DEFAULT 'all'::text NOT NULL;

ALTER TABLE public.session_push_filters ADD CONSTRAINT session_push_filters_agents_check CHECK ((agents = ANY (ARRAY['all'::text, 'needs_you'::text, 'off'::text])));

-- The notices on a phone's lock screen: one for each chat and one for all agents.
CREATE TABLE public.push_shown (
    target_id text NOT NULL,
    collapse text NOT NULL,
    alerted_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT push_shown_pkey PRIMARY KEY (target_id, collapse),
    CONSTRAINT push_shown_collapse_check CHECK (((char_length(collapse) >= 1) AND (char_length(collapse) <= 128))),
    CONSTRAINT push_shown_target_id_fkey FOREIGN KEY (target_id) REFERENCES public.session_push_targets(id) ON DELETE CASCADE
);

ALTER TABLE public.push_shown ENABLE ROW LEVEL SECURITY;

ALTER TABLE ONLY public.push_shown FORCE ROW LEVEL SECURITY;

CREATE POLICY push_shown_service ON public.push_shown USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());
