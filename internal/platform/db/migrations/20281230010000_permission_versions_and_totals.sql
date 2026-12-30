-- +goose Up
-- A Space's access version changes with everything that decides who may do what in it. Every copy of the server keeps that in
-- memory and asks for the version before it trusts it. The number comes from a sequence, so one that was rolled back is never
-- used again for something else.
CREATE SEQUENCE public.space_access_versions;
ALTER TABLE public.spaces ADD COLUMN access_version bigint DEFAULT nextval('public.space_access_versions') NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION public.misty_space_access_changed() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
BEGIN
    IF TG_ARGV[0] = 'space' THEN
        UPDATE spaces SET access_version = nextval('space_access_versions')
         WHERE id IN (SELECT DISTINCT space_id FROM changed);
    ELSE
        UPDATE spaces SET access_version = nextval('space_access_versions')
         WHERE id IN (SELECT DISTINCT c.space_id FROM changed JOIN space_conversations c ON c.id = changed.conversation_id);
    END IF;
    RETURN NULL;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_space_access_updated() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
BEGIN
    UPDATE spaces SET access_version = nextval('space_access_versions') WHERE id IN (OLD.space_id, NEW.space_id);
    RETURN NULL;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE
    target record;
BEGIN
    FOR target IN SELECT * FROM (VALUES
        ('space_members', 'space'), ('space_roles', 'space'), ('space_member_roles', 'space'), ('space_conversations', 'space'),
        ('space_conversation_members', 'channel'), ('space_conversation_overwrites', 'channel')) AS t(name, by_what)
    LOOP
        EXECUTE format('CREATE TRIGGER %1$s_access_added AFTER INSERT ON public.%1$s REFERENCING NEW TABLE AS changed
            FOR EACH STATEMENT EXECUTE FUNCTION public.misty_space_access_changed(%2$L)', target.name, target.by_what);
        EXECUTE format('CREATE TRIGGER %1$s_access_removed AFTER DELETE ON public.%1$s REFERENCING OLD TABLE AS changed
            FOR EACH STATEMENT EXECUTE FUNCTION public.misty_space_access_changed(%2$L)', target.name, target.by_what);
    END LOOP;
    FOR target IN SELECT * FROM (VALUES ('space_roles'), ('space_member_roles')) AS t(name) LOOP
        EXECUTE format('CREATE TRIGGER %1$s_access_updated AFTER UPDATE ON public.%1$s
            FOR EACH ROW EXECUTE FUNCTION public.misty_space_access_updated()', target.name);
    END LOOP;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER space_members_access_updated AFTER UPDATE OF role ON public.space_members
    FOR EACH ROW WHEN (OLD.role IS DISTINCT FROM NEW.role) EXECUTE FUNCTION public.misty_space_access_updated();
CREATE TRIGGER space_conversations_access_updated AFTER UPDATE OF kind, audience, left_at ON public.space_conversations
    FOR EACH ROW WHEN ((OLD.kind, OLD.audience, OLD.left_at) IS DISTINCT FROM (NEW.kind, NEW.audience, NEW.left_at))
    EXECUTE FUNCTION public.misty_space_access_updated();
CREATE TRIGGER space_conversation_overwrites_access_updated AFTER UPDATE ON public.space_conversation_overwrites
    REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION public.misty_space_access_changed('channel');

-- Running totals of what an account keeps, so nothing has to add up years of messages to know them.
CREATE TABLE public.account_totals (
    user_id text NOT NULL PRIMARY KEY REFERENCES public.users(id) ON DELETE CASCADE,
    message_bytes bigint DEFAULT 0 NOT NULL,
    turn_bytes bigint DEFAULT 0 NOT NULL
);
ALTER TABLE public.account_totals ENABLE ROW LEVEL SECURITY;
ALTER TABLE ONLY public.account_totals FORCE ROW LEVEL SECURITY;
CREATE POLICY account_totals_service ON public.account_totals
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

INSERT INTO public.account_totals (user_id, message_bytes, turn_bytes)
SELECT u.id,
    COALESCE((SELECT sum(octet_length(m.content::text)) FROM public.space_messages m WHERE m.sender_user_id = u.id), 0),
    COALESCE((SELECT sum(t.byte_size) FROM public.owner_agent_turns t WHERE t.owner_user_id = u.id), 0)
FROM public.users u;

-- +goose StatementBegin
CREATE FUNCTION public.misty_count_account_total() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
DECLARE
    owner text;
    owner_before text;
    change bigint := 0;
BEGIN
    IF TG_TABLE_NAME = 'space_messages' THEN
        IF TG_OP <> 'INSERT' THEN owner_before := OLD.sender_user_id; change := change - octet_length(OLD.content::text); END IF;
        IF TG_OP <> 'DELETE' THEN owner := NEW.sender_user_id; change := change + octet_length(NEW.content::text); END IF;
        owner := COALESCE(owner, owner_before);
        IF owner IS NULL OR change = 0 THEN RETURN NULL; END IF;
        IF change < 0 THEN
            UPDATE account_totals SET message_bytes = GREATEST(message_bytes + change, 0) WHERE user_id = owner;
        ELSE
            INSERT INTO account_totals AS t (user_id, message_bytes) VALUES (owner, change)
                ON CONFLICT (user_id) DO UPDATE SET message_bytes = t.message_bytes + EXCLUDED.message_bytes;
        END IF;
    ELSE
        IF TG_OP <> 'INSERT' THEN owner := OLD.owner_user_id; change := change - OLD.byte_size; END IF;
        IF TG_OP <> 'DELETE' THEN owner := NEW.owner_user_id; change := change + NEW.byte_size; END IF;
        IF change = 0 THEN RETURN NULL; END IF;
        IF change < 0 THEN
            UPDATE account_totals SET turn_bytes = GREATEST(turn_bytes + change, 0) WHERE user_id = owner;
        ELSE
            INSERT INTO account_totals AS t (user_id, turn_bytes) VALUES (owner, change)
                ON CONFLICT (user_id) DO UPDATE SET turn_bytes = t.turn_bytes + EXCLUDED.turn_bytes;
        END IF;
    END IF;
    RETURN NULL;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER space_messages_counted AFTER INSERT OR DELETE OR UPDATE OF content ON public.space_messages
    FOR EACH ROW EXECUTE FUNCTION public.misty_count_account_total();
CREATE TRIGGER owner_agent_turns_counted AFTER INSERT OR DELETE OR UPDATE OF byte_size ON public.owner_agent_turns
    FOR EACH ROW EXECUTE FUNCTION public.misty_count_account_total();

-- An email goes out as soon as it is written down, instead of at the next look.
CREATE TRIGGER email_outbox_insert_notify AFTER INSERT ON public.email_outbox FOR EACH STATEMENT EXECUTE FUNCTION public.misty_notify_worker_queue('email');

-- +goose Down
DROP TRIGGER email_outbox_insert_notify ON public.email_outbox;
DROP TRIGGER owner_agent_turns_counted ON public.owner_agent_turns;
DROP TRIGGER space_messages_counted ON public.space_messages;
DROP FUNCTION public.misty_count_account_total();
DROP TABLE public.account_totals;
-- +goose StatementBegin
DO $$
DECLARE
    target record;
BEGIN
    FOR target IN SELECT tgname, tgrelid::regclass AS name FROM pg_trigger WHERE tgname ~ '_access_(added|removed|updated)$' LOOP
        EXECUTE format('DROP TRIGGER %I ON %s', target.tgname, target.name);
    END LOOP;
END
$$;
-- +goose StatementEnd
DROP FUNCTION public.misty_space_access_changed();
DROP FUNCTION public.misty_space_access_updated();
ALTER TABLE public.spaces DROP COLUMN access_version;
DROP SEQUENCE public.space_access_versions;
