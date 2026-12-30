-- +goose Up

-- Desktop-initiated QR phone pairing offers with two-digit verification and
-- cryptographic device confirmation (`misty.device.confirm.v1`).

ALTER TABLE public.device_sign_in_requests
    ADD COLUMN target_device_id text DEFAULT ''::text NOT NULL,
    ADD COLUMN target_platform text DEFAULT ''::text NOT NULL,
    ADD COLUMN confirmed_at timestamp with time zone,
    ADD CONSTRAINT device_sign_in_requests_target_device_check CHECK (((target_device_id = ''::text) OR (target_device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text))),
    ADD CONSTRAINT device_sign_in_requests_target_platform_check CHECK ((target_platform = ANY (ARRAY[''::text, 'macos'::text, 'windows'::text, 'linux'::text, 'ios'::text, 'android'::text])));

CREATE TABLE public.device_pairing_offers (
    id text NOT NULL,
    user_id text NOT NULL,
    issuer_device_id text DEFAULT ''::text NOT NULL,
    code_prefix text NOT NULL,
    code_hash text NOT NULL,
    state text DEFAULT 'waiting'::text NOT NULL,
    failed_attempts integer DEFAULT 0 NOT NULL,
    device_sign_in_id_hash text DEFAULT ''::text NOT NULL,
    confirmation_id text DEFAULT ''::text NOT NULL,
    target_device_id text DEFAULT ''::text NOT NULL,
    target_name text DEFAULT ''::text NOT NULL,
    target_platform text DEFAULT ''::text NOT NULL,
    user_present_jkt text DEFAULT ''::text NOT NULL,
    user_present_jwk jsonb DEFAULT '{}'::jsonb NOT NULL,
    background_jkt text DEFAULT ''::text NOT NULL,
    background_jwk jsonb DEFAULT '{}'::jsonb NOT NULL,
    claimed_at timestamp with time zone,
    claim_expires_at timestamp with time zone,
    decided_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT device_pairing_offers_pkey PRIMARY KEY (id),
    CONSTRAINT device_pairing_offers_id_check CHECK ((id ~ '^dp_[A-Za-z0-9_-]{16,128}$'::text)),
    CONSTRAINT device_pairing_offers_code_prefix_check CHECK ((code_prefix ~ '^[ABCDEFGHJKLMNPQRSTUVWXYZ23456789]{4}$'::text)),
    CONSTRAINT device_pairing_offers_code_hash_check CHECK ((code_hash ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT device_pairing_offers_state_check CHECK ((state = ANY (ARRAY['waiting'::text, 'claimed'::text, 'approved'::text, 'refused'::text, 'expired'::text, 'superseded'::text]))),
    CONSTRAINT device_pairing_offers_attempts_check CHECK (((failed_attempts >= 0) AND (failed_attempts <= 5))),
    CONSTRAINT device_pairing_offers_target_device_check CHECK (((target_device_id = ''::text) OR (target_device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text))),
    CONSTRAINT device_pairing_offers_target_platform_check CHECK ((target_platform = ANY (ARRAY[''::text, 'ios'::text, 'android'::text]))),
    CONSTRAINT device_pairing_offers_up_jkt_check CHECK (((user_present_jkt = ''::text) OR (user_present_jkt ~ '^[A-Za-z0-9_-]{43}$'::text))),
    CONSTRAINT device_pairing_offers_bg_jkt_check CHECK (((background_jkt = ''::text) OR (background_jkt ~ '^[A-Za-z0-9_-]{43}$'::text))),
    CONSTRAINT device_pairing_offers_up_jwk_check CHECK ((jsonb_typeof(user_present_jwk) = 'object'::text)),
    CONSTRAINT device_pairing_offers_bg_jwk_check CHECK ((jsonb_typeof(background_jwk) = 'object'::text)),
    CONSTRAINT device_pairing_offers_user_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE
);

ALTER TABLE public.device_pairing_offers ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.device_pairing_offers FORCE ROW LEVEL SECURITY;

CREATE POLICY device_pairing_offers_service ON public.device_pairing_offers
    USING (public.misty_rls_is_service())
    WITH CHECK (public.misty_rls_is_service());

CREATE UNIQUE INDEX device_pairing_offers_waiting_prefix_idx
    ON public.device_pairing_offers USING btree (code_prefix) WHERE (state = 'waiting'::text);
CREATE INDEX device_pairing_offers_user_idx
    ON public.device_pairing_offers USING btree (user_id, created_at DESC);
CREATE INDEX device_pairing_offers_expires_idx
    ON public.device_pairing_offers USING btree (expires_at);

-- +goose Down

DROP TABLE IF EXISTS public.device_pairing_offers;

ALTER TABLE public.device_sign_in_requests
    DROP CONSTRAINT IF EXISTS device_sign_in_requests_target_platform_check,
    DROP CONSTRAINT IF EXISTS device_sign_in_requests_target_device_check,
    DROP COLUMN IF EXISTS confirmed_at,
    DROP COLUMN IF EXISTS target_platform,
    DROP COLUMN IF EXISTS target_device_id;
