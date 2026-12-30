-- +goose Up

-- Per-owner, per-host notification severity preferences (`host_device_id = ''` is the account default).
-- Used by desktop, host daemon, and mobile push delivery (`TEAM-41`, `TEAM-43`).

CREATE TABLE public.owner_notification_preferences (
    owner_user_id text NOT NULL,
    host_device_id text DEFAULT ''::text NOT NULL,
    severities_json jsonb DEFAULT '{"needs_action":true,"failure":true,"done":true,"info":true}'::jsonb NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_notification_preferences_pkey PRIMARY KEY (owner_user_id, host_device_id),
    CONSTRAINT owner_notification_preferences_host_check CHECK ((length(host_device_id) <= 128)),
    CONSTRAINT owner_notification_preferences_severities_check CHECK (((jsonb_typeof(severities_json) = 'object'::text) AND (octet_length((severities_json)::text) <= 2048))),
    CONSTRAINT owner_notification_preferences_owner_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.owner_notification_preferences ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.owner_notification_preferences FORCE ROW LEVEL SECURITY;

CREATE POLICY owner_notification_preferences_owner ON public.owner_notification_preferences
    USING ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())))
    WITH CHECK ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())));

CREATE INDEX owner_notification_preferences_owner_idx
    ON public.owner_notification_preferences USING btree (owner_user_id, updated_at DESC);

-- +goose Down

DROP TABLE IF EXISTS public.owner_notification_preferences;
