-- +goose Up

ALTER TABLE public.email_outbox DROP CONSTRAINT email_outbox_kind_check;

ALTER TABLE public.email_outbox ADD CONSTRAINT email_outbox_kind_check CHECK ((kind = ANY (ARRAY['setup'::text, 'sign_in'::text, 'closed'::text, 'deletion_warning'::text, 'invitation'::text, 'confirm_email'::text, 'new_sign_in'::text, 'session_revoked'::text, 'password_reset'::text, 'password_reset_google'::text])));
