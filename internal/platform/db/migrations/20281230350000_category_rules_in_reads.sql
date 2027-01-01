-- +goose Up
-- Every rule that counts for a channel, its own (place 1) and its category's (place 2). Read this, not either table alone.
CREATE VIEW public.channel_rules WITH (security_invoker = true) AS
  SELECT conversation_id, 1 AS place, role_id, user_id, allow, deny FROM public.permissions WHERE conversation_id IS NOT NULL
  UNION ALL
  SELECT c.id, 2, r.role_id, r.user_id, r.allow, r.deny
    FROM public.space_conversations c JOIN public.space_category_permissions r ON r.category_id = c.category_id;

-- Who may read a channel, for searches, pushes and report review. The same order as channelFor in space_access.go:
-- the channel's own rules, then its category's, then what the person's roles allow.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_can_read_space_conversation(candidate_conversation_id text, candidate_user_id text) RETURNS boolean
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
DECLARE
    conversation record;
    member_role text;
    everyone_role_id uuid;
    held_role_ids uuid[];
    is_administrator boolean;
    base_read boolean;
    ruled_read boolean;
BEGIN
    IF candidate_conversation_id IS NULL OR candidate_user_id IS NULL THEN
        RETURN false;
    END IF;
    IF misty_run_hides('channel', candidate_conversation_id, candidate_user_id) THEN
        RETURN false;
    END IF;
    SELECT c.space_id, c.audience INTO conversation
      FROM space_conversations c JOIN spaces s ON s.id = c.space_id AND s.lifecycle_state = 'active'
     WHERE c.id = candidate_conversation_id;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    SELECT sm.role INTO member_role FROM space_members sm
     WHERE sm.space_id = conversation.space_id AND sm.user_id = candidate_user_id;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    IF EXISTS (SELECT 1 FROM spaces s WHERE s.id = conversation.space_id AND s.require_second_factor)
       AND NOT EXISTS (SELECT 1 FROM account_second_factors f
                        WHERE f.user_id = candidate_user_id AND f.confirmed_at IS NOT NULL) THEN
        RETURN false;
    END IF;
    SELECT r.id INTO everyone_role_id FROM space_roles r
     WHERE r.space_id = conversation.space_id AND r.is_default;
    SELECT COALESCE(array_agg(r.id), '{}'::uuid[]),
           COALESCE(bool_or('administrator' = ANY(r.permissions)), false),
           COALESCE(bool_or('messages.read' = ANY(r.permissions)), false) OR everyone_role_id IS NULL
      INTO held_role_ids, is_administrator, base_read
      FROM space_roles r
     WHERE r.space_id = conversation.space_id AND (r.is_default OR EXISTS (
         SELECT 1 FROM space_member_roles mr
          WHERE mr.space_id = r.space_id AND mr.user_id = candidate_user_id AND mr.role_id = r.id));
    IF conversation.audience <> 'space' THEN
        RETURN (member_role = 'owner' OR is_administrator OR base_read) AND EXISTS (
            SELECT 1 FROM space_conversation_members cm
             WHERE cm.conversation_id = candidate_conversation_id AND cm.user_id = candidate_user_id);
    END IF;
    IF member_role = 'owner' OR is_administrator THEN
        RETURN true;
    END IF;

    -- The closest rule decides: channel before category, then the person, their roles and everyone. Allow beats deny.
    SELECT 'messages.read' = ANY(rule.allow) INTO ruled_read
      FROM channel_rules rule
     WHERE rule.conversation_id = candidate_conversation_id
       AND (rule.user_id = candidate_user_id OR rule.role_id = ANY(held_role_ids))
       AND ('messages.read' = ANY(rule.allow) OR 'messages.read' = ANY(rule.deny))
     ORDER BY rule.place,
              CASE WHEN rule.user_id IS NOT NULL THEN 1 WHEN rule.role_id IS DISTINCT FROM everyone_role_id THEN 2 ELSE 3 END,
              ('messages.read' = ANY(rule.allow)) DESC
     LIMIT 1;
    RETURN COALESCE(ruled_read, base_read);
END $$;
-- +goose StatementEnd

-- What counts as open to the whole Space: whether an agent asks before repeating it, and what memory may read.
-- +goose StatementBegin
DO $$ DECLARE f regprocedure; BEGIN
  FOREACH f IN ARRAY ARRAY['public.misty_open_place(text,text)', 'public.misty_memory_places(text[])']::regprocedure[] LOOP
    IF pg_get_functiondef(f) !~ 'FROM permissions o' THEN
      RAISE EXCEPTION '% no longer reads the channel rules as expected', f;
    END IF;
    EXECUTE replace(pg_get_functiondef(f), 'FROM permissions o', 'FROM channel_rules o');
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Kept: without it, people search channels their category closes to them.
SELECT 1;
