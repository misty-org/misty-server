-- +goose Up

-- Milestone 2: Device trust confirmation (two named keys per device: user-present + background),
-- server-side unconfirmed device gate, device removal/revocation log, Stop all Bots control,
-- and 24-hour lost-last-device recovery.

ALTER TABLE public.account_devices
    ADD COLUMN confirmed_at timestamp with time zone,
    ADD COLUMN confirmed_by_device_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN user_present_jkt text DEFAULT ''::text NOT NULL,
    ADD COLUMN user_present_jwk jsonb DEFAULT '{}'::jsonb NOT NULL,
    ADD COLUMN background_jkt text DEFAULT ''::text NOT NULL,
    ADD COLUMN background_jwk jsonb DEFAULT '{}'::jsonb NOT NULL,
    ADD COLUMN capabilities jsonb DEFAULT '{}'::jsonb NOT NULL,
    ADD COLUMN revoked_at timestamp with time zone,
    ADD CONSTRAINT account_devices_confirmed_by_check CHECK ((char_length(confirmed_by_device_id) <= 128)),
    ADD CONSTRAINT account_devices_user_present_jkt_check CHECK (((user_present_jkt = ''::text) OR (user_present_jkt ~ '^[A-Za-z0-9_-]{43}$'::text))),
    ADD CONSTRAINT account_devices_background_jkt_check CHECK (((background_jkt = ''::text) OR (background_jkt ~ '^[A-Za-z0-9_-]{43}$'::text))),
    ADD CONSTRAINT account_devices_user_present_jwk_check CHECK ((jsonb_typeof(user_present_jwk) = 'object'::text)),
    ADD CONSTRAINT account_devices_background_jwk_check CHECK ((jsonb_typeof(background_jwk) = 'object'::text)),
    ADD CONSTRAINT account_devices_capabilities_check CHECK ((jsonb_typeof(capabilities) = 'object'::text));

UPDATE public.account_devices SET confirmed_at = created_at WHERE confirmed_at IS NULL;

ALTER TABLE public.sessions
    ADD COLUMN device_confirmed_at timestamp with time zone;

UPDATE public.sessions SET device_confirmed_at = created_at WHERE device_confirmed_at IS NULL;

CREATE TABLE public.account_device_confirmations (
    id text NOT NULL,
    user_id text NOT NULL,
    target_device_id text NOT NULL,
    target_name text NOT NULL,
    target_platform text NOT NULL,
    user_present_jkt text NOT NULL,
    user_present_jwk jsonb NOT NULL,
    background_jkt text DEFAULT ''::text NOT NULL,
    background_jwk jsonb DEFAULT '{}'::jsonb NOT NULL,
    short_code_hash text NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    confirmed_by_device_id text DEFAULT ''::text NOT NULL,
    signed_note text DEFAULT ''::text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    confirmed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT account_device_confirmations_pkey PRIMARY KEY (id),
    CONSTRAINT account_device_confirmations_id_check CHECK ((id ~ '^[A-Za-z0-9_-]{16,128}$'::text)),
    CONSTRAINT account_device_confirmations_target_device_check CHECK ((target_device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text)),
    CONSTRAINT account_device_confirmations_platform_check CHECK ((target_platform = ANY (ARRAY['macos'::text, 'windows'::text, 'linux'::text, 'ios'::text, 'android'::text]))),
    CONSTRAINT account_device_confirmations_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'confirmed'::text, 'refused'::text, 'expired'::text]))),
    CONSTRAINT account_device_confirmations_attempts_check CHECK (((attempts >= 0) AND (attempts <= 10))),
    CONSTRAINT account_device_confirmations_signed_note_check CHECK ((octet_length(signed_note) <= 8192)),
    CONSTRAINT account_device_confirmations_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.account_device_confirmations ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.account_device_confirmations FORCE ROW LEVEL SECURITY;

CREATE POLICY account_device_confirmations_service ON public.account_device_confirmations
    USING (public.misty_rls_is_service())
    WITH CHECK (public.misty_rls_is_service());

CREATE INDEX account_device_confirmations_user_idx ON public.account_device_confirmations USING btree (user_id, created_at DESC);
CREATE INDEX account_device_confirmations_target_idx ON public.account_device_confirmations USING btree (user_id, target_device_id, state);

