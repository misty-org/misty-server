-- +goose Up

-- A Bot has one chat, the one its record names. What was said in its other ones moves there. A chat of a group stays,
-- because the group shows what is reported in it, and so does one its owner archived.
CREATE TEMPORARY TABLE bot_side_chats ON COMMIT DROP AS
    SELECT c.owner_user_id, c.id, b.id AS bot_id, b.thread_id AS main_id, c.last_text, c.last_from, c.last_at, c.read_at
    FROM public.owner_bot_conversations c JOIN public.owner_bots b ON b.id = c.bot_id AND b.owner_user_id = c.owner_user_id
    WHERE c.group_id = '' AND c.archived_at IS NULL AND c.id <> b.thread_id AND char_length(b.thread_id) BETWEEN 1 AND 128;

INSERT INTO public.owner_bot_conversations(owner_user_id, id, bot_id)
    SELECT DISTINCT owner_user_id, main_id, bot_id FROM bot_side_chats
    ON CONFLICT DO NOTHING;
UPDATE public.owner_bot_conversations m SET last_text = s.last_text, last_from = s.last_from, last_at = s.last_at, read_at = s.read_at
    FROM (SELECT DISTINCT ON (owner_user_id, main_id) * FROM bot_side_chats WHERE last_text <> ''
        ORDER BY owner_user_id, main_id, last_at DESC) s
    WHERE m.owner_user_id = s.owner_user_id AND m.id = s.main_id AND (m.last_text = '' OR m.last_at < s.last_at);
-- A chat that never ends has no subject. It is called what its Bot is called.
UPDATE public.owner_bot_conversations c SET title = '', archived_at = NULL
    FROM public.owner_bots b WHERE b.id = c.bot_id AND b.owner_user_id = c.owner_user_id AND b.thread_id = c.id;

INSERT INTO public.owner_agent_sessions(id, server_id, owner_user_id, workspace_id, device_id, engine_id, title)
    SELECT DISTINCT ON (s.main_id) s.main_id, a.server_id, a.owner_user_id, a.workspace_id, a.device_id, a.engine_id, b.name
    FROM bot_side_chats s
        JOIN public.owner_agent_sessions a ON a.id = s.id AND a.owner_user_id = s.owner_user_id
        JOIN public.owner_bots b ON b.id = s.bot_id
    ORDER BY s.main_id, a.updated_at DESC
    ON CONFLICT DO NOTHING;
UPDATE public.owner_agent_sessions a SET archived_at = NULL
    FROM bot_side_chats s WHERE a.id = s.main_id AND a.owner_user_id = s.owner_user_id AND a.archived_at IS NOT NULL;

-- change is new, so a device that has read the chat asks for these too.
UPDATE public.owner_agent_turns t SET session_id = s.main_id, change = nextval('public.owner_agent_turns_change_seq'::regclass),
        document = jsonb_set(t.document, '{run,session_id}', to_jsonb(s.main_id), false)
    FROM bot_side_chats s JOIN public.owner_agent_sessions a ON a.id = s.main_id AND a.owner_user_id = s.owner_user_id
    WHERE t.session_id = s.id AND t.owner_user_id = s.owner_user_id
        AND NOT EXISTS (SELECT 1 FROM public.owner_agent_turns o WHERE o.session_id = s.main_id AND o.id = t.id);
UPDATE public.owner_bot_jobs j SET session_id = s.main_id
    FROM bot_side_chats s WHERE j.session_id = s.id AND j.owner_user_id = s.owner_user_id;
UPDATE public.owner_runs r SET session_id = s.main_id
    FROM bot_side_chats s WHERE r.session_id = s.id AND r.owner_user_id = s.owner_user_id;
UPDATE public.owner_bot_questions q SET session_id = s.main_id
    FROM bot_side_chats s WHERE q.session_id = s.id AND q.owner_user_id = s.owner_user_id;
-- A waiting message was signed for the chat it was written in, so it can't be moved.
UPDATE public.owner_queued_messages q SET state = 'refused', refusal = 'This Bot has one chat now. Send it again there.'
    FROM bot_side_chats s WHERE q.session_id = s.id AND q.owner_user_id = s.owner_user_id AND q.state = 'waiting';

-- What memory learned from a chat keeps pointing at it.
UPDATE public.memory_fact_sources f SET place_id = s.main_id
    FROM bot_side_chats s JOIN public.memory_facts m ON m.owner_user_id = s.owner_user_id
    WHERE f.fact_id = m.id AND f.kind = 'chat' AND f.item_id <> '' AND f.place_id = s.id AND NOT EXISTS (
        SELECT 1 FROM public.memory_fact_sources o
        WHERE o.fact_id = f.fact_id AND o.kind = 'chat' AND o.place_id = s.main_id AND o.item_id = f.item_id);
UPDATE public.memory_events e SET source_id = n.main_id
    FROM (SELECT DISTINCT ON (s.owner_user_id, s.main_id) o.id, s.owner_user_id, s.main_id
        FROM bot_side_chats s JOIN public.memory_events o ON o.owner_user_id = s.owner_user_id AND o.kind = 'chat' AND o.source_id = s.id
        WHERE o.forgotten_at IS NULL ORDER BY s.owner_user_id, s.main_id, o.happened_at DESC) n
    WHERE e.id = n.id AND NOT EXISTS (
        SELECT 1 FROM public.memory_events o WHERE o.owner_user_id = n.owner_user_id AND o.kind = 'chat' AND o.source_id = n.main_id);
DELETE FROM public.memory_events e USING bot_side_chats s
    WHERE e.owner_user_id = s.owner_user_id AND e.kind = 'chat' AND e.source_id = s.id AND e.forgotten_at IS NULL;

DELETE FROM public.owner_bot_conversations c USING bot_side_chats s WHERE c.owner_user_id = s.owner_user_id AND c.id = s.id;
DELETE FROM public.owner_agent_sessions a USING bot_side_chats s
    WHERE a.id = s.id AND a.owner_user_id = s.owner_user_id
        AND NOT EXISTS (SELECT 1 FROM public.owner_agent_turns t WHERE t.session_id = a.id);

-- +goose Down

-- Which chat a turn came from isn't kept, so they stay together.
SELECT 1;
