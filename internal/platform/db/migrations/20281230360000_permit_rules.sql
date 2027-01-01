-- +goose Up
-- One table holds every stored rule: what a role may do in its Space, what holds in a category and in a channel, and what
-- agents may do. A row belongs to one place, and the closest place that speaks about a right decides.
DROP TRIGGER permissions_access_added ON public.permissions;
DROP TRIGGER permissions_access_updated ON public.permissions;
DROP TRIGGER permissions_access_removed ON public.permissions;
DROP VIEW public.channel_rules;
ALTER TABLE public.permissions RENAME TO permit_rules;
ALTER TABLE public.permit_rules
  ADD COLUMN category_id text REFERENCES public.space_channel_categories(id) ON DELETE CASCADE,
  DROP CONSTRAINT permissions_check1,
  DROP CONSTRAINT permissions_check2,
  ADD CONSTRAINT permit_rules_one_place CHECK (num_nonnulls(conversation_id, category_id, space_id, owner_user_id) = 1),
  ADD CONSTRAINT permit_rules_for_people_or_agents CHECK (CASE
    WHEN page IS NOT NULL THEN rules IS NOT NULL AND num_nonnulls(conversation_id, category_id, role_id, user_id) = 0
    WHEN space_id IS NOT NULL THEN rules IS NULL AND role_id IS NOT NULL AND user_id IS NULL AND deny = '{}'
    ELSE rules IS NULL AND owner_user_id IS NULL AND num_nonnulls(role_id, user_id) = 1 END),
  ADD UNIQUE (space_id, role_id),
  ADD UNIQUE (category_id, role_id),
  ADD UNIQUE (category_id, user_id);

-- A Space without a role for everyone counted as having one with the usual rights. Now the role has to be there.
INSERT INTO public.space_roles (space_id, name, position, permissions, is_default)
  SELECT s.id, 'everyone', 0, ARRAY['messages.read', 'messages.write', 'attachments.upload', 'storage.view_own_usage',
    'artifacts.write', 'messages.react', 'threads.create', 'voice.connect', 'voice.speak', 'voice.video', 'voice.screen',
    'direct.start'], true
    FROM public.spaces s WHERE NOT EXISTS (SELECT 1 FROM public.space_roles r WHERE r.space_id = s.id AND r.is_default);
INSERT INTO public.permit_rules (space_id, role_id, allow) SELECT space_id, id, permissions FROM public.space_roles;
INSERT INTO public.permit_rules (category_id, role_id, user_id, allow, deny)
  SELECT category_id, role_id, user_id, allow, deny FROM public.space_category_permissions;
SET CONSTRAINTS ALL IMMEDIATE;
ALTER TABLE public.space_roles DROP COLUMN permissions;
DROP TABLE public.space_category_permissions;

-- permit_sees is the one rule for who may see something: a Space's own chat ('space'), a channel, a thread (by its first
-- message), a team, a project, a page or a shared workspace. The copy of a Space that the server keeps in memory answers
-- the same for channels (permits.go), and a test holds the two together.
-- +goose StatementBegin
CREATE FUNCTION public.permit_sees(person text, kind text, id text) RETURNS boolean
    LANGUAGE plpgsql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
#variable_conflict use_column
DECLARE
    its_space text;
    let_in boolean; -- it is open, or the person is on its list
    hidden boolean := misty_run_hides(permit_sees.kind, permit_sees.id, person);
    its_channel text; -- of a channel for the whole Space; no rules are set in a direct message or a group
    its_category text;
    is_owner boolean;
    everyone uuid;
    held uuid[];