CREATE TABLE public.account_device_revocations (
    user_id text NOT NULL,
    device_id text NOT NULL,
    revoked_by_device_id text DEFAULT ''::text NOT NULL,
    signed_note text DEFAULT ''::text NOT NULL,
    revoked_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT account_device_revocations_pkey PRIMARY KEY (user_id, device_id),
    CONSTRAINT account_device_revocations_device_check CHECK ((device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text)),
    CONSTRAINT account_device_revocations_signed_note_check CHECK ((octet_length(signed_note) <= 8192)),
    CONSTRAINT account_device_revocations_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.account_device_revocations ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.account_device_revocations FORCE ROW LEVEL SECURITY;

CREATE POLICY account_device_revocations_service ON public.account_device_revocations
    USING (public.misty_rls_is_service())
    WITH CHECK (public.misty_rls_is_service());

CREATE TABLE public.account_recovery_requests (
    id text NOT NULL,
    user_id text NOT NULL,
    new_device_id text NOT NULL,
    new_device_name text NOT NULL,
    new_device_platform text NOT NULL,
    user_present_jkt text NOT NULL,
    user_present_jwk jsonb NOT NULL,
    background_jkt text DEFAULT ''::text NOT NULL,
    background_jwk jsonb DEFAULT '{}'::jsonb NOT NULL,
    state text DEFAULT 'waiting'::text NOT NULL,
    ready_at timestamp with time zone NOT NULL,
    completed_at timestamp with time zone,
    canceled_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT account_recovery_requests_pkey PRIMARY KEY (id),
    CONSTRAINT account_recovery_requests_id_check CHECK ((id ~ '^[A-Za-z0-9_-]{16,128}$'::text)),
    CONSTRAINT account_recovery_requests_device_check CHECK ((new_device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text)),
    CONSTRAINT account_recovery_requests_platform_check CHECK ((new_device_platform = ANY (ARRAY['macos'::text, 'windows'::text, 'linux'::text, 'ios'::text, 'android'::text]))),
    CONSTRAINT account_recovery_requests_state_check CHECK ((state = ANY (ARRAY['waiting'::text, 'completed'::text, 'canceled'::text]))),
    CONSTRAINT account_recovery_requests_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.account_recovery_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.account_recovery_requests FORCE ROW LEVEL SECURITY;

CREATE POLICY account_recovery_requests_service ON public.account_recovery_requests
    USING (public.misty_rls_is_service())
    WITH CHECK (public.misty_rls_is_service());

CREATE INDEX account_recovery_requests_user_idx ON public.account_recovery_requests USING btree (user_id, state, ready_at);

CREATE TABLE public.account_bot_controls (
    user_id text NOT NULL,
    stop_all_bots_epoch bigint DEFAULT 0 NOT NULL,
    stop_all_bots_at timestamp with time zone,
    bots_require_reconfirm boolean DEFAULT false NOT NULL,
    bot_to_bot_enabled boolean DEFAULT true NOT NULL,
    global_daily_minutes_limit integer DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT account_bot_controls_pkey PRIMARY KEY (user_id),
    CONSTRAINT account_bot_controls_epoch_check CHECK ((stop_all_bots_epoch >= 0)),
    CONSTRAINT account_bot_controls_minutes_check CHECK (((global_daily_minutes_limit >= 0) AND (global_daily_minutes_limit <= 1440))),
    CONSTRAINT account_bot_controls_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.account_bot_controls ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.account_bot_controls FORCE ROW LEVEL SECURITY;

CREATE POLICY account_bot_controls_service ON public.account_bot_controls
    USING (public.misty_rls_is_service())
    WITH CHECK (public.misty_rls_is_service());

-- +goose Down

DROP TABLE IF EXISTS public.account_bot_controls;
DROP TABLE IF EXISTS public.account_recovery_requests;
DROP TABLE IF EXISTS public.account_device_revocations;
DROP TABLE IF EXISTS public.account_device_confirmations;

ALTER TABLE public.sessions
    DROP COLUMN IF EXISTS device_confirmed_at;

ALTER TABLE public.account_devices
    DROP CONSTRAINT IF EXISTS account_devices_capabilities_check,
    DROP CONSTRAINT IF EXISTS account_devices_background_jwk_check,
    DROP CONSTRAINT IF EXISTS account_devices_user_present_jwk_check,
    DROP CONSTRAINT IF EXISTS account_devices_background_jkt_check,
    DROP CONSTRAINT IF EXISTS account_devices_user_present_jkt_check,
    DROP CONSTRAINT IF EXISTS account_devices_confirmed_by_check,
    DROP COLUMN IF EXISTS revoked_at,
    DROP COLUMN IF EXISTS capabilities,
    DROP COLUMN IF EXISTS background_jwk,
    DROP COLUMN IF EXISTS background_jkt,
    DROP COLUMN IF EXISTS user_present_jwk,
    DROP COLUMN IF EXISTS user_present_jkt,
    DROP COLUMN IF EXISTS confirmed_by_device_id,
    DROP COLUMN IF EXISTS confirmed_at;
