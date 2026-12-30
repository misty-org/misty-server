-- +goose Up

-- Support GitHub and Apple OAuth sign-in flows (matching Google sign-in)
-- and multi-server database-backed emailed OTP sign-in codes with independent per-email rate limits.

ALTER TABLE public.users DROP CONSTRAINT IF EXISTS users_provider_check;
ALTER TABLE public.users ADD CONSTRAINT users_provider_check
    CHECK ((provider = ANY (ARRAY['misty'::text, 'google'::text, 'github'::text, 'apple'::text])));

ALTER TABLE public.users DROP CONSTRAINT IF EXISTS users_provider_identity_check;
ALTER TABLE public.users ADD CONSTRAINT users_provider_identity_check
    CHECK (
        ((provider = 'misty'::text) AND (provider_subject IS NULL))
        OR (
            (provider = ANY (ARRAY['google'::text, 'github'::text, 'apple'::text]))
            AND (password_hash = ''::text)
            AND (((provider_subject IS NOT NULL) AND (length(provider_subject) > 0)) OR (lifecycle_state = 'deleted'::text))
        )
    );

CREATE TABLE IF NOT EXISTS public.oauth_sign_in_flows (
    state_hash text PRIMARY KEY,
    provider text NOT NULL CHECK (provider = ANY (ARRAY['github'::text, 'apple'::text])),
    poll_hash text NOT NULL UNIQUE,
    nonce text NOT NULL DEFAULT ''::text,
    verifier text NOT NULL DEFAULT ''::text,
    to_website boolean NOT NULL DEFAULT false,
    phase text NOT NULL DEFAULT 'pending'::text CHECK (phase = ANY (ARRAY['pending'::text, 'started'::text, 'exchanging'::text, 'ready'::text])),
    user_id text REFERENCES public.users(id) ON DELETE CASCADE,
    error_code text NOT NULL DEFAULT ''::text,
    completion_hash text NOT NULL DEFAULT ''::text,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS oauth_sign_in_flows_expiry_idx
    ON public.oauth_sign_in_flows USING btree (expires_at);

ALTER TABLE public.oauth_sign_in_flows ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.oauth_sign_in_flows FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS oauth_sign_in_flows_service ON public.oauth_sign_in_flows;
CREATE POLICY oauth_sign_in_flows_service
    ON public.oauth_sign_in_flows
    USING (public.misty_rls_is_service())
    WITH CHECK (public.misty_rls_is_service());

CREATE TABLE IF NOT EXISTS public.email_sign_in_codes (
    email text PRIMARY KEY,
    code_hash text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS email_sign_in_codes_expiry_idx
    ON public.email_sign_in_codes USING btree (expires_at);

ALTER TABLE public.email_sign_in_codes ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.email_sign_in_codes FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS email_sign_in_codes_service ON public.email_sign_in_codes;
CREATE POLICY email_sign_in_codes_service
    ON public.email_sign_in_codes
    USING (public.misty_rls_is_service())
    WITH CHECK (public.misty_rls_is_service());

-- Separate per-email rate limit table so issuing a new code never resets failed attempt counters or lockouts.
CREATE TABLE IF NOT EXISTS public.email_sign_in_limits (
    email text PRIMARY KEY,
    request_window_start timestamp with time zone NOT NULL DEFAULT now(),
    request_count integer NOT NULL DEFAULT 0,
    attempt_window_start timestamp with time zone NOT NULL DEFAULT now(),
    failed_attempts integer NOT NULL DEFAULT 0,
    locked_until timestamp with time zone,
    updated_at timestamp with time zone NOT NULL DEFAULT now()
);

ALTER TABLE public.email_sign_in_limits ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.email_sign_in_limits FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS email_sign_in_limits_service ON public.email_sign_in_limits;
CREATE POLICY email_sign_in_limits_service
    ON public.email_sign_in_limits
    USING (public.misty_rls_is_service())
    WITH CHECK (public.misty_rls_is_service());

-- +goose Down

DROP TABLE IF EXISTS public.email_sign_in_limits;
DROP TABLE IF EXISTS public.email_sign_in_codes;
DROP TABLE IF EXISTS public.oauth_sign_in_flows;

ALTER TABLE public.users DROP CONSTRAINT IF EXISTS users_provider_identity_check;
ALTER TABLE public.users ADD CONSTRAINT users_provider_identity_check
    CHECK ((((provider = 'misty'::text) AND (provider_subject IS NULL)) OR ((provider = 'google'::text) AND (password_hash = ''::text) AND (((provider_subject IS NOT NULL) AND (length(provider_subject) > 0)) OR (lifecycle_state = 'deleted'::text)))));

ALTER TABLE public.users DROP CONSTRAINT IF EXISTS users_provider_check;
ALTER TABLE public.users ADD CONSTRAINT users_provider_check
    CHECK ((provider = ANY (ARRAY['misty'::text, 'google'::text])));
