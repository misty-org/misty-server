-- +goose Up

-- Which news about tasks reaches a phone, and how early it hears of a due date. The time zone says when its morning is.
ALTER TABLE public.session_push_filters ADD COLUMN tasks text DEFAULT 'all'::text NOT NULL;
ALTER TABLE public.session_push_filters ADD COLUMN due text DEFAULT 'day_before'::text NOT NULL;
ALTER TABLE public.session_push_filters ADD COLUMN timezone text DEFAULT ''::text NOT NULL;

ALTER TABLE public.session_push_filters ADD CONSTRAINT session_push_filters_tasks_check CHECK ((tasks = ANY (ARRAY['all'::text, 'aimed'::text, 'off'::text])));
ALTER TABLE public.session_push_filters ADD CONSTRAINT session_push_filters_due_check CHECK ((due = ANY (ARRAY['off'::text, 'day'::text, 'day_before'::text, 'three_days'::text])));
ALTER TABLE public.session_push_filters ADD CONSTRAINT session_push_filters_timezone_check CHECK ((char_length(timezone) <= 64));

-- When the owner last had Misty open on this phone. Task news from before then is not news.
ALTER TABLE public.session_push_targets ADD COLUMN tasks_seen_at timestamp with time zone DEFAULT now() NOT NULL;

-- What happened to someone's tasks, kept for a day so their phones can count it in one notice.
CREATE TABLE public.task_push_news (
    user_id text NOT NULL,
    task_id text NOT NULL,
    space_id text NOT NULL,
    kind text NOT NULL,
    -- The comment, or the day a due date was told of. It keeps the same news from being told twice.
    about text DEFAULT ''::text NOT NULL,
    days_left integer DEFAULT 0 NOT NULL,
    at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT task_push_news_pkey PRIMARY KEY (user_id, task_id, kind, about),
    CONSTRAINT task_push_news_kind_check CHECK ((kind = ANY (ARRAY['assigned'::text, 'mention'::text, 'comment'::text, 'due'::text]))),
    CONSTRAINT task_push_news_about_check CHECK ((char_length(about) <= 128)),
    CONSTRAINT task_push_news_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE,
    CONSTRAINT task_push_news_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.space_tasks(id) ON DELETE CASCADE,
    CONSTRAINT task_push_news_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE
);

CREATE INDEX task_push_news_at_idx ON public.task_push_news USING btree (at);
CREATE INDEX task_push_news_task_idx ON public.task_push_news USING btree (task_id);
CREATE INDEX task_push_news_space_idx ON public.task_push_news USING btree (space_id);
CREATE INDEX space_tasks_due_idx ON public.space_tasks USING btree (due_on)
    WHERE due_on IS NOT NULL AND assignee_user_id IS NOT NULL AND archived_at IS NULL AND completed_at IS NULL;

ALTER TABLE public.task_push_news ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.task_push_news FORCE ROW LEVEL SECURITY;
CREATE POLICY task_push_news_service ON public.task_push_news USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- +goose Down

DROP INDEX IF EXISTS public.space_tasks_due_idx;
DROP TABLE IF EXISTS public.task_push_news;
ALTER TABLE public.session_push_targets DROP COLUMN IF EXISTS tasks_seen_at;
ALTER TABLE public.session_push_filters DROP COLUMN IF EXISTS timezone;
ALTER TABLE public.session_push_filters DROP COLUMN IF EXISTS due;
ALTER TABLE public.session_push_filters DROP COLUMN IF EXISTS tasks;
