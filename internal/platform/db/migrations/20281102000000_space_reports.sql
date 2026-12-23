-- +goose Up

-- conversation_id and message_id have no foreign key: a report outlives the chat and message it is about.
CREATE TABLE public.space_reports (
    seq bigint GENERATED ALWAYS AS IDENTITY,
    id text NOT NULL,
    space_id text NOT NULL,
    conversation_id text,
    private boolean NOT NULL,
    message_id text,
    message jsonb,
    reporter_user_id text,
    reported_user_id text NOT NULL,
    reason text NOT NULL,
    note text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'open'::text NOT NULL,
    settled_by text,
    settled_by_user_id text,
    settled_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_reports_pkey PRIMARY KEY (id),
    CONSTRAINT space_reports_seq_key UNIQUE (seq),
    CONSTRAINT space_reports_message_check CHECK (((message_id IS NULL) = (message IS NULL))),
    CONSTRAINT space_reports_note_check CHECK ((char_length(note) <= 1000)),
    CONSTRAINT space_reports_reason_check CHECK ((reason = ANY (ARRAY['spam'::text, 'harassment'::text, 'hate'::text, 'sexual'::text, 'violence'::text, 'self_harm'::text, 'illegal'::text, 'other'::text]))),
    CONSTRAINT space_reports_settled_by_check CHECK ((settled_by = ANY (ARRAY['space'::text, 'operator'::text]))),
    CONSTRAINT space_reports_settled_check CHECK ((((status = 'open'::text) = (settled_at IS NULL)) AND ((settled_at IS NULL) = (settled_by IS NULL)))),
    CONSTRAINT space_reports_status_check CHECK ((status = ANY (ARRAY['open'::text, 'actioned'::text, 'dismissed'::text]))),
    CONSTRAINT space_reports_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE,
    CONSTRAINT space_reports_reporter_user_id_fkey FOREIGN KEY (reporter_user_id) REFERENCES public.users(id) ON DELETE SET NULL,
    CONSTRAINT space_reports_reported_user_id_fkey FOREIGN KEY (reported_user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT space_reports_settled_by_user_id_fkey FOREIGN KEY (settled_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL
);

ALTER TABLE public.space_reports ENABLE ROW LEVEL SECURITY;

ALTER TABLE ONLY public.space_reports FORCE ROW LEVEL SECURITY;

CREATE POLICY space_reports_service ON public.space_reports USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX space_reports_space_idx ON public.space_reports USING btree (space_id, seq DESC);

CREATE INDEX space_reports_reported_idx ON public.space_reports USING btree (reported_user_id);

CREATE INDEX space_reports_reporter_idx ON public.space_reports USING btree (reporter_user_id);

CREATE INDEX space_reports_created_idx ON public.space_reports USING btree (created_at);

CREATE UNIQUE INDEX space_reports_open_message_idx ON public.space_reports USING btree (reporter_user_id, message_id) WHERE ((status = 'open'::text) AND (message_id IS NOT NULL));

CREATE UNIQUE INDEX space_reports_open_person_idx ON public.space_reports USING btree (reporter_user_id, space_id, reported_user_id, private) WHERE ((status = 'open'::text) AND (message_id IS NULL));

-- Holds the reported message's files, so deleting the message does not remove them from storage.
CREATE TABLE public.space_report_files (
    report_id text NOT NULL,
    id text NOT NULL,
    blob_id text NOT NULL,
    display_name text NOT NULL,
    CONSTRAINT space_report_files_pkey PRIMARY KEY (report_id, id),
    CONSTRAINT space_report_files_report_id_fkey FOREIGN KEY (report_id) REFERENCES public.space_reports(id) ON DELETE CASCADE,
    CONSTRAINT space_report_files_blob_id_fkey FOREIGN KEY (blob_id) REFERENCES public.library_blobs(id) ON DELETE CASCADE
);

ALTER TABLE public.space_report_files ENABLE ROW LEVEL SECURITY;

ALTER TABLE ONLY public.space_report_files FORCE ROW LEVEL SECURITY;

CREATE POLICY space_report_files_service ON public.space_report_files USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE INDEX space_report_files_blob_idx ON public.space_report_files USING btree (blob_id);

-- The email that tells the server's owner about new reports belongs to no account.
ALTER TABLE public.email_outbox DROP CONSTRAINT email_outbox_kind_check;

ALTER TABLE public.email_outbox ADD CONSTRAINT email_outbox_kind_check CHECK ((kind = ANY (ARRAY['setup'::text, 'sign_in'::text, 'closed'::text, 'deletion_warning'::text, 'invitation'::text, 'confirm_email'::text, 'new_sign_in'::text, 'session_revoked'::text, 'password_reset'::text, 'password_reset_google'::text, 'new_reports'::text])));

ALTER TABLE public.email_outbox DROP CONSTRAINT email_outbox_check2;

ALTER TABLE public.email_outbox ADD CONSTRAINT email_outbox_check2 CHECK (((kind = ANY (ARRAY['invitation'::text, 'confirm_email'::text, 'new_reports'::text])) OR (user_id IS NOT NULL)));

CREATE UNIQUE INDEX email_outbox_new_reports ON public.email_outbox USING btree (kind) WHERE ((kind = 'new_reports'::text) AND (state = 'pending'::text));