BEGIN
    CASE permit_sees.kind
    WHEN 'project' THEN
        RETURN NOT hidden AND EXISTS (SELECT 1 FROM space_project_teams t
            WHERE t.project_id = permit_sees.id AND permit_sees(person, 'team', t.team_id));
    WHEN 'thread' THEN
        RETURN NOT hidden AND EXISTS (SELECT 1 FROM space_messages m
            WHERE m.id = permit_sees.id
              AND NOT EXISTS (SELECT 1 FROM space_threads t WHERE t.root_message_id = m.id AND t.is_private
                  AND NOT EXISTS (SELECT 1 FROM space_thread_members l WHERE l.root_message_id = m.id AND l.user_id = person))
              AND CASE WHEN m.conversation_id IS NULL THEN permit_sees(person, 'space', m.space_id)
                  ELSE permit_sees(person, 'channel', m.conversation_id) END);
    WHEN 'space' THEN
        its_space := permit_sees.id;
        let_in := true;
    WHEN 'channel' THEN
        SELECT c.space_id, CASE WHEN c.audience = 'space' THEN c.id END, CASE WHEN c.audience = 'space' THEN c.category_id END,
               c.audience = 'space' OR EXISTS (SELECT 1 FROM space_conversation_members l WHERE l.conversation_id = c.id AND l.user_id = person)
          INTO its_space, its_channel, its_category, let_in
          FROM space_conversations c WHERE c.id = permit_sees.id;
    WHEN 'team' THEN
        SELECT t.space_id, NOT t.private OR EXISTS (SELECT 1 FROM space_team_members l WHERE l.team_id = t.id AND l.user_id = person)
          INTO its_space, let_in
          FROM space_teams t WHERE t.id = permit_sees.id;
    WHEN 'workspace' THEN
        SELECT w.space_id, w.access_scope = 'space' OR w.created_by = person
               OR EXISTS (SELECT 1 FROM space_shared_workspace_members l WHERE l.workspace_id = w.id AND l.user_id = person)
               OR EXISTS (SELECT 1 FROM space_team_members l WHERE l.user_id = person AND (l.team_id = w.owner_team_id
                   OR l.team_id IN (SELECT t.team_id FROM space_shared_workspace_teams t WHERE t.workspace_id = w.id)))
          INTO its_space, let_in
          FROM space_shared_workspaces w WHERE w.id = permit_sees.id;
    WHEN 'page' THEN
        -- Its maker sees it, and the maker of the page it is a part of. Others need everything above it to be shared.
        WITH RECURSIVE above AS (
            SELECT a.id, a.space_id, a.created_by, a.shared, a.page_id IS NOT NULL AS is_part, 0 AS step,
                   COALESCE(a.page_id, a.parent_artifact_id, a.notebook_id) AS next
              FROM space_artifacts a WHERE a.id = permit_sees.id
            UNION ALL
            SELECT a.id, a.space_id, a.created_by, a.shared, b.is_part, b.step + 1,
                   COALESCE(a.page_id, a.parent_artifact_id, a.notebook_id)
              FROM above b JOIN space_artifacts a ON a.id = b.next WHERE b.step < 32
        )
        SELECT min(a.space_id) FILTER (WHERE a.step = 0), bool_or(misty_run_hides('page', a.id, person)),
               bool_and(a.shared OR a.is_part AND a.step = 0) OR bool_or(a.created_by = person AND (a.step = 0 OR a.is_part AND a.step = 1))
          INTO its_space, hidden, let_in
          FROM above a;
    ELSE
        RETURN false;
    END CASE;
    IF hidden IS DISTINCT FROM false OR let_in IS NOT TRUE THEN
        RETURN false;
    END IF;

    SELECT m.role = 'owner' INTO is_owner
      FROM space_members m JOIN spaces s ON s.id = m.space_id AND s.lifecycle_state = 'active'
     WHERE m.space_id = its_space AND m.user_id = person AND (NOT s.require_second_factor OR EXISTS (
         SELECT 1 FROM account_second_factors f WHERE f.user_id = person AND f.confirmed_at IS NOT NULL));
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    IF permit_sees.kind NOT IN ('space', 'channel') OR is_owner THEN
        RETURN true;
    END IF;

    SELECT r.id INTO everyone FROM space_roles r WHERE r.space_id = its_space AND r.is_default;
    held := everyone || ARRAY(SELECT l.role_id FROM space_member_roles l WHERE l.space_id = its_space AND l.user_id = person);
    IF EXISTS (SELECT 1 FROM permit_rules r WHERE r.space_id = its_space AND r.role_id = ANY(held) AND 'administrator' = ANY(r.allow)) THEN
        RETURN true;
    END IF;
    -- The closest rule decides: the channel's, its category's, then the Space's. In one place the person's own comes first,
    -- then their roles', then everyone's. Yes beats no, and nothing said is a no.
    RETURN COALESCE((SELECT 'messages.read' = ANY(r.allow) FROM permit_rules r
        WHERE (r.conversation_id = its_channel OR r.category_id = its_category OR r.space_id = its_space)
          AND (r.user_id = person OR r.role_id = ANY(held)) AND 'messages.read' = ANY(r.allow || r.deny)
        ORDER BY r.conversation_id IS NULL, r.category_id IS NULL, r.user_id IS NULL, r.role_id IS NOT DISTINCT FROM everyone,
                 'messages.read' = ANY(r.allow) DESC
        LIMIT 1), false);
END $$;
-- +goose StatementEnd

-- permit_open holds for what everyone in a Space can open. Only that may be remembered for the whole Space, and an agent
-- asks before it repeats anything else.
-- +goose StatementBegin
CREATE FUNCTION public.permit_open(kind text, id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT CASE permit_open.kind
        WHEN 'channel' THEN EXISTS (SELECT 1 FROM space_conversations c
            JOIN space_roles everyone ON everyone.space_id = c.space_id AND everyone.is_default
            JOIN permit_rules r ON r.space_id = c.space_id AND r.role_id = everyone.id AND r.allow && ARRAY['messages.read', 'administrator']
            WHERE c.id = permit_open.id AND c.audience = 'space' AND NOT EXISTS (SELECT 1 FROM permit_rules closed
                WHERE (closed.conversation_id = c.id OR closed.category_id = c.category_id) AND 'messages.read' = ANY(closed.deny)))
        WHEN 'team' THEN EXISTS (SELECT 1 FROM space_teams t WHERE t.id = permit_open.id AND NOT t.private)
        WHEN 'workspace' THEN EXISTS (SELECT 1 FROM space_shared_workspaces w WHERE w.id = permit_open.id AND w.access_scope = 'space')
        WHEN 'page' THEN (
            WITH RECURSIVE above AS (
                SELECT (a.shared OR a.page_id IS NOT NULL) AND a.trashed_at IS NULL AS open, 0 AS step,
                       COALESCE(a.page_id, a.parent_artifact_id, a.notebook_id) AS next
                  FROM space_artifacts a WHERE a.id = permit_open.id
                UNION ALL
                SELECT a.shared AND a.trashed_at IS NULL, b.step + 1, COALESCE(a.page_id, a.parent_artifact_id, a.notebook_id)
                  FROM above b JOIN space_artifacts a ON a.id = b.next WHERE b.step < 32
            )
            SELECT COALESCE(bool_and(above.open), false) FROM above)
        ELSE false END
$$;
-- +goose StatementEnd

-- The places of some Spaces, or of all, that are open to everyone in them. Pages are walked together, because one
-- question for each is too slow.
DROP FUNCTION public.misty_memory_places(text[]);
-- +goose StatementBegin
CREATE FUNCTION public.permit_open_places(space_ids text[])
    RETURNS TABLE(space_id text, kind text, place_id text, parent_id text, name text, is_group boolean, remember boolean)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    WITH RECURSIVE above AS (
        SELECT a.id AS page, a.id, a.shared AND a.trashed_at IS NULL AS open, 0 AS step, COALESCE(a.parent_artifact_id, a.notebook_id) AS next
          FROM space_artifacts a WHERE (space_ids IS NULL OR a.space_id = ANY(space_ids)) AND a.page_id IS NULL
        UNION ALL
        SELECT b.page, a.id, a.shared AND a.trashed_at IS NULL, b.step + 1, COALESCE(a.page_id, a.parent_artifact_id, a.notebook_id)
          FROM above b JOIN space_artifacts a ON a.id = b.next WHERE b.step < 32
    ), places AS (
        SELECT c.space_id, 'channel' AS kind, c.id AS place_id, '' AS parent_id, c.title AS name, false AS is_group, ARRAY[c.id] AS within
          FROM space_conversations c
         WHERE (space_ids IS NULL OR c.space_id = ANY(space_ids)) AND c.kind = 'text' AND permit_open('channel', c.id)
        UNION ALL
        SELECT t.space_id, 'team', t.id, '', t.name, false, ARRAY[t.id]
          FROM space_teams t WHERE (space_ids IS NULL OR t.space_id = ANY(space_ids)) AND NOT t.private
        UNION ALL
        SELECT a.space_id, 'page', a.id, COALESCE(a.parent_artifact_id, a.notebook_id, ''), a.name, a.notebook, up.within
          FROM (SELECT page, array_agg(id) AS within FROM above GROUP BY page HAVING bool_and(open)) up JOIN space_artifacts a ON a.id = up.page
        UNION ALL
        SELECT w.space_id, 'workspace', w.id, '', w.name, false, ARRAY[w.id]
          FROM space_shared_workspaces w
         WHERE (space_ids IS NULL OR w.space_id = ANY(space_ids)) AND w.archived_at IS NULL AND w.access_scope = 'space'
    )
    SELECT p.space_id, p.kind, p.place_id, p.parent_id, p.name, p.is_group, p.kind <> 'workspace' AND NOT EXISTS (
        SELECT 1 FROM memory_exclusions x WHERE x.kind = p.kind AND x.place_id = ANY(p.within))
      FROM places p
$$;
-- +goose StatementEnd

ALTER POLICY space_conversations_read ON public.space_conversations
  USING (misty_rls_is_service() OR permit_sees(misty_rls_user_id(), 'channel', id));
ALTER POLICY space_conversation_members_read ON public.space_conversation_members
  USING (misty_rls_is_service() OR permit_sees(misty_rls_user_id(), 'channel', conversation_id));
ALTER POLICY space_messages_conversation_policy ON public.space_messages
  USING (misty_rls_is_service() OR permit_sees(misty_rls_user_id(), 'thread', COALESCE(thread_root_id, id)))
  WITH CHECK (misty_rls_is_service() OR permit_sees(misty_rls_user_id(),
    CASE WHEN conversation_id IS NULL THEN 'space' ELSE 'channel' END, COALESCE(conversation_id, space_id)));
-- What hangs on a message is seen with it: the policy of space_messages decides inside these.
ALTER POLICY space_message_attachments_policy ON public.space_message_attachments
  USING (misty_rls_is_service() OR misty_is_space_member(space_id) AND (message_id IS NULL
    OR EXISTS (SELECT 1 FROM public.space_messages m WHERE m.id = message_id)))
  WITH CHECK (misty_rls_is_service() OR misty_is_space_member(space_id) AND (message_id IS NULL
    OR EXISTS (SELECT 1 FROM public.space_messages m WHERE m.id = message_id)));
ALTER POLICY reactions_read ON public.reactions
  USING (misty_rls_is_service() OR misty_is_space_member(space_id)
    AND (message_id IS NULL OR EXISTS (SELECT 1 FROM public.space_messages m WHERE m.id = message_id))
    AND (comment_id IS NULL OR EXISTS (SELECT 1 FROM public.comments c WHERE c.id = comment_id))
    AND (turn_id IS NULL OR EXISTS (SELECT 1 FROM public.space_shared_turns t
      WHERE t.id = turn_id AND permit_sees(misty_rls_user_id(), 'workspace', t.workspace_id))));
ALTER POLICY comments_read ON public.comments
  USING (misty_rls_is_service() OR misty_is_space_member(space_id)
    AND (artifact_id IS NULL OR permit_sees(misty_rls_user_id(), 'page', artifact_id)));
ALTER POLICY space_artifacts_members ON public.space_artifacts
  USING (misty_rls_is_service() OR permit_sees(misty_rls_user_id(), 'page', id));
ALTER POLICY space_artifact_versions_members ON public.space_artifact_versions
  USING (misty_rls_is_service() OR permit_sees(misty_rls_user_id(), 'page', artifact_id));
ALTER POLICY space_team_members_read ON public.space_team_members
  USING (misty_rls_is_service() OR user_id = misty_rls_user_id() OR permit_sees(misty_rls_user_id(), 'team', team_id));
ALTER POLICY space_shared_workspace_teams_access ON public.space_shared_workspace_teams
  USING (misty_rls_is_service() OR permit_sees(misty_rls_user_id(), 'team', team_id));
ALTER POLICY space_shared_workspace_transfers_access ON public.space_shared_workspace_transfers
  USING (misty_rls_is_service() OR misty_rls_user_id() IN (from_user_id, to_user_id)
    OR permit_sees(misty_rls_user_id(), 'team', to_team_id));

DROP FUNCTION public.misty_can_read_space_message(text);
DROP FUNCTION public.misty_is_space_conversation_member(text);
DROP FUNCTION public.misty_can_read_space_conversation(text, text);
DROP FUNCTION public.misty_open_place(text, text);
DROP FUNCTION public.misty_sees_project(text, text);
DROP FUNCTION public.misty_sees_team(text, text);
DROP FUNCTION public.misty_sees_artifact(text, text);
DROP FUNCTION public.misty_sees_shared_workspace(text, text);

-- A channel that moves into a closed category closes with it. Nothing told the server before, so it went on letting
-- people in from memory. Timeouts, archiving and every rule are told here too, so no code has to remember to.
DROP TRIGGER space_members_access_updated ON public.space_members;
CREATE TRIGGER space_members_access_updated AFTER UPDATE OF role, timed_out_until ON public.space_members
  FOR EACH ROW WHEN ((OLD.role, OLD.timed_out_until) IS DISTINCT FROM (NEW.role, NEW.timed_out_until))
  EXECUTE FUNCTION public.misty_space_access_updated();
DROP TRIGGER space_conversations_access_updated ON public.space_conversations;
CREATE TRIGGER space_conversations_access_updated AFTER UPDATE OF kind, audience, left_at, category_id, archived_at ON public.space_conversations
  FOR EACH ROW WHEN ((OLD.kind, OLD.audience, OLD.left_at, OLD.category_id, OLD.archived_at)
    IS DISTINCT FROM (NEW.kind, NEW.audience, NEW.left_at, NEW.category_id, NEW.archived_at))
  EXECUTE FUNCTION public.misty_space_access_updated();
-- +goose StatementBegin
CREATE FUNCTION public.misty_permit_rules_changed() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
BEGIN
    UPDATE spaces SET access_version = nextval('space_access_versions') WHERE id IN (
        SELECT space_id FROM changed WHERE page IS NULL
        UNION SELECT c.space_id FROM changed JOIN space_conversations c ON c.id = changed.conversation_id
        UNION SELECT k.space_id FROM changed JOIN space_channel_categories k ON k.id = changed.category_id);
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER permit_rules_added AFTER INSERT ON public.permit_rules
  REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION public.misty_permit_rules_changed();
CREATE TRIGGER permit_rules_updated AFTER UPDATE ON public.permit_rules
  REFERENCING NEW TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION public.misty_permit_rules_changed();
CREATE TRIGGER permit_rules_removed AFTER DELETE ON public.permit_rules
  REFERENCING OLD TABLE AS changed FOR EACH STATEMENT EXECUTE FUNCTION public.misty_permit_rules_changed();

-- Whoever leaves a Space leaves no rules of their own behind in it, in its categories either.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.misty_space_member_left_channels() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    DELETE FROM permit_rules r WHERE r.user_id = OLD.user_id
       AND (r.conversation_id IN (SELECT c.id FROM space_conversations c WHERE c.space_id = OLD.space_id)
         OR r.category_id IN (SELECT k.id FROM space_channel_categories k WHERE k.space_id = OLD.space_id));
    UPDATE space_conversations c
       SET left_user_id = (SELECT u.id FROM users u WHERE u.id = OLD.user_id), left_at = now(), direct_key = NULL,
           updated_at = now()
     WHERE c.space_id = OLD.space_id AND c.audience = 'direct' AND c.left_at IS NULL
       AND (OLD.user_id = ANY(string_to_array(c.direct_key, ':'))
            OR EXISTS (SELECT 1 FROM space_conversation_members cm
                        WHERE cm.conversation_id = c.id AND cm.user_id = OLD.user_id));
    DELETE FROM space_conversation_members cm USING space_conversations c
     WHERE cm.conversation_id = c.id AND c.space_id = OLD.space_id AND cm.user_id = OLD.user_id;
    DELETE FROM space_conversations c
     WHERE c.space_id = OLD.space_id AND c.audience IN ('direct', 'group')
       AND NOT EXISTS (SELECT 1 FROM space_conversation_members cm WHERE cm.conversation_id = c.id);
    RETURN OLD;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'The old checks are gone; go back by restoring a backup from before'; END $$;
-- +goose StatementEnd
