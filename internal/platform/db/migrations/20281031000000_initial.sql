-- +goose Up

-- Fresh installations only. Functions precede the tables and policies that use them.

SET LOCAL check_function_bodies = false;

-- +goose StatementBegin
CREATE FUNCTION public.guard_personal_space() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
  IF OLD.is_personal AND (NOT NEW.is_personal OR NEW.owner_user_id <> OLD.owner_user_id) THEN
    RAISE EXCEPTION 'personal space ownership is fixed' USING ERRCODE='42501';
  END IF;
  IF NEW.is_personal AND NOT OLD.is_personal AND (
    NOT EXISTS (SELECT FROM space_members WHERE space_id=NEW.id AND user_id=NEW.owner_user_id AND role='owner')
    OR EXISTS (SELECT FROM space_members WHERE space_id=NEW.id AND user_id<>NEW.owner_user_id)
    OR EXISTS (SELECT FROM space_invitations WHERE space_id=NEW.id AND consumed_at IS NULL AND revoked_at IS NULL AND expires_at>now())
    OR EXISTS (SELECT FROM space_join_requests WHERE space_id=NEW.id)
  ) THEN
    RAISE EXCEPTION 'space is not private' USING ERRCODE='42501';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.guard_personal_space_access() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
DECLARE
  target spaces%ROWTYPE;
BEGIN
  SELECT * INTO target FROM spaces WHERE id=NEW.space_id FOR SHARE;
  IF target.is_personal THEN
    IF TG_TABLE_NAME='space_members' THEN
      IF NEW.user_id=target.owner_user_id AND NEW.role='owner' THEN RETURN NEW; END IF;
    END IF;
    RAISE EXCEPTION 'personal spaces are owner only' USING ERRCODE='42501';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_assign_space_portrait() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
  IF TG_OP='UPDATE' THEN
    IF NEW.space_id<>OLD.space_id OR (OLD.portrait_slot IS NOT NULL AND NEW.portrait_slot IS DISTINCT FROM OLD.portrait_slot) THEN
      RAISE EXCEPTION 'membership portrait is fixed' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
  END IF;
  PERFORM pg_advisory_xact_lock(hashtext('spaces:people:' || NEW.space_id));
  IF (SELECT count(*) FROM space_members WHERE space_id=NEW.space_id) >= 64 THEN
    RAISE EXCEPTION 'space member limit reached' USING ERRCODE='23514', CONSTRAINT='space_members_human_limit';
  END IF;
  SELECT s INTO STRICT NEW.portrait_slot FROM generate_series(0,63) s
    WHERE NOT EXISTS (SELECT FROM space_members m WHERE m.space_id=NEW.space_id AND m.portrait_slot=s)
    ORDER BY s LIMIT 1;
  RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_can_access_security_domain(candidate_domain_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT EXISTS(
        SELECT 1 FROM security_domains d
        WHERE d.id=candidate_domain_id AND (
            d.owner_user_id=misty_rls_user_id() OR
            (d.space_id IS NOT NULL AND EXISTS(
                SELECT 1 FROM space_members m WHERE m.space_id=d.space_id AND m.user_id=misty_rls_user_id()
            ))
        )
    )
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_can_read_space_conversation(candidate_conversation_id text, candidate_user_id text) RETURNS boolean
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
BEGIN
    IF candidate_conversation_id IS NULL OR candidate_user_id IS NULL THEN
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
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.user_id = candidate_user_id
                  AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.user_id = candidate_user_id
                  AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = ANY(held_role_ids)
                  AND o.role_id IS DISTINCT FROM everyone_role_id AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = ANY(held_role_ids)
                  AND o.role_id IS DISTINCT FROM everyone_role_id AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = everyone_role_id
                  AND 'messages.read' = ANY(o.allow)) THEN
        RETURN true;
    END IF;
    IF EXISTS (SELECT 1 FROM space_conversation_overwrites o
                WHERE o.conversation_id = candidate_conversation_id AND o.role_id = everyone_role_id
                  AND 'messages.read' = ANY(o.deny)) THEN
        RETURN false;
    END IF;
    RETURN base_read;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_can_read_space_message(candidate_message_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT EXISTS (
        SELECT 1 FROM space_messages m
        WHERE m.id = candidate_message_id
          AND (m.conversation_id IS NULL OR misty_can_read_space_conversation(m.conversation_id, misty_rls_user_id()))
    )
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_drop_empty_personal_domain() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'public', 'pg_temp'
    SET "app.rls_mode" TO 'service'
    AS $$
BEGIN
 DELETE FROM security_domains WHERE kind='personal' AND owner_user_id=OLD.id;
 RETURN OLD;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_is_project_member(candidate_project_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public'
    AS $$
    SELECT EXISTS (SELECT 1 FROM project_members m
        JOIN space_members s ON s.space_id = m.space_id AND s.user_id = m.user_id
        WHERE m.project_id = candidate_project_id AND m.user_id = public.misty_rls_user_id())
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_is_space_conversation_member(candidate_conversation_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
    SELECT misty_can_read_space_conversation(candidate_conversation_id, misty_rls_user_id())
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_is_space_member(candidate_space_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'on'
    AS $$
    SELECT EXISTS (
        SELECT 1 FROM space_members
        WHERE space_id=candidate_space_id AND user_id=misty_rls_user_id()
    )
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_is_space_owner(candidate_space_id text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path TO 'public', 'pg_temp'
    SET row_security TO 'on'
    AS $$
    SELECT EXISTS (
        SELECT 1 FROM spaces
        WHERE id=candidate_space_id AND owner_user_id=misty_rls_user_id()
    )
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_notify_worker_queue() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE queue text;
BEGIN
  FOREACH queue IN ARRAY TG_ARGV LOOP
    PERFORM pg_notify('misty_worker_events', queue);
  END LOOP;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_owner_workspaces_immutable_owner() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF NEW.owner_user_id IS DISTINCT FROM OLD.owner_user_id THEN
    RAISE EXCEPTION 'owner_user_id is immutable on owner_workspaces';
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_personal_domain_on_signup() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'public', 'pg_temp'
    SET "app.rls_mode" TO 'service'
    AS $$
BEGIN
 INSERT INTO security_domains(id,kind,owner_user_id)
 VALUES ('domain_'||gen_random_uuid()::text,'personal',NEW.id)
 ON CONFLICT(owner_user_id) WHERE kind='personal' DO NOTHING;
 RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_release_space_portrait() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
BEGIN
  UPDATE space_members SET portrait_slot=OLD.portrait_slot
  WHERE space_id=OLD.space_id AND user_id=(
    SELECT user_id FROM space_members WHERE space_id=OLD.space_id AND portrait_slot IS NULL
    ORDER BY joined_at,user_id LIMIT 1 FOR UPDATE
  ) AND portrait_slot IS NULL;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_rls_email() RETURNS text
    LANGUAGE sql STABLE
    AS $$
    SELECT NULLIF(current_setting('app.current_email', true), '')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_rls_is_service() RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    SELECT misty_rls_mode() = 'service'
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_rls_license_id() RETURNS text
    LANGUAGE sql STABLE
    AS $$
    SELECT NULLIF(current_setting('app.current_license_id', true), '')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_rls_mode() RETURNS text
    LANGUAGE sql STABLE
    AS $$
    SELECT NULLIF(current_setting('app.rls_mode', true), '')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_rls_session_token_hash() RETURNS text
    LANGUAGE sql STABLE
    AS $$
    SELECT NULLIF(current_setting('app.current_session_token_hash', true), '')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_rls_user_id() RETURNS text
    LANGUAGE sql STABLE
    AS $$
    SELECT NULLIF(current_setting('app.current_user_id', true), '')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_session_ended() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'public', 'pg_temp'
    AS $$
BEGIN
    PERFORM pg_notify('misty_space_control',
        '{"kind":"collab.session_ended","session_id":"' || misty_session_public_id(OLD.token_hash) || '"}');
    RETURN OLD;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_session_public_id(token_hash text) RETURNS text
    LANGUAGE sql IMMUTABLE STRICT
    SET search_path TO 'public', 'pg_temp'
    AS $$
    SELECT 'ses_' || left(encode(sha256(convert_to('misty-session-id:' || token_hash, 'UTF8')), 'hex'), 32)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_space_member_joins_group_chats() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    SET row_security TO 'off'
    AS $$
BEGIN
  INSERT INTO space_conversation_members(conversation_id, user_id)
    SELECT c.id, NEW.user_id FROM space_conversations c
    WHERE c.space_id = NEW.space_id AND c.visible_to_space
    ON CONFLICT DO NOTHING;
  RETURN NULL;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_space_member_left() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    DELETE FROM project_members WHERE space_id = OLD.space_id AND user_id = OLD.user_id;
    UPDATE project_members pm SET role = 'admin'
    FROM (SELECT DISTINCT ON (m.project_id) m.project_id, m.user_id FROM project_members m
          WHERE m.space_id = OLD.space_id AND NOT EXISTS (
              SELECT 1 FROM project_members a WHERE a.project_id = m.project_id AND a.role = 'admin')
          ORDER BY m.project_id, m.created_at, m.user_id) heir
    WHERE pm.project_id = heir.project_id AND pm.user_id = heir.user_id;
    DELETE FROM space_join_requests WHERE space_id = OLD.space_id AND user_id = OLD.user_id;
    RETURN OLD;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.misty_space_member_left_channels() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    DELETE FROM space_conversation_overwrites o USING space_conversations c
     WHERE o.conversation_id = c.id AND c.space_id = OLD.space_id AND o.user_id = OLD.user_id;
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

-- +goose StatementBegin
CREATE FUNCTION public.misty_usage_period(anchor timestamp with time zone, at timestamp with time zone) RETURNS date
    LANGUAGE sql STABLE PARALLEL SAFE
    AS $$
  WITH t AS (
    SELECT (at AT TIME ZONE 'UTC')::date AS today,
           date_trunc('month', at AT TIME ZONE 'UTC')::date AS month,
           extract(day FROM anchor AT TIME ZONE 'UTC')::int AS day
  ), candidate AS (
    SELECT today, month, day,
           LEAST(month + (day - 1), (month + interval '1 month' - interval '1 day')::date) AS this_month
    FROM t
  )
  SELECT CASE
    WHEN anchor IS NULL THEN month
    WHEN this_month <= today THEN this_month
    ELSE LEAST((month - interval '1 month')::date + (day - 1), month - 1)
  END FROM candidate
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.refresh_owner_storage_usage(candidate_owner text) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
    INSERT INTO owner_storage_usage(owner_user_id,used_bytes,reserved_bytes,version,updated_at)
    SELECT candidate_owner,
        COALESCE((SELECT SUM(su.used_bytes) FROM spaces s JOIN space_storage_usage su ON su.space_id=s.id
            WHERE s.owner_user_id=candidate_owner AND s.lifecycle_state='active'),0),
        COALESCE((SELECT SUM(su.reserved_bytes) FROM spaces s JOIN space_storage_usage su ON su.space_id=s.id
            WHERE s.owner_user_id=candidate_owner AND s.lifecycle_state='active'),0),
        1,NOW()
    ON CONFLICT(owner_user_id) DO UPDATE SET
        used_bytes=EXCLUDED.used_bytes,
        reserved_bytes=EXCLUDED.reserved_bytes,
        version=owner_storage_usage.version+1,
        updated_at=NOW();
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.sync_owner_storage_after_transfer() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF OLD.owner_user_id IS DISTINCT FROM NEW.owner_user_id THEN
        PERFORM refresh_owner_storage_usage(OLD.owner_user_id);
        PERFORM refresh_owner_storage_usage(NEW.owner_user_id);
    ELSIF OLD.lifecycle_state IS DISTINCT FROM NEW.lifecycle_state THEN
        PERFORM refresh_owner_storage_usage(NEW.owner_user_id);
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION public.sync_owner_storage_from_space_usage() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE candidate_space TEXT; candidate_owner TEXT;
BEGIN
    candidate_space := COALESCE(NEW.space_id,OLD.space_id);
    SELECT owner_user_id INTO candidate_owner FROM spaces WHERE id=candidate_space;
    IF candidate_owner IS NOT NULL THEN PERFORM refresh_owner_storage_usage(candidate_owner); END IF;
    RETURN COALESCE(NEW,OLD);
END
$$;
-- +goose StatementEnd

CREATE TABLE public.abuse_blocks (
    block_key text NOT NULL,
    blocked_until timestamp with time zone NOT NULL,
    block_seconds integer DEFAULT 60 NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT abuse_blocks_block_key_check CHECK (((char_length(block_key) >= 1) AND (char_length(block_key) <= 200))),
    CONSTRAINT abuse_blocks_block_seconds_check CHECK ((block_seconds > 0)),
    CONSTRAINT abuse_blocks_reason_check CHECK ((char_length(reason) <= 120))
);

ALTER TABLE ONLY public.abuse_blocks FORCE ROW LEVEL SECURITY;

CREATE TABLE public.account_backup_codes (
    user_id text NOT NULL,
    code_hash text NOT NULL,
    used_at timestamp with time zone,
    CONSTRAINT account_backup_codes_code_hash_check CHECK ((code_hash ~ '^[0-9a-f]{64}$'::text))
);

ALTER TABLE ONLY public.account_backup_codes FORCE ROW LEVEL SECURITY;

CREATE TABLE public.account_call_sessions (
    room text NOT NULL,
    participant_sid text NOT NULL,
    user_id text NOT NULL,
    joined_at timestamp with time zone NOT NULL,
    left_at timestamp with time zone,
    CONSTRAINT account_call_sessions_order CHECK (((left_at IS NULL) OR (left_at >= joined_at))),
    CONSTRAINT account_call_sessions_participant_sid_check CHECK (((char_length(participant_sid) >= 1) AND (char_length(participant_sid) <= 128))),
    CONSTRAINT account_call_sessions_room_check CHECK (((char_length(room) >= 1) AND (char_length(room) <= 512)))
);

ALTER TABLE ONLY public.account_call_sessions FORCE ROW LEVEL SECURITY;

CREATE TABLE public.account_controls (
    user_id text NOT NULL,
    storage_bytes bigint,
    devices bigint,
    suspended_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    period_anchor timestamp with time zone,
    delete_at timestamp with time zone,
    shared_spaces bigint,
    space_members bigint,
    spaces bigint,
    upload_bytes bigint,
    tasks_per_space bigint,
    call_seconds bigint,
    call_video_height bigint,
    CONSTRAINT account_controls_call_seconds_check CHECK (((call_seconds IS NULL) OR (call_seconds >= 0))),
    CONSTRAINT account_controls_call_video_height_check CHECK (((call_video_height IS NULL) OR (call_video_height > 0))),
    CONSTRAINT account_controls_devices_check CHECK (((devices IS NULL) OR (devices >= 0))),
    CONSTRAINT account_controls_shared_spaces_check CHECK (((shared_spaces IS NULL) OR (shared_spaces >= 0))),
    CONSTRAINT account_controls_space_members_check CHECK (((space_members IS NULL) OR (space_members >= 0))),
    CONSTRAINT account_controls_spaces_check CHECK (((spaces IS NULL) OR (spaces >= 0))),
    CONSTRAINT account_controls_storage_bytes_check CHECK (((storage_bytes IS NULL) OR (storage_bytes >= 0))),
    CONSTRAINT account_controls_tasks_per_space_check CHECK (((tasks_per_space IS NULL) OR (tasks_per_space >= 0))),
    CONSTRAINT account_controls_upload_bytes_check CHECK (((upload_bytes IS NULL) OR (upload_bytes >= 0)))
);

ALTER TABLE ONLY public.account_controls FORCE ROW LEVEL SECURITY;

CREATE TABLE public.account_deletion_requests (
    id text NOT NULL,
    user_id text NOT NULL,
    status text DEFAULT 'processing'::text NOT NULL,
    status_token_hash text NOT NULL,
    purge_after timestamp with time zone NOT NULL,
    provider_revocation_status jsonb DEFAULT '{}'::jsonb NOT NULL,
    last_error_code text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    completed_at timestamp with time zone,
    cleanup_owner text DEFAULT 'go'::text NOT NULL,
    CONSTRAINT account_deletion_requests_cleanup_owner_check CHECK ((cleanup_owner = ANY (ARRAY['go'::text, 'native'::text]))),
    CONSTRAINT account_deletion_requests_status_check CHECK ((status = ANY (ARRAY['processing'::text, 'scheduled'::text, 'completed'::text, 'failed'::text])))
);

ALTER TABLE ONLY public.account_deletion_requests FORCE ROW LEVEL SECURITY;

CREATE TABLE public.account_devices (
    user_id text NOT NULL,
    device_id text NOT NULL,
    name text NOT NULL,
    platform text NOT NULL,
    session_id text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    remote_control boolean DEFAULT false NOT NULL,
    is_main boolean DEFAULT false NOT NULL,
    CONSTRAINT account_devices_device_id_check CHECK ((device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text)),
    CONSTRAINT account_devices_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 64))),
    CONSTRAINT account_devices_platform_check CHECK ((platform = ANY (ARRAY['macos'::text, 'windows'::text, 'linux'::text, 'ios'::text, 'android'::text]))),
    CONSTRAINT account_devices_session_id_check CHECK ((char_length(session_id) <= 128))
);

ALTER TABLE ONLY public.account_devices FORCE ROW LEVEL SECURITY;

CREATE TABLE public.account_notices (
    id text NOT NULL,
    user_id text NOT NULL,
    kind text NOT NULL,
    payload jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    seen_at timestamp with time zone,
    CONSTRAINT account_notices_kind_check CHECK (((kind ~ '^[a-z][a-z_]{0,63}$'::text) AND (kind <> 'personal_space_private'::text)))
);

ALTER TABLE ONLY public.account_notices FORCE ROW LEVEL SECURITY;

CREATE TABLE public.account_second_factors (
    user_id text NOT NULL,
    totp_sealed bytea NOT NULL,
    confirmed_at timestamp with time zone,
    last_step bigint DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT account_second_factors_totp_sealed_check CHECK ((octet_length(totp_sealed) <= 512))
);

ALTER TABLE ONLY public.account_second_factors FORCE ROW LEVEL SECURITY;

CREATE TABLE public.account_setup_keys (
    key_hash text NOT NULL,
    user_id text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    used_at timestamp with time zone,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.account_setup_keys FORCE ROW LEVEL SECURITY;

CREATE TABLE public.account_sign_in_keys (
    user_id text NOT NULL,
    dpop_jkt text NOT NULL,
    name text DEFAULT ''::text NOT NULL,
    client text NOT NULL,
    platform text DEFAULT ''::text NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT account_sign_in_keys_client_check CHECK ((client = ANY (ARRAY['desktop'::text, 'phone'::text, 'web'::text, 'cli'::text]))),
    CONSTRAINT account_sign_in_keys_dpop_jkt_check CHECK ((dpop_jkt ~ '^[A-Za-z0-9_-]{43}$'::text)),
    CONSTRAINT account_sign_in_keys_name_check CHECK ((char_length(name) <= 128)),
    CONSTRAINT account_sign_in_keys_platform_check CHECK ((platform = ANY (ARRAY[''::text, 'macos'::text, 'windows'::text, 'linux'::text, 'ios'::text, 'android'::text, 'web'::text])))
);

ALTER TABLE ONLY public.account_sign_in_keys FORCE ROW LEVEL SECURITY;

CREATE TABLE public.cloud_connections (
    id text NOT NULL,
    user_id text NOT NULL,
    provider text NOT NULL,
    name text NOT NULL,
    account_id text NOT NULL,
    account_display text DEFAULT ''::text NOT NULL,
    credential_ciphertext bytea NOT NULL,
    credential_nonce bytea NOT NULL,
    key_version smallint DEFAULT 1 NOT NULL,
    uses_custom_oauth_client boolean DEFAULT false NOT NULL,
    expires_at timestamp with time zone,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT cloud_connections_provider_check CHECK ((provider = ANY (ARRAY['drive'::text, 'dropbox'::text, 'onedrive'::text])))
);

ALTER TABLE ONLY public.cloud_connections FORCE ROW LEVEL SECURITY;

CREATE TABLE public.collab_documents (
    room_id text NOT NULL,
    state bytea NOT NULL,
    byte_size integer NOT NULL,
    checksum text NOT NULL,
    saved_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT collab_documents_byte_size_check CHECK (((byte_size >= 0) AND (byte_size <= 8388608))),
    CONSTRAINT collab_documents_checksum_check CHECK ((checksum ~ '^[0-9a-f]{64}$'::text))
);

ALTER TABLE ONLY public.collab_documents FORCE ROW LEVEL SECURITY;

CREATE TABLE public.collab_history (
    id text NOT NULL,
    room_id text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    byte_size integer NOT NULL,
    checksum text NOT NULL,
    made_by text DEFAULT ''::text NOT NULL,
    state bytea NOT NULL,
    CONSTRAINT collab_history_byte_size_check CHECK (((byte_size >= 0) AND (byte_size <= 8388608))),
    CONSTRAINT collab_history_checksum_check CHECK ((checksum ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT collab_history_id_check CHECK ((id ~ '^[A-Za-z0-9_-]{1,64}$'::text)),
    CONSTRAINT collab_history_made_by_check CHECK ((char_length(made_by) <= 256))
);

ALTER TABLE ONLY public.collab_history FORCE ROW LEVEL SECURITY;

CREATE TABLE public.collab_rooms (
    id text NOT NULL,
    space_id text NOT NULL,
    room_key text NOT NULL,
    options jsonb DEFAULT '{}'::jsonb NOT NULL,
    acl_version bigint DEFAULT 0 NOT NULL,
    purged boolean DEFAULT false NOT NULL,
    generation bigint DEFAULT 0 NOT NULL,
    owner_url text DEFAULT ''::text NOT NULL,
    owner_at timestamp with time zone,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT collab_rooms_acl_version_check CHECK ((acl_version >= 0)),
    CONSTRAINT collab_rooms_generation_check CHECK ((generation >= 0)),
    CONSTRAINT collab_rooms_id_check CHECK ((id ~ '^rm_[a-z2-7]{26}$'::text)),
    CONSTRAINT collab_rooms_owner_url_check CHECK ((char_length(owner_url) <= 2048)),
    CONSTRAINT collab_rooms_room_key_check CHECK (((octet_length(room_key) >= 1) AND (octet_length(room_key) <= 256)))
);

ALTER TABLE ONLY public.collab_rooms FORCE ROW LEVEL SECURITY;

CREATE TABLE public.device_presence (
    connection_id text NOT NULL,
    instance_id text NOT NULL,
    user_id text NOT NULL,
    device_id text NOT NULL,
    role text NOT NULL,
    connected_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT device_presence_connection_id_check CHECK (((char_length(connection_id) >= 1) AND (char_length(connection_id) <= 128))),
    CONSTRAINT device_presence_device_id_check CHECK ((device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text)),
    CONSTRAINT device_presence_instance_id_check CHECK (((char_length(instance_id) >= 1) AND (char_length(instance_id) <= 64))),
    CONSTRAINT device_presence_role_check CHECK ((role = ANY (ARRAY['host'::text, 'app'::text])))
);

ALTER TABLE ONLY public.device_presence FORCE ROW LEVEL SECURITY;

CREATE TABLE public.device_sign_in_requests (
    id_hash text NOT NULL,
    name text NOT NULL,
    code_prefix text NOT NULL,
    code_hash text NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    failed_attempts integer DEFAULT 0 NOT NULL,
    approved_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    decided_at timestamp with time zone,
    dpop_jkt text DEFAULT ''::text NOT NULL,
    client text DEFAULT 'cli'::text NOT NULL,
    CONSTRAINT device_sign_in_requests_check CHECK (((expires_at > created_at) AND (expires_at <= (created_at + '00:10:05'::interval)))),
    CONSTRAINT device_sign_in_requests_check1 CHECK (((state = 'approved'::text) = (approved_user_id IS NOT NULL))),
    CONSTRAINT device_sign_in_requests_client_check CHECK ((client = ANY (ARRAY['cli'::text, 'phone'::text]))),
    CONSTRAINT device_sign_in_requests_code_hash_check CHECK ((code_hash ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT device_sign_in_requests_code_prefix_check CHECK ((code_prefix ~ '^[BCDFGHJKLMNPQRSTVWXZ]{4}$'::text)),
    CONSTRAINT device_sign_in_requests_failed_attempts_check CHECK (((failed_attempts >= 0) AND (failed_attempts <= 5))),
    CONSTRAINT device_sign_in_requests_id_hash_check CHECK ((id_hash ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT device_sign_in_requests_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 64))),
    CONSTRAINT device_sign_in_requests_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'approved'::text, 'refused'::text, 'expired'::text])))
);

ALTER TABLE ONLY public.device_sign_in_requests FORCE ROW LEVEL SECURITY;

CREATE TABLE public.email_outbox (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    kind text NOT NULL,
    user_id text,
    invitation_id text,
    recipient text NOT NULL,
    setup_key text,
    link text,
    space_name text,
    inviter_name text,
    delete_at timestamp with time zone,
    state text DEFAULT 'pending'::text NOT NULL,
    cancel_reason text,
    send_after timestamp with time zone DEFAULT now() NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    last_error text,
    sent_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    detail jsonb DEFAULT '{}'::jsonb NOT NULL,
    CONSTRAINT email_outbox_check CHECK (((kind = ANY (ARRAY['closed'::text, 'deletion_warning'::text])) = (delete_at IS NOT NULL))),
    CONSTRAINT email_outbox_check1 CHECK (((kind = 'invitation'::text) = (invitation_id IS NOT NULL))),
    CONSTRAINT email_outbox_check2 CHECK (((kind = ANY (ARRAY['invitation'::text, 'confirm_email'::text])) OR (user_id IS NOT NULL))),
    CONSTRAINT email_outbox_check3 CHECK (((kind = ANY (ARRAY['setup'::text, 'sign_in'::text])) OR (setup_key IS NULL))),
    CONSTRAINT email_outbox_check4 CHECK (((state = 'pending'::text) OR ((setup_key IS NULL) AND ((link IS NULL) OR (kind = ANY (ARRAY['closed'::text, 'deletion_warning'::text])))))),
    CONSTRAINT email_outbox_kind_check CHECK ((kind = ANY (ARRAY['setup'::text, 'sign_in'::text, 'closed'::text, 'deletion_warning'::text, 'invitation'::text, 'confirm_email'::text, 'new_sign_in'::text, 'session_revoked'::text]))),
    CONSTRAINT email_outbox_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'sent'::text, 'cancelled'::text])))
);

ALTER TABLE ONLY public.email_outbox FORCE ROW LEVEL SECURITY;

CREATE TABLE public.google_reauthentication_tokens (
    token_hash text NOT NULL,
    user_id text NOT NULL,
    expires_at timestamp with time zone NOT NULL
);

ALTER TABLE ONLY public.google_reauthentication_tokens FORCE ROW LEVEL SECURITY;

CREATE TABLE public.google_sign_in_flows (
    state_hash text NOT NULL,
    poll_hash text NOT NULL,
    nonce text NOT NULL,
    verifier text NOT NULL,
    phase text DEFAULT 'pending'::text NOT NULL,
    user_id text,
    reauthenticate_user_id text,
    error_code text DEFAULT ''::text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    completion_hash text DEFAULT ''::text NOT NULL,
    CONSTRAINT google_sign_in_flows_phase_check CHECK ((phase = ANY (ARRAY['pending'::text, 'started'::text, 'exchanging'::text, 'ready'::text])))
);

ALTER TABLE ONLY public.google_sign_in_flows FORCE ROW LEVEL SECURITY;

CREATE TABLE public.invite_codes (
    user_id text NOT NULL,
    code text NOT NULL
);

ALTER TABLE ONLY public.invite_codes FORCE ROW LEVEL SECURITY;

CREATE TABLE public.library_blobs (
    id text NOT NULL,
    security_domain_id text NOT NULL,
    r2_object_key text NOT NULL,
    sha256 text NOT NULL,
    byte_size bigint NOT NULL,
    client_declared_mime_type text DEFAULT ''::text NOT NULL,
    server_detected_mime_type text DEFAULT ''::text NOT NULL,
    scan_status text DEFAULT 'pending'::text NOT NULL,
    processing_status text DEFAULT 'pending'::text NOT NULL,
    lifecycle_state text DEFAULT 'quarantined'::text NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    CONSTRAINT library_blobs_byte_size_check CHECK ((byte_size > 0)),
    CONSTRAINT library_blobs_lifecycle_state_check CHECK ((lifecycle_state = ANY (ARRAY['quarantined'::text, 'ready'::text, 'trash'::text, 'purging'::text, 'deleted'::text, 'rejected'::text, 'infected'::text, 'invalid'::text]))),
    CONSTRAINT library_blobs_processing_status_check CHECK ((processing_status = ANY (ARRAY['pending'::text, 'processing'::text, 'ready'::text, 'failed'::text]))),
    CONSTRAINT library_blobs_scan_status_check CHECK ((scan_status = ANY (ARRAY['pending'::text, 'clean'::text, 'infected'::text, 'failed'::text, 'skipped'::text]))),
    CONSTRAINT library_blobs_sha256_check CHECK ((sha256 ~ '^[0-9a-f]{64}$'::text))
);

ALTER TABLE ONLY public.library_blobs FORCE ROW LEVEL SECURITY;

CREATE TABLE public.library_derivatives (
    id text NOT NULL,
    security_domain_id text NOT NULL,
    source_file_id text NOT NULL,
    derivative_blob_id text,
    kind text NOT NULL,
    lifecycle_state text DEFAULT 'processing'::text NOT NULL,
    CONSTRAINT library_derivatives_kind_check CHECK ((kind = ANY (ARRAY['thumbnail'::text, 'image_preview'::text, 'document_preview'::text, 'video_transcode'::text, 'audio_waveform'::text, 'ocr'::text, 'ai_metadata'::text, 'embedding'::text, 'search_document'::text, 'export'::text, 'duplicate_fingerprint'::text]))),
    CONSTRAINT library_derivatives_lifecycle_state_check CHECK ((lifecycle_state = ANY (ARRAY['processing'::text, 'ready'::text, 'failed'::text, 'recovery'::text, 'purging'::text, 'deleted'::text])))
);

ALTER TABLE ONLY public.library_derivatives FORCE ROW LEVEL SECURITY;

CREATE TABLE public.library_files (
    id text NOT NULL,
    blob_id text NOT NULL,
    security_domain_id text NOT NULL,
    uploader_user_id text NOT NULL,
    original_filename text NOT NULL,
    intrinsic_metadata jsonb DEFAULT '{}'::jsonb NOT NULL,
    lifecycle_state text DEFAULT 'quarantined'::text NOT NULL,
    original_uploaded_at timestamp with time zone DEFAULT now() NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    CONSTRAINT library_files_lifecycle_state_check CHECK ((lifecycle_state = ANY (ARRAY['quarantined'::text, 'ready'::text, 'trash'::text, 'purging'::text, 'deleted'::text, 'rejected'::text, 'infected'::text, 'invalid'::text]))),
    CONSTRAINT library_files_original_filename_check CHECK (((char_length(original_filename) >= 1) AND (char_length(original_filename) <= 255)))
);

ALTER TABLE ONLY public.library_files FORCE ROW LEVEL SECURITY;

CREATE TABLE public.library_legal_holds (
    id text NOT NULL,
    security_domain_id text NOT NULL,
    space_id text,
    target_kind text NOT NULL,
    target_id text NOT NULL,
    reason_code text NOT NULL,
    created_by_user_id text,
    active boolean DEFAULT true NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    released_at timestamp with time zone
);

ALTER TABLE ONLY public.library_legal_holds FORCE ROW LEVEL SECURITY;

CREATE TABLE public.library_processing_jobs (
    id text NOT NULL,
    security_domain_id text NOT NULL,
    space_id text,
    job_kind text NOT NULL,
    target_kind text NOT NULL,
    target_id text NOT NULL,
    state text DEFAULT 'queued'::text NOT NULL,
    CONSTRAINT library_processing_jobs_job_kind_check CHECK ((job_kind = ANY (ARRAY['verify'::text, 'scan'::text, 'preview'::text, 'ocr'::text, 'metadata'::text, 'ai'::text, 'media'::text, 'duplicates'::text, 'export'::text, 'retention'::text, 'gc'::text, 'quota_reconcile'::text, 'r2_reconcile'::text, 'import'::text]))),
    CONSTRAINT library_processing_jobs_state_check CHECK ((state = ANY (ARRAY['queued'::text, 'leased'::text, 'running'::text, 'completed'::text, 'failed'::text, 'dead'::text, 'canceled'::text])))
);

ALTER TABLE ONLY public.library_processing_jobs FORCE ROW LEVEL SECURITY;

CREATE TABLE public.licenses (
    user_id text NOT NULL,
    id text NOT NULL
);

ALTER TABLE ONLY public.licenses FORCE ROW LEVEL SECURITY;

CREATE TABLE public.login_failures (
    key text NOT NULL,
    failed_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT login_failures_key_check CHECK ((char_length(key) = 64))
);

ALTER TABLE ONLY public.login_failures FORCE ROW LEVEL SECURITY;

CREATE TABLE public.owner_agent_sessions (
    id text NOT NULL,
    server_id text NOT NULL,
    owner_user_id text NOT NULL,
    workspace_id text NOT NULL,
    device_id text NOT NULL,
    engine_id text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    status text DEFAULT 'idle'::text NOT NULL,
    active_run_id text,
    revision bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    thread_id text,
    archived_at timestamp with time zone,
    CONSTRAINT owner_agent_sessions_device_id_check CHECK (((char_length(device_id) >= 1) AND (char_length(device_id) <= 128))),
    CONSTRAINT owner_agent_sessions_engine_id_check CHECK (((char_length(engine_id) >= 1) AND (char_length(engine_id) <= 128))),
    CONSTRAINT owner_agent_sessions_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT owner_agent_sessions_revision_check CHECK ((revision >= 1)),
    CONSTRAINT owner_agent_sessions_server_id_check CHECK (((char_length(server_id) >= 1) AND (char_length(server_id) <= 128)))
);

ALTER TABLE ONLY public.owner_agent_sessions FORCE ROW LEVEL SECURITY;

CREATE TABLE public.owner_bot_mentions (
    id text NOT NULL,
    server_id text NOT NULL,
    owner_user_id text NOT NULL,
    bot_id text NOT NULL,
    space_id text NOT NULL,
    conversation_id text,
    source_message_id text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    draft_body text DEFAULT ''::text NOT NULL,
    published_message_id text,
    revision bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bot_mentions_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT owner_bot_mentions_revision_check CHECK ((revision >= 1)),
    CONSTRAINT owner_bot_mentions_server_id_check CHECK (((char_length(server_id) >= 1) AND (char_length(server_id) <= 128))),
    CONSTRAINT owner_bot_mentions_source_message_id_check CHECK (((char_length(source_message_id) >= 1) AND (char_length(source_message_id) <= 128))),
    CONSTRAINT owner_bot_mentions_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'draft_ready'::text, 'published'::text, 'dismissed'::text])))
);

ALTER TABLE ONLY public.owner_bot_mentions FORCE ROW LEVEL SECURITY;

CREATE TABLE public.owner_bots (
    id text NOT NULL,
    server_id text NOT NULL,
    owner_user_id text NOT NULL,
    home_device_id text NOT NULL,
    name text NOT NULL,
    avatar text DEFAULT ''::text NOT NULL,
    thread_id text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    archived_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_bots_home_device_id_check CHECK (((char_length(home_device_id) >= 1) AND (char_length(home_device_id) <= 128))),
    CONSTRAINT owner_bots_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT owner_bots_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 256))),
    CONSTRAINT owner_bots_revision_check CHECK ((revision >= 1)),
    CONSTRAINT owner_bots_server_id_check CHECK (((char_length(server_id) >= 1) AND (char_length(server_id) <= 128))),
    CONSTRAINT owner_bots_thread_id_check CHECK (((char_length(thread_id) >= 1) AND (char_length(thread_id) <= 128)))
);

ALTER TABLE ONLY public.owner_bots FORCE ROW LEVEL SECURITY;

CREATE TABLE public.owner_memory_items (
    id text NOT NULL,
    server_id text NOT NULL,
    owner_user_id text NOT NULL,
    visibility text DEFAULT 'private'::text NOT NULL,
    source_ref text DEFAULT ''::text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    superseded_by text,
    expires_at timestamp with time zone,
    deleted_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    title text NOT NULL,
    body text NOT NULL,
    CONSTRAINT owner_memory_items_body_check CHECK ((body <> ''::text)),
    CONSTRAINT owner_memory_items_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT owner_memory_items_revision_check CHECK ((revision >= 1)),
    CONSTRAINT owner_memory_items_server_id_check CHECK (((char_length(server_id) >= 1) AND (char_length(server_id) <= 128))),
    CONSTRAINT owner_memory_items_title_check CHECK ((title <> ''::text)),
    CONSTRAINT owner_memory_items_visibility_check CHECK ((visibility = 'private'::text))
);

ALTER TABLE ONLY public.owner_memory_items FORCE ROW LEVEL SECURITY;

CREATE TABLE public.owner_storage_usage (
    owner_user_id text NOT NULL,
    used_bytes bigint DEFAULT 0 NOT NULL,
    reserved_bytes bigint DEFAULT 0 NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_storage_usage_reserved_bytes_check CHECK ((reserved_bytes >= 0)),
    CONSTRAINT owner_storage_usage_used_bytes_check CHECK ((used_bytes >= 0))
);

ALTER TABLE ONLY public.owner_storage_usage FORCE ROW LEVEL SECURITY;

CREATE TABLE public.owner_workspace_threads (
    id text NOT NULL,
    server_id text NOT NULL,
    owner_user_id text NOT NULL,
    workspace_id text NOT NULL,
    name text NOT NULL,
    git_branch text,
    worktree_path text,
    is_default boolean DEFAULT false NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    archived_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT owner_workspace_threads_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT owner_workspace_threads_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 256))),
    CONSTRAINT owner_workspace_threads_revision_check CHECK ((revision >= 1)),
    CONSTRAINT owner_workspace_threads_server_id_check CHECK (((char_length(server_id) >= 1) AND (char_length(server_id) <= 128)))
);

ALTER TABLE ONLY public.owner_workspace_threads FORCE ROW LEVEL SECURITY;

CREATE TABLE public.owner_workspaces (
    id text NOT NULL,
    server_id text NOT NULL,
    owner_user_id text NOT NULL,
    CONSTRAINT owner_workspaces_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT owner_workspaces_server_id_check CHECK (((char_length(server_id) >= 1) AND (char_length(server_id) <= 128)))
);

ALTER TABLE ONLY public.owner_workspaces FORCE ROW LEVEL SECURITY;

CREATE TABLE public.password_reset_tokens (
    user_id text NOT NULL,
    hashed_token character varying(64) NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT password_reset_tokens_hashed_token_check CHECK ((char_length((hashed_token)::text) = 64))
);

ALTER TABLE ONLY public.password_reset_tokens FORCE ROW LEVEL SECURITY;

CREATE TABLE public.pending_accounts (
    email text NOT NULL,
    username text NOT NULL,
    password_hash text NOT NULL,
    token_hash text NOT NULL,
    sent_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL
);

ALTER TABLE ONLY public.pending_accounts FORCE ROW LEVEL SECURITY;

CREATE TABLE public.project_members (
    project_id text NOT NULL,
    space_id text NOT NULL,
    user_id text NOT NULL,
    role text DEFAULT 'member'::text NOT NULL,
    added_by_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_members_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'member'::text])))
);

ALTER TABLE ONLY public.project_members FORCE ROW LEVEL SECURITY;

CREATE TABLE public.push_outbox (
    id bigint NOT NULL,
    target_id text NOT NULL,
    code text NOT NULL,
    collapse text NOT NULL,
    body jsonb NOT NULL,
    send_after timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    lease_until timestamp with time zone,
    CONSTRAINT push_outbox_attempts_check CHECK ((attempts >= 0)),
    CONSTRAINT push_outbox_body_check CHECK ((octet_length((body)::text) <= 4096)),
    CONSTRAINT push_outbox_code_check CHECK (((char_length(code) >= 1) AND (char_length(code) <= 64))),
    CONSTRAINT push_outbox_collapse_check CHECK (((char_length(collapse) >= 1) AND (char_length(collapse) <= 128)))
);

ALTER TABLE ONLY public.push_outbox FORCE ROW LEVEL SECURITY;

ALTER TABLE public.push_outbox ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME public.push_outbox_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);

CREATE TABLE public.realtime_tickets (
    token_hash text NOT NULL,
    user_id text NOT NULL,
    after_cursor bigint DEFAULT 0 NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    consumed_at timestamp with time zone,
    session_id text DEFAULT ''::text NOT NULL,
    dpop_jkt text DEFAULT ''::text NOT NULL
);

ALTER TABLE ONLY public.realtime_tickets FORCE ROW LEVEL SECURITY;

CREATE TABLE public.second_factor_challenges (
    id_hash text NOT NULL,
    user_id text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    dpop_jkt text DEFAULT ''::text NOT NULL,
    CONSTRAINT second_factor_challenges_id_hash_check CHECK ((id_hash ~ '^[0-9a-f]{64}$'::text))
);

ALTER TABLE ONLY public.second_factor_challenges FORCE ROW LEVEL SECURITY;

CREATE TABLE public.security_domains (
    id text NOT NULL,
    kind text NOT NULL,
    owner_user_id text,
    space_id text,
    lifecycle_state text DEFAULT 'active'::text NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT security_domains_check CHECK ((((kind = 'personal'::text) AND (owner_user_id IS NOT NULL) AND (space_id IS NULL)) OR ((kind = 'space'::text) AND (owner_user_id IS NOT NULL) AND (space_id IS NOT NULL)) OR (kind = 'organization'::text))),
    CONSTRAINT security_domains_kind_check CHECK ((kind = ANY (ARRAY['personal'::text, 'space'::text, 'organization'::text]))),
    CONSTRAINT security_domains_lifecycle_state_check CHECK ((lifecycle_state = ANY (ARRAY['active'::text, 'suspended'::text, 'deleted'::text])))
);

ALTER TABLE ONLY public.security_domains FORCE ROW LEVEL SECURITY;

CREATE TABLE public.server_alerts (
    probe text NOT NULL,
    title text NOT NULL,
    detail text NOT NULL,
    opened_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.server_alerts FORCE ROW LEVEL SECURITY;

CREATE TABLE public.server_installation_state (
    singleton boolean DEFAULT true NOT NULL,
    server_id text NOT NULL,
    CONSTRAINT server_installation_state_server_id_check CHECK (((char_length(server_id) >= 1) AND (char_length(server_id) <= 128))),
    CONSTRAINT server_installation_state_singleton_check CHECK (singleton)
);

ALTER TABLE ONLY public.server_installation_state FORCE ROW LEVEL SECURITY;

CREATE TABLE public.session_push_filters (
    session_hash text NOT NULL,
    user_id text NOT NULL,
    spaces text DEFAULT 'mentions'::text NOT NULL,
    muted text[] DEFAULT '{}'::text[] NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_push_filters_muted_check CHECK ((cardinality(muted) <= 500)),
    CONSTRAINT session_push_filters_spaces_check CHECK ((spaces = ANY (ARRAY['mentions'::text, 'all'::text, 'off'::text])))
);

ALTER TABLE ONLY public.session_push_filters FORCE ROW LEVEL SECURITY;

CREATE TABLE public.session_push_targets (
    id text NOT NULL,
    session_hash text NOT NULL,
    user_id text NOT NULL,
    kind text NOT NULL,
    environment text DEFAULT ''::text NOT NULL,
    thread_id text DEFAULT ''::text NOT NULL,
    secret bytea NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_push_targets_environment CHECK (((kind = 'webpush'::text) = (environment = ''::text))),
    CONSTRAINT session_push_targets_environment_check CHECK ((environment = ANY (ARRAY[''::text, 'sandbox'::text, 'production'::text]))),
    CONSTRAINT session_push_targets_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 64))),
    CONSTRAINT session_push_targets_kind_check CHECK ((kind = ANY (ARRAY['apns'::text, 'apns_start'::text, 'apns_activity'::text, 'webpush'::text]))),
    CONSTRAINT session_push_targets_secret_check CHECK (((octet_length(secret) >= 1) AND (octet_length(secret) <= 4096))),
    CONSTRAINT session_push_targets_thread CHECK (((kind = 'apns_activity'::text) = (thread_id <> ''::text))),
    CONSTRAINT session_push_targets_thread_id_check CHECK ((char_length(thread_id) <= 128))
);

ALTER TABLE ONLY public.session_push_targets FORCE ROW LEVEL SECURITY;

CREATE TABLE public.sessions (
    token_hash text NOT NULL,
    user_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    refresh_hash text,
    previous_refresh_hash text,
    refresh_rotated_at timestamp with time zone,
    name text DEFAULT ''::text NOT NULL,
    last_used_at timestamp with time zone DEFAULT now() NOT NULL,
    dpop_jkt text NOT NULL,
    client text DEFAULT 'desktop'::text NOT NULL,
    platform text DEFAULT ''::text NOT NULL,
    app_version text DEFAULT ''::text NOT NULL,
    device_id text,
    second_factor_at timestamp with time zone,
    parent_hash text,
    CONSTRAINT sessions_app_version_check CHECK ((char_length(app_version) <= 32)),
    CONSTRAINT sessions_client_check CHECK ((client = ANY (ARRAY['desktop'::text, 'phone'::text, 'web'::text, 'cli'::text, 'host'::text]))),
    CONSTRAINT sessions_device_id_check CHECK (((device_id IS NULL) OR (device_id ~ '^dev_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text))),
    CONSTRAINT sessions_dpop_jkt_check CHECK ((dpop_jkt ~ '^[A-Za-z0-9_-]{43}$'::text)),
    CONSTRAINT sessions_host_parent CHECK (((client = 'host'::text) = (parent_hash IS NOT NULL))),
    CONSTRAINT sessions_name_check CHECK ((char_length(name) <= 128)),
    CONSTRAINT sessions_platform_check CHECK ((platform = ANY (ARRAY[''::text, 'macos'::text, 'windows'::text, 'linux'::text, 'ios'::text, 'android'::text, 'web'::text])))
);

ALTER TABLE ONLY public.sessions FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_artifact_versions (
    artifact_id text NOT NULL,
    space_id text NOT NULL,
    version bigint NOT NULL,
    sha256 text NOT NULL,
    byte_size bigint NOT NULL,
    blob_key text NOT NULL,
    saved_by_user_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_artifact_versions_byte_size_check CHECK ((byte_size > 0)),
    CONSTRAINT space_artifact_versions_sha256_check CHECK ((sha256 ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT space_artifact_versions_version_check CHECK ((version >= 1))
);

ALTER TABLE ONLY public.space_artifact_versions FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_artifacts (
    id text NOT NULL,
    space_id text NOT NULL,
    current_version bigint NOT NULL,
    last_version bigint NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    created_by text NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    name text NOT NULL,
    mime text NOT NULL,
    path text DEFAULT ''::text NOT NULL,
    CONSTRAINT space_artifacts_check CHECK ((last_version >= current_version)),
    CONSTRAINT space_artifacts_current_version_check CHECK ((current_version >= 1)),
    CONSTRAINT space_artifacts_id_check CHECK ((id ~ '^art_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'::text)),
    CONSTRAINT space_artifacts_mime_check CHECK (((char_length(mime) >= 3) AND (char_length(mime) <= 255))),
    CONSTRAINT space_artifacts_name_check CHECK ((((octet_length(name) >= 1) AND (octet_length(name) <= 255)) AND (name <> ALL (ARRAY['.'::text, '..'::text])) AND (strpos(name, '/'::text) = 0) AND (strpos(name, '\'::text) = 0))),
    CONSTRAINT space_artifacts_path_check CHECK ((octet_length(path) <= 4096)),
    CONSTRAINT space_artifacts_revision_check CHECK ((revision >= 1))
);

ALTER TABLE ONLY public.space_artifacts FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_boosts (
    space_id text NOT NULL,
    user_id text NOT NULL,
    boosts bigint NOT NULL,
    CONSTRAINT space_boosts_boosts_check CHECK ((boosts > 0))
);

ALTER TABLE ONLY public.space_boosts FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_channel_categories (
    id text NOT NULL,
    space_id text NOT NULL,
    name text NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    is_default boolean DEFAULT false NOT NULL,
    CONSTRAINT space_channel_categories_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_channel_categories_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 80)))
);

ALTER TABLE ONLY public.space_channel_categories FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_conversation_members (
    conversation_id text NOT NULL,
    user_id text NOT NULL,
    joined_at timestamp with time zone DEFAULT now() NOT NULL,
    hidden_at timestamp with time zone,
    category_id text,
    "position" integer DEFAULT 0 NOT NULL
);

ALTER TABLE ONLY public.space_conversation_members FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_conversation_overwrites (
    conversation_id text NOT NULL,
    role_id uuid,
    allow text[] DEFAULT '{}'::text[] NOT NULL,
    deny text[] DEFAULT '{}'::text[] NOT NULL,
    user_id text,
    CONSTRAINT space_conversation_overwrites_target_check CHECK (((role_id IS NULL) <> (user_id IS NULL)))
);

ALTER TABLE ONLY public.space_conversation_overwrites FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_conversation_reads (
    conversation_id text NOT NULL,
    user_id text NOT NULL,
    read_message_seq bigint DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.space_conversation_reads FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_conversations (
    id text NOT NULL,
    space_id text NOT NULL,
    title text NOT NULL,
    created_by_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    visible_to_space boolean DEFAULT false NOT NULL,
    kind text DEFAULT 'text'::text NOT NULL,
    category_id text,
    "position" integer DEFAULT 0 NOT NULL,
    direct_key text,
    audience text DEFAULT 'space'::text NOT NULL,
    left_user_id text,
    left_at timestamp with time zone,
    CONSTRAINT space_conversations_audience_check CHECK ((audience = ANY (ARRAY['space'::text, 'group'::text, 'direct'::text]))),
    CONSTRAINT space_conversations_audience_visible CHECK ((visible_to_space = (audience = 'space'::text))),
    CONSTRAINT space_conversations_direct_key_audience CHECK (((direct_key IS NULL) OR (audience = 'direct'::text))),
    CONSTRAINT space_conversations_direct_text CHECK (((audience <> 'direct'::text) OR (kind = 'text'::text))),
    CONSTRAINT space_conversations_group_text CHECK (((audience <> 'group'::text) OR (kind = 'text'::text))),
    CONSTRAINT space_conversations_kind_check CHECK ((kind = ANY (ARRAY['text'::text, 'voice'::text]))),
    CONSTRAINT space_conversations_left_at CHECK (((left_user_id IS NULL) OR (left_at IS NOT NULL))),
    CONSTRAINT space_conversations_left_direct CHECK (((left_at IS NULL) OR (audience = 'direct'::text))),
    CONSTRAINT space_conversations_private_placement CHECK (((audience = 'space'::text) OR (category_id IS NULL))),
    CONSTRAINT space_conversations_title_check CHECK (((char_length(title) >= 1) AND (char_length(title) <= 80)))
);

ALTER TABLE ONLY public.space_conversations FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_creation_requests (
    user_id text NOT NULL,
    idempotency_key text NOT NULL,
    request_fingerprint text NOT NULL,
    space_id text NOT NULL
);

ALTER TABLE ONLY public.space_creation_requests FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_event_horizon (
    space_id text NOT NULL,
    purged_through bigint DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_event_horizon_purged_through_check CHECK ((purged_through >= 0))
);

ALTER TABLE ONLY public.space_event_horizon FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_events (
    id bigint NOT NULL,
    space_id text NOT NULL,
    event_type text NOT NULL,
    actor_user_id text,
    entity_id text,
    payload jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.space_events FORCE ROW LEVEL SECURITY;

CREATE SEQUENCE public.space_events_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE public.space_events_id_seq OWNED BY public.space_events.id;

CREATE TABLE public.space_invitations (
    id text NOT NULL,
    space_id text NOT NULL,
    invited_user_id text,
    invited_by_user_id text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    invited_email text NOT NULL,
    token_hash text NOT NULL,
    delivery_status text DEFAULT 'pending'::text NOT NULL,
    revoked_at timestamp with time zone,
    consumed_at timestamp with time zone,
    last_sent_at timestamp with time zone,
    by_account boolean DEFAULT false NOT NULL,
    join_outcome text,
    CONSTRAINT space_invitations_delivery_status_check CHECK ((delivery_status = ANY (ARRAY['pending'::text, 'sent'::text, 'failed'::text]))),
    CONSTRAINT space_invitations_join_outcome_check CHECK ((join_outcome = ANY (ARRAY['pending'::text, 'joined'::text, 'denied'::text])))
);

ALTER TABLE ONLY public.space_invitations FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_item_aliases (
    id text NOT NULL,
    space_id text NOT NULL,
    target_kind text NOT NULL,
    target_id text NOT NULL,
    alias text NOT NULL,
    normalized_alias text NOT NULL,
    created_by_user_id text NOT NULL,
    CONSTRAINT space_item_aliases_alias_check CHECK ((alias ~ '^[a-z0-9][a-z0-9_-]{2,63}$'::text)),
    CONSTRAINT space_item_aliases_check CHECK ((normalized_alias = lower(alias))),
    CONSTRAINT space_item_aliases_target_kind_check CHECK ((target_kind = ANY (ARRAY['library_item'::text, 'attachment'::text, 'album'::text, 'group'::text, 'person'::text, 'system_collection'::text, 'direct_reference'::text])))
);

ALTER TABLE ONLY public.space_item_aliases FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_join_requests (
    space_id text NOT NULL,
    user_id text NOT NULL,
    invited_by_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.space_join_requests FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_library_audit_events (
    id bigint NOT NULL,
    request_id text NOT NULL,
    security_domain_id text,
    space_id text,
    actor_user_id text,
    action text NOT NULL,
    target_kind text NOT NULL,
    target_id text,
    outcome text NOT NULL,
    details jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_library_audit_events_outcome_check CHECK ((outcome = ANY (ARRAY['success'::text, 'denied'::text, 'failed'::text])))
);

ALTER TABLE ONLY public.space_library_audit_events FORCE ROW LEVEL SECURITY;

CREATE SEQUENCE public.space_library_audit_events_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE public.space_library_audit_events_id_seq OWNED BY public.space_library_audit_events.id;

CREATE TABLE public.space_library_uploads (
    id text NOT NULL,
    space_id text NOT NULL,
    security_domain_id text NOT NULL,
    user_id text NOT NULL,
    object_key text NOT NULL,
    original_filename text NOT NULL,
    purpose text NOT NULL,
    client_declared_mime_type text DEFAULT ''::text NOT NULL,
    requested_byte_size bigint NOT NULL,
    client_sha256 text NOT NULL,
    verified_byte_size bigint,
    verified_sha256 text,
    detected_mime_type text,
    state text NOT NULL,
    file_id text,
    upload_token_hash text NOT NULL,
    error_code text,
    expires_at timestamp with time zone NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    finalized_at timestamp with time zone,
    conversation_id text,
    multipart_upload_id text,
    multipart_part_size bigint,
    CONSTRAINT space_library_uploads_client_sha256_check CHECK ((client_sha256 ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT space_library_uploads_multipart_ck CHECK ((((multipart_upload_id IS NULL) OR (purpose = 'artifact'::text)) AND ((multipart_upload_id IS NULL) = (multipart_part_size IS NULL)))),
    CONSTRAINT space_library_uploads_multipart_part_size_check CHECK (((multipart_part_size IS NULL) OR (multipart_part_size > 0))),
    CONSTRAINT space_library_uploads_multipart_upload_id_check CHECK (((multipart_upload_id IS NULL) OR ((char_length(multipart_upload_id) >= 1) AND (char_length(multipart_upload_id) <= 1024)))),
    CONSTRAINT space_library_uploads_original_filename_check CHECK (((char_length(original_filename) >= 1) AND (char_length(original_filename) <= 255))),
    CONSTRAINT space_library_uploads_purpose_check CHECK ((purpose = ANY (ARRAY['library'::text, 'attachment'::text, 'drawing_attachment'::text, 'deck_attachment'::text, 'artifact'::text]))),
    CONSTRAINT space_library_uploads_requested_byte_size_check CHECK ((requested_byte_size > 0)),
    CONSTRAINT space_library_uploads_state_check CHECK ((state = ANY (ARRAY['initiated'::text, 'uploading'::text, 'uploaded_unverified'::text, 'quarantined'::text, 'scanning'::text, 'processing'::text, 'ready'::text, 'rejected'::text, 'infected'::text, 'invalid'::text, 'expired'::text, 'processing_failed'::text, 'deleted'::text])))
);

ALTER TABLE ONLY public.space_library_uploads FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_member_roles (
    space_id text NOT NULL,
    user_id text NOT NULL,
    role_id uuid NOT NULL
);

ALTER TABLE ONLY public.space_member_roles FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_members (
    space_id text NOT NULL,
    user_id text NOT NULL,
    role text NOT NULL,
    read_message_seq bigint DEFAULT 0 NOT NULL,
    joined_at timestamp with time zone DEFAULT now() NOT NULL,
    portrait_slot smallint,
    CONSTRAINT space_members_portrait_slot_check CHECK (((portrait_slot >= 0) AND (portrait_slot <= 63))),
    CONSTRAINT space_members_role_check CHECK ((role = ANY (ARRAY['owner'::text, 'member'::text])))
);

ALTER TABLE ONLY public.space_members FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_memory_publications (
    id text NOT NULL,
    server_id text NOT NULL,
    space_id text NOT NULL,
    published_by text NOT NULL,
    title text NOT NULL,
    body text NOT NULL,
    source_ref text DEFAULT ''::text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    superseded_by text,
    expires_at timestamp with time zone,
    withdrawn_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_memory_publications_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_memory_publications_revision_check CHECK ((revision >= 1)),
    CONSTRAINT space_memory_publications_server_id_check CHECK (((char_length(server_id) >= 1) AND (char_length(server_id) <= 128)))
);

ALTER TABLE ONLY public.space_memory_publications FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_message_attachments (
    id text NOT NULL,
    space_id text NOT NULL,
    message_id text,
    file_id text NOT NULL,
    upload_id text NOT NULL,
    uploader_user_id text NOT NULL,
    display_name text NOT NULL,
    lifecycle_state text DEFAULT 'ready'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    recover_until timestamp with time zone,
    task_id text,
    CONSTRAINT space_message_attachments_display_name_check CHECK (((char_length(display_name) >= 1) AND (char_length(display_name) <= 255))),
    CONSTRAINT space_message_attachments_lifecycle_state_check CHECK ((lifecycle_state = ANY (ARRAY['ready'::text, 'recovery'::text, 'purging'::text, 'deleted'::text])))
);

ALTER TABLE ONLY public.space_message_attachments FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_message_pins (
    message_id text NOT NULL,
    space_id text NOT NULL,
    pinned_by text,
    pinned_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.space_message_pins FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_message_reactions (
    message_id text NOT NULL,
    space_id text NOT NULL,
    user_id text NOT NULL,
    emoji text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_message_reactions_emoji_check CHECK (((char_length(emoji) >= 1) AND (char_length(emoji) <= 8) AND (octet_length(emoji) <= 32)))
);

ALTER TABLE ONLY public.space_message_reactions FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_messages (
    seq bigint NOT NULL,
    id text NOT NULL,
    space_id text NOT NULL,
    sender_user_id text NOT NULL,
    content jsonb DEFAULT '[]'::jsonb NOT NULL,
    edited_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone DEFAULT (now() + '30 days'::interval),
    reply_to_message_id text,
    conversation_id text,
    search_tsv tsvector GENERATED ALWAYS AS (to_tsvector('simple'::regconfig, (jsonb_path_query_array(content, '$[*]."text"'::jsonpath) || jsonb_path_query_array(content, '$[*]."label"'::jsonpath)))) STORED,
    client_nonce text,
    thread_root_id text,
    artifact_ids text[] DEFAULT '{}'::text[] NOT NULL,
    CONSTRAINT space_messages_client_nonce_check CHECK (((client_nonce IS NULL) OR ((char_length(client_nonce) >= 1) AND (char_length(client_nonce) <= 128))))
);

ALTER TABLE ONLY public.space_messages FORCE ROW LEVEL SECURITY;

CREATE SEQUENCE public.space_messages_seq_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE public.space_messages_seq_seq OWNED BY public.space_messages.seq;

CREATE TABLE public.space_project_columns (
    id text NOT NULL,
    space_id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    kind text NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    CONSTRAINT space_project_columns_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_project_columns_kind_check CHECK ((kind = ANY (ARRAY['todo'::text, 'in_progress'::text, 'in_review'::text, 'done'::text]))),
    CONSTRAINT space_project_columns_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 40)))
);

ALTER TABLE ONLY public.space_project_columns FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_project_fields (
    id text NOT NULL,
    space_id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    kind text NOT NULL,
    options jsonb DEFAULT '[]'::jsonb NOT NULL,
    hidden_options jsonb DEFAULT '[]'::jsonb NOT NULL,
    required boolean DEFAULT false NOT NULL,
    default_value text DEFAULT ''::text NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    CONSTRAINT space_project_fields_default_value_check CHECK ((char_length(default_value) <= 2000)),
    CONSTRAINT space_project_fields_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_project_fields_kind_check CHECK ((kind = ANY (ARRAY['text'::text, 'number'::text, 'date'::text, 'select'::text, 'multiselect'::text, 'checkbox'::text]))),
    CONSTRAINT space_project_fields_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 40)))
);

ALTER TABLE ONLY public.space_project_fields FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_project_setups (
    project_id text NOT NULL,
    space_id text NOT NULL,
    icon text DEFAULT ''::text NOT NULL,
    include_subtasks boolean DEFAULT true NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_project_setups_icon_check CHECK ((char_length(icon) <= 40))
);

ALTER TABLE ONLY public.space_project_setups FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_projects (
    id text NOT NULL,
    space_id text NOT NULL,
    name text NOT NULL,
    key text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    next_number bigint DEFAULT 1 NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    created_by_user_id text,
    revision bigint DEFAULT 1 NOT NULL,
    archived_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    repository_url text DEFAULT ''::text NOT NULL,
    repository_default_branch text DEFAULT ''::text NOT NULL,
    CONSTRAINT space_projects_description_check CHECK ((char_length(description) <= 4000)),
    CONSTRAINT space_projects_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_projects_key_check CHECK ((key ~ '^[A-Z][A-Z0-9]{1,4}$'::text)),
    CONSTRAINT space_projects_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 80))),
    CONSTRAINT space_projects_next_number_check CHECK ((next_number >= 1))
);

ALTER TABLE ONLY public.space_projects FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_provider_credentials (
    id text NOT NULL,
    integration_id text NOT NULL,
    space_id text NOT NULL,
    user_id text NOT NULL,
    provider text NOT NULL,
    ciphertext bytea NOT NULL,
    nonce bytea NOT NULL,
    key_version smallint DEFAULT 1 NOT NULL,
    account_id text DEFAULT ''::text NOT NULL,
    account_display text DEFAULT ''::text NOT NULL,
    expires_at timestamp with time zone,
    revoked_at timestamp with time zone,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.space_provider_credentials FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_roles (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    space_id text NOT NULL,
    name text NOT NULL,
    color text DEFAULT ''::text NOT NULL,
    "position" integer NOT NULL,
    hoist boolean DEFAULT false NOT NULL,
    mentionable boolean DEFAULT false NOT NULL,
    permissions text[] DEFAULT '{}'::text[] NOT NULL,
    is_default boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_roles_check CHECK (
CASE
    WHEN is_default THEN ((name = 'everyone'::text) AND (color = ''::text) AND ("position" = 0))
    ELSE ("position" >= 1)
END),
    CONSTRAINT space_roles_color_check CHECK (((color = ''::text) OR (color ~ '^#[0-9a-f]{6}$'::text))),
    CONSTRAINT space_roles_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 64)))
);

ALTER TABLE ONLY public.space_roles FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_storage_contributions (
    id text NOT NULL,
    space_id text NOT NULL,
    user_id text NOT NULL,
    file_id text,
    source_kind text NOT NULL,
    source_id text NOT NULL,
    logical_bytes bigint NOT NULL,
    state text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    released_at timestamp with time zone,
    CONSTRAINT space_storage_contributions_logical_bytes_check CHECK ((logical_bytes > 0)),
    CONSTRAINT space_storage_contributions_source_kind_check CHECK ((source_kind = ANY (ARRAY['attachment'::text, 'library_item'::text, 'import'::text, 'duplicate'::text, 'edit'::text, 'export'::text, 'drawing_asset'::text, 'deck_asset'::text, 'drive'::text, 'artifact'::text]))),
    CONSTRAINT space_storage_contributions_state_check CHECK ((state = ANY (ARRAY['active'::text, 'recovery'::text, 'released'::text])))
);

ALTER TABLE ONLY public.space_storage_contributions FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_storage_usage (
    space_id text NOT NULL,
    used_bytes bigint DEFAULT 0 NOT NULL,
    reserved_bytes bigint DEFAULT 0 NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_storage_usage_reserved_bytes_check CHECK ((reserved_bytes >= 0)),
    CONSTRAINT space_storage_usage_used_bytes_check CHECK ((used_bytes >= 0))
);

ALTER TABLE ONLY public.space_storage_usage FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_task_activity (
    id bigint NOT NULL,
    space_id text NOT NULL,
    task_id text NOT NULL,
    actor_user_id text,
    kind text NOT NULL,
    data jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_task_activity_kind_check CHECK (((char_length(kind) >= 1) AND (char_length(kind) <= 40)))
);

ALTER TABLE ONLY public.space_task_activity FORCE ROW LEVEL SECURITY;

CREATE SEQUENCE public.space_task_activity_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;

ALTER SEQUENCE public.space_task_activity_id_seq OWNED BY public.space_task_activity.id;

CREATE TABLE public.space_task_comments (
    id text NOT NULL,
    space_id text NOT NULL,
    task_id text NOT NULL,
    author_user_id text,
    body text NOT NULL,
    edited_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_task_comments_body_check CHECK (((char_length(body) >= 1) AND (char_length(body) <= 10000))),
    CONSTRAINT space_task_comments_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128)))
);

ALTER TABLE ONLY public.space_task_comments FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_task_field_values (
    space_id text NOT NULL,
    task_id text NOT NULL,
    field_id text NOT NULL,
    value text NOT NULL,
    CONSTRAINT space_task_field_values_value_check CHECK (((char_length(value) >= 1) AND (char_length(value) <= 2000)))
);

ALTER TABLE ONLY public.space_task_field_values FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_task_label_links (
    space_id text NOT NULL,
    task_id text NOT NULL,
    label_id text NOT NULL
);

ALTER TABLE ONLY public.space_task_label_links FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_task_labels (
    id text NOT NULL,
    space_id text NOT NULL,
    name text NOT NULL,
    tone smallint DEFAULT 0 NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_task_labels_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_task_labels_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 40))),
    CONSTRAINT space_task_labels_tone_check CHECK (((tone >= 0) AND (tone <= 7)))
);

ALTER TABLE ONLY public.space_task_labels FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_task_links (
    id text NOT NULL,
    space_id text NOT NULL,
    task_id text NOT NULL,
    url text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    created_by_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_task_links_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_task_links_title_check CHECK ((char_length(title) <= 200)),
    CONSTRAINT space_task_links_url_check CHECK (((char_length(url) >= 1) AND (char_length(url) <= 2000)))
);

ALTER TABLE ONLY public.space_task_links FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_task_relations (
    id text NOT NULL,
    space_id text NOT NULL,
    source_task_id text NOT NULL,
    target_task_id text NOT NULL,
    kind text NOT NULL,
    created_by_user_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_task_relations_check CHECK ((source_task_id <> target_task_id)),
    CONSTRAINT space_task_relations_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_task_relations_kind_check CHECK ((kind = ANY (ARRAY['blocks'::text, 'related'::text])))
);

ALTER TABLE ONLY public.space_task_relations FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_task_templates (
    id text NOT NULL,
    space_id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    priority text DEFAULT 'none'::text NOT NULL,
    label_ids jsonb DEFAULT '[]'::jsonb NOT NULL,
    field_values jsonb DEFAULT '{}'::jsonb NOT NULL,
    "position" integer DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_task_templates_description_check CHECK ((char_length(description) <= 20000)),
    CONSTRAINT space_task_templates_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_task_templates_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 40))),
    CONSTRAINT space_task_templates_priority_check CHECK ((priority = ANY (ARRAY['none'::text, 'low'::text, 'medium'::text, 'high'::text, 'urgent'::text]))),
    CONSTRAINT space_task_templates_title_check CHECK ((char_length(title) <= 240))
);

ALTER TABLE ONLY public.space_task_templates FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_tasks (
    id text NOT NULL,
    space_id text NOT NULL,
    project_id text NOT NULL,
    number bigint NOT NULL,
    title text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    status text NOT NULL,
    priority text DEFAULT 'none'::text NOT NULL,
    rank text NOT NULL COLLATE pg_catalog."C",
    assignee_user_id text,
    due_on date,
    parent_task_id text,
    created_by_user_id text,
    revision bigint DEFAULT 1 NOT NULL,
    completed_at timestamp with time zone,
    archived_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    start_on date,
    column_id text,
    recurrence jsonb,
    CONSTRAINT space_tasks_check1 CHECK (((parent_task_id IS NULL) OR (parent_task_id <> id))),
    CONSTRAINT space_tasks_dates_check CHECK (((start_on IS NULL) OR (due_on IS NULL) OR (start_on <= due_on))),
    CONSTRAINT space_tasks_description_check CHECK ((char_length(description) <= 20000)),
    CONSTRAINT space_tasks_id_check CHECK (((char_length(id) >= 1) AND (char_length(id) <= 128))),
    CONSTRAINT space_tasks_number_check CHECK ((number >= 1)),
    CONSTRAINT space_tasks_priority_check CHECK ((priority = ANY (ARRAY['none'::text, 'low'::text, 'medium'::text, 'high'::text, 'urgent'::text]))),
    CONSTRAINT space_tasks_rank_check CHECK (((char_length(rank) >= 1) AND (char_length(rank) <= 64))),
    CONSTRAINT space_tasks_status_check CHECK ((status = ANY (ARRAY['backlog'::text, 'todo'::text, 'in_progress'::text, 'in_review'::text, 'done'::text, 'canceled'::text]))),
    CONSTRAINT space_tasks_title_check CHECK (((char_length(title) >= 1) AND (char_length(title) <= 240)))
);

ALTER TABLE ONLY public.space_tasks FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_thread_reads (
    user_id text NOT NULL,
    thread_root_id text NOT NULL,
    read_message_seq bigint DEFAULT 0 NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

ALTER TABLE ONLY public.space_thread_reads FORCE ROW LEVEL SECURITY;

CREATE TABLE public.space_upload_reservations (
    upload_id text NOT NULL,
    space_id text NOT NULL,
    user_id text NOT NULL,
    reserved_bytes bigint NOT NULL,
    state text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT space_upload_reservations_reserved_bytes_check CHECK ((reserved_bytes > 0)),
    CONSTRAINT space_upload_reservations_state_check CHECK ((state = ANY (ARRAY['active'::text, 'consumed'::text, 'released'::text])))
);

ALTER TABLE ONLY public.space_upload_reservations FORCE ROW LEVEL SECURITY;

CREATE TABLE public.spaces (
    id text NOT NULL,
    owner_user_id text NOT NULL,
    name text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    security_domain_id text NOT NULL,
    lifecycle_state text DEFAULT 'active'::text NOT NULL,
    deletion_requested_at timestamp with time zone,
    permanent_delete_after timestamp with time zone,
    avatar_version bigint DEFAULT 0 NOT NULL,
    avatar_decoration jsonb DEFAULT '{}'::jsonb NOT NULL,
    approve_joins boolean DEFAULT false NOT NULL,
    require_second_factor boolean DEFAULT false NOT NULL,
    general_channel_name text DEFAULT 'general'::text NOT NULL,
    is_personal boolean DEFAULT false NOT NULL,
    CONSTRAINT spaces_avatar_version_check CHECK ((avatar_version >= 0)),
    CONSTRAINT spaces_lifecycle_state_check CHECK ((lifecycle_state = ANY (ARRAY['active'::text, 'pending_deletion'::text, 'deleted'::text]))),
    CONSTRAINT spaces_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 80)))
);

ALTER TABLE ONLY public.spaces FORCE ROW LEVEL SECURITY;

CREATE TABLE public.user_blocks (
    blocker_id text NOT NULL,
    blocked_id text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_blocks_check CHECK ((blocker_id <> blocked_id))
);

ALTER TABLE ONLY public.user_blocks FORCE ROW LEVEL SECURITY;

CREATE TABLE public.user_status (
    user_id text NOT NULL,
    chosen text DEFAULT 'online'::text NOT NULL,
    custom_text text,
    custom_emoji text,
    custom_expires_at timestamp with time zone,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_status_chosen_check CHECK ((chosen = ANY (ARRAY['online'::text, 'dnd'::text, 'invisible'::text]))),
    CONSTRAINT user_status_custom_emoji_check CHECK (((custom_emoji IS NULL) OR (char_length(custom_emoji) <= 32))),
    CONSTRAINT user_status_custom_text_check CHECK (((custom_text IS NULL) OR (char_length(custom_text) <= 128)))
);

ALTER TABLE ONLY public.user_status FORCE ROW LEVEL SECURITY;

CREATE TABLE public.user_work_sync (
    user_id text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    workspaces jsonb DEFAULT '[]'::jsonb NOT NULL,
    tabs jsonb DEFAULT '[]'::jsonb NOT NULL,
    bots jsonb DEFAULT '[]'::jsonb NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    presets jsonb DEFAULT '[]'::jsonb NOT NULL,
    workspace_overrides jsonb DEFAULT '[]'::jsonb NOT NULL,
    automation_owners jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT user_work_sync_bots_check CHECK (((jsonb_typeof(bots) = 'array'::text) AND (octet_length((bots)::text) <= 131072))),
    CONSTRAINT user_work_sync_revision_check CHECK ((revision >= 1)),
    CONSTRAINT user_work_sync_tabs_check CHECK (((jsonb_typeof(tabs) = 'array'::text) AND (octet_length((tabs)::text) <= 131072))),
    CONSTRAINT user_work_sync_workspaces_check CHECK (((jsonb_typeof(workspaces) = 'array'::text) AND (octet_length((workspaces)::text) <= 131072)))
);

ALTER TABLE ONLY public.user_work_sync FORCE ROW LEVEL SECURITY;

CREATE TABLE public.users (
    id text NOT NULL,
    email text NOT NULL,
    password_hash text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    license_id text NOT NULL,
    email_updates_enabled boolean DEFAULT false NOT NULL,
    analytics_enabled boolean DEFAULT false NOT NULL,
    error_reporting_enabled boolean DEFAULT false NOT NULL,
    username text NOT NULL,
    avatar_version bigint DEFAULT 0 NOT NULL,
    avatar_updated_at timestamp with time zone,
    lifecycle_state text DEFAULT 'active'::text NOT NULL,
    deletion_requested_at timestamp with time zone,
    anonymized_at timestamp with time zone,
    avatar_object_key text,
    provider text DEFAULT 'misty'::text NOT NULL,
    provider_subject text,
    email_verified_at timestamp with time zone,
    banner_version bigint DEFAULT 0 NOT NULL,
    banner_updated_at timestamp with time zone,
    banner_object_key text,
    avatar_decoration jsonb DEFAULT '{}'::jsonb NOT NULL,
    CONSTRAINT users_avatar_object_key_check CHECK (((avatar_object_key IS NULL) OR (avatar_object_key ~ '^avatars/avatar_[0-9a-f-]{36}$'::text) OR (avatar_object_key ~ '^avatars/[0-9a-f-]{36}-[0-9a-f]{16}$'::text))),
    CONSTRAINT users_banner_version_check CHECK ((banner_version >= 0)),
    CONSTRAINT users_lifecycle_state_check CHECK ((lifecycle_state = ANY (ARRAY['active'::text, 'pending_deletion'::text, 'deleted'::text]))),
    CONSTRAINT users_provider_check CHECK ((provider = ANY (ARRAY['misty'::text, 'google'::text]))),
    CONSTRAINT users_provider_identity_check CHECK ((((provider = 'misty'::text) AND (provider_subject IS NULL)) OR ((provider = 'google'::text) AND (password_hash = ''::text) AND (((provider_subject IS NOT NULL) AND (length(provider_subject) > 0)) OR (lifecycle_state = 'deleted'::text))))),
    CONSTRAINT users_username_format_check CHECK ((username ~ '^[a-z0-9_]{3,30}$'::text))
);

ALTER TABLE ONLY public.users FORCE ROW LEVEL SECURITY;

CREATE TABLE public.web_handoff_codes (
    token_hash text NOT NULL,
    user_id text NOT NULL,
    expires_at timestamp with time zone NOT NULL
);

ALTER TABLE ONLY public.web_handoff_codes FORCE ROW LEVEL SECURITY;

ALTER TABLE ONLY public.space_events ALTER COLUMN id SET DEFAULT nextval('public.space_events_id_seq'::regclass);

ALTER TABLE ONLY public.space_library_audit_events ALTER COLUMN id SET DEFAULT nextval('public.space_library_audit_events_id_seq'::regclass);

ALTER TABLE ONLY public.space_messages ALTER COLUMN seq SET DEFAULT nextval('public.space_messages_seq_seq'::regclass);

ALTER TABLE ONLY public.space_task_activity ALTER COLUMN id SET DEFAULT nextval('public.space_task_activity_id_seq'::regclass);

ALTER TABLE ONLY public.abuse_blocks
    ADD CONSTRAINT abuse_blocks_pkey PRIMARY KEY (block_key);

ALTER TABLE ONLY public.account_backup_codes
    ADD CONSTRAINT account_backup_codes_pkey PRIMARY KEY (user_id, code_hash);

ALTER TABLE ONLY public.account_call_sessions
    ADD CONSTRAINT account_call_sessions_pkey PRIMARY KEY (room, participant_sid);

ALTER TABLE ONLY public.account_controls
    ADD CONSTRAINT account_controls_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY public.account_deletion_requests
    ADD CONSTRAINT account_deletion_requests_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.account_deletion_requests
    ADD CONSTRAINT account_deletion_requests_status_token_hash_key UNIQUE (status_token_hash);

ALTER TABLE ONLY public.account_devices
    ADD CONSTRAINT account_devices_pkey PRIMARY KEY (user_id, device_id);

ALTER TABLE ONLY public.account_notices
    ADD CONSTRAINT account_notices_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.account_second_factors
    ADD CONSTRAINT account_second_factors_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY public.account_setup_keys
    ADD CONSTRAINT account_setup_keys_pkey PRIMARY KEY (key_hash);

ALTER TABLE ONLY public.account_sign_in_keys
    ADD CONSTRAINT account_sign_in_keys_pkey PRIMARY KEY (user_id, dpop_jkt);

ALTER TABLE ONLY public.cloud_connections
    ADD CONSTRAINT cloud_connections_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.cloud_connections
    ADD CONSTRAINT cloud_connections_user_id_name_key UNIQUE (user_id, name);

ALTER TABLE ONLY public.cloud_connections
    ADD CONSTRAINT cloud_connections_user_id_provider_account_id_key UNIQUE (user_id, provider, account_id);

ALTER TABLE ONLY public.collab_documents
    ADD CONSTRAINT collab_documents_pkey PRIMARY KEY (room_id);

ALTER TABLE ONLY public.collab_history
    ADD CONSTRAINT collab_history_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.collab_rooms
    ADD CONSTRAINT collab_rooms_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.collab_rooms
    ADD CONSTRAINT collab_rooms_space_id_room_key_key UNIQUE (space_id, room_key);

ALTER TABLE ONLY public.device_presence
    ADD CONSTRAINT device_presence_pkey PRIMARY KEY (connection_id);

ALTER TABLE ONLY public.device_sign_in_requests
    ADD CONSTRAINT device_sign_in_requests_pkey PRIMARY KEY (id_hash);

ALTER TABLE ONLY public.email_outbox
    ADD CONSTRAINT email_outbox_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.google_reauthentication_tokens
    ADD CONSTRAINT google_reauthentication_tokens_pkey PRIMARY KEY (token_hash);

ALTER TABLE ONLY public.google_sign_in_flows
    ADD CONSTRAINT google_sign_in_flows_pkey PRIMARY KEY (state_hash);

ALTER TABLE ONLY public.google_sign_in_flows
    ADD CONSTRAINT google_sign_in_flows_poll_hash_key UNIQUE (poll_hash);

ALTER TABLE ONLY public.invite_codes
    ADD CONSTRAINT invite_codes_code_key UNIQUE (code);

ALTER TABLE ONLY public.invite_codes
    ADD CONSTRAINT invite_codes_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY public.library_blobs
    ADD CONSTRAINT library_blobs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.library_blobs
    ADD CONSTRAINT library_blobs_r2_object_key_key UNIQUE (r2_object_key);

ALTER TABLE ONLY public.library_derivatives
    ADD CONSTRAINT library_derivatives_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.library_files
    ADD CONSTRAINT library_files_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.library_legal_holds
    ADD CONSTRAINT library_legal_holds_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.library_processing_jobs
    ADD CONSTRAINT library_processing_jobs_job_kind_target_kind_target_id_key UNIQUE (job_kind, target_kind, target_id);

ALTER TABLE ONLY public.library_processing_jobs
    ADD CONSTRAINT library_processing_jobs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.licenses
    ADD CONSTRAINT licenses_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.licenses
    ADD CONSTRAINT licenses_user_id_key UNIQUE (user_id);

ALTER TABLE ONLY public.owner_agent_sessions
    ADD CONSTRAINT owner_agent_sessions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.owner_bot_mentions
    ADD CONSTRAINT owner_bot_mentions_owner_user_id_bot_id_space_id_source_mes_key UNIQUE (owner_user_id, bot_id, space_id, source_message_id);

ALTER TABLE ONLY public.owner_bot_mentions
    ADD CONSTRAINT owner_bot_mentions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.owner_bots
    ADD CONSTRAINT owner_bots_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.owner_memory_items
    ADD CONSTRAINT owner_memory_items_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.owner_storage_usage
    ADD CONSTRAINT owner_storage_usage_pkey PRIMARY KEY (owner_user_id);

ALTER TABLE ONLY public.owner_workspace_threads
    ADD CONSTRAINT owner_workspace_threads_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.owner_workspaces
    ADD CONSTRAINT owner_workspaces_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.password_reset_tokens
    ADD CONSTRAINT password_reset_tokens_hashed_token_key UNIQUE (hashed_token);

ALTER TABLE ONLY public.password_reset_tokens
    ADD CONSTRAINT password_reset_tokens_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY public.pending_accounts
    ADD CONSTRAINT pending_accounts_pkey PRIMARY KEY (email);

ALTER TABLE ONLY public.pending_accounts
    ADD CONSTRAINT pending_accounts_token_hash_key UNIQUE (token_hash);

ALTER TABLE ONLY public.project_members
    ADD CONSTRAINT project_members_pkey PRIMARY KEY (project_id, user_id);

ALTER TABLE ONLY public.push_outbox
    ADD CONSTRAINT push_outbox_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.realtime_tickets
    ADD CONSTRAINT realtime_tickets_pkey PRIMARY KEY (token_hash);

ALTER TABLE ONLY public.second_factor_challenges
    ADD CONSTRAINT second_factor_challenges_pkey PRIMARY KEY (id_hash);

ALTER TABLE ONLY public.security_domains
    ADD CONSTRAINT security_domains_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.server_alerts
    ADD CONSTRAINT server_alerts_pkey PRIMARY KEY (probe);

ALTER TABLE ONLY public.server_installation_state
    ADD CONSTRAINT server_installation_state_pkey PRIMARY KEY (singleton);

ALTER TABLE ONLY public.session_push_filters
    ADD CONSTRAINT session_push_filters_pkey PRIMARY KEY (session_hash);

ALTER TABLE ONLY public.session_push_targets
    ADD CONSTRAINT session_push_targets_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.session_push_targets
    ADD CONSTRAINT session_push_targets_session_hash_kind_thread_id_key UNIQUE (session_hash, kind, thread_id);

ALTER TABLE ONLY public.sessions
    ADD CONSTRAINT sessions_pkey PRIMARY KEY (token_hash);

ALTER TABLE ONLY public.space_artifact_versions
    ADD CONSTRAINT space_artifact_versions_pkey PRIMARY KEY (artifact_id, version);

ALTER TABLE ONLY public.space_artifacts
    ADD CONSTRAINT space_artifacts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_artifacts
    ADD CONSTRAINT space_artifacts_space_artifact_key UNIQUE (space_id, id);

ALTER TABLE ONLY public.space_boosts
    ADD CONSTRAINT space_boosts_pkey PRIMARY KEY (space_id, user_id);

ALTER TABLE ONLY public.space_channel_categories
    ADD CONSTRAINT space_channel_categories_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_conversation_members
    ADD CONSTRAINT space_conversation_members_person_unique UNIQUE (conversation_id, user_id);

ALTER TABLE ONLY public.space_conversation_overwrites
    ADD CONSTRAINT space_conversation_overwrites_role_key UNIQUE (conversation_id, role_id);

ALTER TABLE ONLY public.space_conversation_overwrites
    ADD CONSTRAINT space_conversation_overwrites_user_key UNIQUE (conversation_id, user_id);

ALTER TABLE ONLY public.space_conversation_reads
    ADD CONSTRAINT space_conversation_reads_pkey PRIMARY KEY (conversation_id, user_id);

ALTER TABLE ONLY public.space_conversations
    ADD CONSTRAINT space_conversations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_creation_requests
    ADD CONSTRAINT space_creation_requests_pkey PRIMARY KEY (user_id, idempotency_key);

ALTER TABLE ONLY public.space_event_horizon
    ADD CONSTRAINT space_event_horizon_pkey PRIMARY KEY (space_id);

ALTER TABLE ONLY public.space_events
    ADD CONSTRAINT space_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_invitations
    ADD CONSTRAINT space_invitations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_item_aliases
    ADD CONSTRAINT space_item_aliases_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_item_aliases
    ADD CONSTRAINT space_item_aliases_space_id_normalized_alias_key UNIQUE (space_id, normalized_alias);

ALTER TABLE ONLY public.space_item_aliases
    ADD CONSTRAINT space_item_aliases_space_id_target_kind_target_id_key UNIQUE (space_id, target_kind, target_id);

ALTER TABLE ONLY public.space_join_requests
    ADD CONSTRAINT space_join_requests_pkey PRIMARY KEY (space_id, user_id);

ALTER TABLE ONLY public.space_library_audit_events
    ADD CONSTRAINT space_library_audit_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_library_uploads
    ADD CONSTRAINT space_library_uploads_object_key_key UNIQUE (object_key);

ALTER TABLE ONLY public.space_library_uploads
    ADD CONSTRAINT space_library_uploads_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_member_roles
    ADD CONSTRAINT space_member_roles_pkey PRIMARY KEY (space_id, user_id, role_id);

ALTER TABLE ONLY public.space_members
    ADD CONSTRAINT space_members_pkey PRIMARY KEY (space_id, user_id);

ALTER TABLE ONLY public.space_memory_publications
    ADD CONSTRAINT space_memory_publications_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_message_attachments
    ADD CONSTRAINT space_message_attachments_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_message_attachments
    ADD CONSTRAINT space_message_attachments_upload_id_key UNIQUE (upload_id);

ALTER TABLE ONLY public.space_message_pins
    ADD CONSTRAINT space_message_pins_pkey PRIMARY KEY (message_id);

ALTER TABLE ONLY public.space_message_reactions
    ADD CONSTRAINT space_message_reactions_pkey PRIMARY KEY (message_id, user_id, emoji);

ALTER TABLE ONLY public.space_messages
    ADD CONSTRAINT space_messages_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_messages
    ADD CONSTRAINT space_messages_seq_key UNIQUE (seq);

ALTER TABLE ONLY public.space_project_columns
    ADD CONSTRAINT space_project_columns_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_project_fields
    ADD CONSTRAINT space_project_fields_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_project_setups
    ADD CONSTRAINT space_project_setups_pkey PRIMARY KEY (project_id);

ALTER TABLE ONLY public.space_projects
    ADD CONSTRAINT space_projects_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_projects
    ADD CONSTRAINT space_projects_space_id_key_key UNIQUE (space_id, key);

ALTER TABLE ONLY public.space_provider_credentials
    ADD CONSTRAINT space_provider_credentials_integration_id_key UNIQUE (integration_id);

ALTER TABLE ONLY public.space_provider_credentials
    ADD CONSTRAINT space_provider_credentials_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_provider_credentials
    ADD CONSTRAINT space_provider_credentials_space_id_user_id_provider_accoun_key UNIQUE (space_id, user_id, provider, account_id);

ALTER TABLE ONLY public.space_roles
    ADD CONSTRAINT space_roles_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_roles
    ADD CONSTRAINT space_roles_position_key UNIQUE (space_id, "position") DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE ONLY public.space_roles
    ADD CONSTRAINT space_roles_space_role_key UNIQUE (space_id, id);

ALTER TABLE ONLY public.space_storage_contributions
    ADD CONSTRAINT space_storage_contributions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_storage_contributions
    ADD CONSTRAINT space_storage_contributions_space_id_user_id_source_kind_so_key UNIQUE (space_id, user_id, source_kind, source_id);

ALTER TABLE ONLY public.space_storage_usage
    ADD CONSTRAINT space_storage_usage_pkey PRIMARY KEY (space_id);

ALTER TABLE ONLY public.space_task_activity
    ADD CONSTRAINT space_task_activity_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_task_comments
    ADD CONSTRAINT space_task_comments_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_task_field_values
    ADD CONSTRAINT space_task_field_values_pkey PRIMARY KEY (task_id, field_id);

ALTER TABLE ONLY public.space_task_label_links
    ADD CONSTRAINT space_task_label_links_pkey PRIMARY KEY (task_id, label_id);

ALTER TABLE ONLY public.space_task_labels
    ADD CONSTRAINT space_task_labels_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_task_links
    ADD CONSTRAINT space_task_links_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_task_relations
    ADD CONSTRAINT space_task_relations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_task_templates
    ADD CONSTRAINT space_task_templates_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_tasks
    ADD CONSTRAINT space_tasks_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.space_tasks
    ADD CONSTRAINT space_tasks_project_id_number_key UNIQUE (project_id, number);

ALTER TABLE ONLY public.space_thread_reads
    ADD CONSTRAINT space_thread_reads_pkey PRIMARY KEY (user_id, thread_root_id);

ALTER TABLE ONLY public.space_upload_reservations
    ADD CONSTRAINT space_upload_reservations_pkey PRIMARY KEY (upload_id);

ALTER TABLE ONLY public.spaces
    ADD CONSTRAINT spaces_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.user_blocks
    ADD CONSTRAINT user_blocks_pkey PRIMARY KEY (blocker_id, blocked_id);

ALTER TABLE ONLY public.user_status
    ADD CONSTRAINT user_status_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY public.user_work_sync
    ADD CONSTRAINT user_work_sync_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY public.users
    ADD CONSTRAINT users_email_key UNIQUE (email);

ALTER TABLE ONLY public.users
    ADD CONSTRAINT users_pkey PRIMARY KEY (id);

ALTER TABLE ONLY public.web_handoff_codes
    ADD CONSTRAINT web_handoff_codes_pkey PRIMARY KEY (token_hash);

CREATE INDEX abuse_blocks_active_idx ON public.abuse_blocks USING btree (blocked_until);

CREATE INDEX account_call_sessions_left_idx ON public.account_call_sessions USING btree (left_at) WHERE (left_at IS NOT NULL);

CREATE INDEX account_call_sessions_open_idx ON public.account_call_sessions USING btree (room) WHERE (left_at IS NULL);

CREATE INDEX account_call_sessions_user_idx ON public.account_call_sessions USING btree (user_id, joined_at);

CREATE INDEX account_controls_delete_at_idx ON public.account_controls USING btree (delete_at) WHERE (delete_at IS NOT NULL);

CREATE INDEX account_controls_suspended_idx ON public.account_controls USING btree (user_id) WHERE (suspended_at IS NOT NULL);

CREATE UNIQUE INDEX account_deletion_requests_active_user_idx ON public.account_deletion_requests USING btree (user_id) WHERE (status = ANY (ARRAY['processing'::text, 'scheduled'::text]));

CREATE INDEX account_deletion_requests_due_idx ON public.account_deletion_requests USING btree (status, purge_after);

CREATE UNIQUE INDEX account_devices_one_main ON public.account_devices USING btree (user_id) WHERE is_main;

CREATE INDEX account_notices_unseen_idx ON public.account_notices USING btree (user_id) WHERE (seen_at IS NULL);

CREATE INDEX account_setup_keys_user_idx ON public.account_setup_keys USING btree (user_id, created_at DESC);

CREATE INDEX account_sign_in_keys_seen ON public.account_sign_in_keys USING btree (last_seen_at);

CREATE INDEX cloud_connections_user_idx ON public.cloud_connections USING btree (user_id) WHERE (revoked_at IS NULL);

CREATE INDEX collab_history_room_idx ON public.collab_history USING btree (room_id, created_at, id);

CREATE INDEX device_presence_device ON public.device_presence USING btree (user_id, device_id, role);

CREATE INDEX device_presence_instance ON public.device_presence USING btree (instance_id);

CREATE INDEX device_sign_in_requests_expires_idx ON public.device_sign_in_requests USING btree (expires_at);

CREATE UNIQUE INDEX device_sign_in_requests_pending_code_idx ON public.device_sign_in_requests USING btree (code_prefix) WHERE (state = 'pending'::text);

CREATE INDEX device_sign_in_requests_user_idx ON public.device_sign_in_requests USING btree (approved_user_id) WHERE (approved_user_id IS NOT NULL);

CREATE UNIQUE INDEX email_outbox_closing ON public.email_outbox USING btree (user_id, kind, delete_at) WHERE (kind = ANY (ARRAY['closed'::text, 'deletion_warning'::text]));

CREATE INDEX email_outbox_due ON public.email_outbox USING btree (send_after) WHERE (state = 'pending'::text);

CREATE INDEX email_outbox_invitation ON public.email_outbox USING btree (invitation_id) WHERE (invitation_id IS NOT NULL);

CREATE INDEX email_outbox_user ON public.email_outbox USING btree (user_id);

CREATE INDEX google_sign_in_flows_expiry_idx ON public.google_sign_in_flows USING btree (expires_at);

CREATE INDEX idx_password_reset_tokens_expires_at ON public.password_reset_tokens USING btree (expires_at);

CREATE INDEX idx_sessions_expires_at ON public.sessions USING btree (expires_at);

CREATE INDEX idx_sessions_user_id ON public.sessions USING btree (user_id);

CREATE UNIQUE INDEX library_blobs_domain_digest_idx ON public.library_blobs USING btree (security_domain_id, sha256, byte_size) WHERE (lifecycle_state <> 'deleted'::text);

CREATE INDEX library_derivatives_file_idx ON public.library_derivatives USING btree (source_file_id, kind);

CREATE INDEX library_files_blob_idx ON public.library_files USING btree (blob_id);

CREATE INDEX library_files_domain_idx ON public.library_files USING btree (security_domain_id, created_at DESC);

CREATE INDEX library_legal_holds_target_idx ON public.library_legal_holds USING btree (target_kind, target_id) WHERE active;

CREATE INDEX login_failures_failed_at_idx ON public.login_failures USING btree (failed_at);

CREATE INDEX login_failures_key_idx ON public.login_failures USING btree (key, failed_at DESC);

CREATE UNIQUE INDEX one_personal_space_per_owner ON public.spaces USING btree (owner_user_id) WHERE is_personal;

CREATE INDEX owner_agent_sessions_owner_server_ws_idx ON public.owner_agent_sessions USING btree (owner_user_id, server_id, workspace_id);

CREATE INDEX owner_agent_sessions_thread_idx ON public.owner_agent_sessions USING btree (owner_user_id, server_id, thread_id) WHERE (thread_id IS NOT NULL);

CREATE INDEX owner_bot_mentions_owner_bot_idx ON public.owner_bot_mentions USING btree (owner_user_id, bot_id, created_at DESC);

CREATE INDEX owner_bot_mentions_space_idx ON public.owner_bot_mentions USING btree (space_id, source_message_id);

CREATE INDEX owner_bots_owner_server_idx ON public.owner_bots USING btree (owner_user_id, server_id);

CREATE INDEX owner_memory_items_owner_server_idx ON public.owner_memory_items USING btree (owner_user_id, server_id, updated_at DESC);

CREATE INDEX owner_workspace_threads_owner_ws_idx ON public.owner_workspace_threads USING btree (owner_user_id, server_id, workspace_id, updated_at DESC);

CREATE UNIQUE INDEX owner_workspace_threads_unique_name_idx ON public.owner_workspace_threads USING btree (workspace_id, lower(name)) WHERE (archived_at IS NULL);

CREATE INDEX pending_accounts_expiry ON public.pending_accounts USING btree (expires_at);

CREATE INDEX project_members_user ON public.project_members USING btree (user_id, space_id);

CREATE INDEX push_outbox_due ON public.push_outbox USING btree (send_after);

CREATE INDEX push_outbox_target ON public.push_outbox USING btree (target_id, collapse);

CREATE INDEX push_outbox_waiting_turn ON public.push_outbox USING btree (collapse) WHERE (code = 'turn.waiting'::text);

CREATE INDEX realtime_tickets_expiry_idx ON public.realtime_tickets USING btree (expires_at);

CREATE INDEX second_factor_challenges_user ON public.second_factor_challenges USING btree (user_id);

CREATE UNIQUE INDEX security_domains_personal_owner_idx ON public.security_domains USING btree (owner_user_id) WHERE (kind = 'personal'::text);

CREATE UNIQUE INDEX security_domains_space_idx ON public.security_domains USING btree (space_id) WHERE (kind = 'space'::text);

CREATE INDEX session_push_targets_user ON public.session_push_targets USING btree (user_id, kind);

CREATE INDEX sessions_parent ON public.sessions USING btree (parent_hash) WHERE (parent_hash IS NOT NULL);

CREATE INDEX sessions_user_jkt ON public.sessions USING btree (user_id, dpop_jkt);

CREATE INDEX space_artifact_versions_blob_idx ON public.space_artifact_versions USING btree (blob_key);

CREATE INDEX space_artifact_versions_saved_by_idx ON public.space_artifact_versions USING btree (saved_by_user_id);

CREATE INDEX space_artifact_versions_space_idx ON public.space_artifact_versions USING btree (space_id);

CREATE INDEX space_artifacts_created_by_idx ON public.space_artifacts USING btree (created_by);

CREATE INDEX space_artifacts_recent_idx ON public.space_artifacts USING btree (space_id, updated_at DESC, id DESC);

CREATE INDEX space_artifacts_updated_by_idx ON public.space_artifacts USING btree (updated_by);

CREATE INDEX space_boosts_user_idx ON public.space_boosts USING btree (user_id);

CREATE UNIQUE INDEX space_channel_categories_default ON public.space_channel_categories USING btree (space_id) WHERE is_default;

CREATE INDEX space_channel_categories_order ON public.space_channel_categories USING btree (space_id, "position", created_at);

CREATE INDEX space_conversation_members_user_idx ON public.space_conversation_members USING btree (user_id, conversation_id);

CREATE INDEX space_conversation_overwrites_role_idx ON public.space_conversation_overwrites USING btree (role_id);

CREATE INDEX space_conversation_overwrites_user_idx ON public.space_conversation_overwrites USING btree (user_id) WHERE (user_id IS NOT NULL);

CREATE INDEX space_conversation_reads_user_idx ON public.space_conversation_reads USING btree (user_id, conversation_id);

CREATE INDEX space_conversations_category ON public.space_conversations USING btree (category_id) WHERE (category_id IS NOT NULL);

CREATE UNIQUE INDEX space_conversations_direct_key ON public.space_conversations USING btree (space_id, direct_key) WHERE (direct_key IS NOT NULL);

CREATE INDEX space_conversations_space_idx ON public.space_conversations USING btree (space_id, updated_at DESC);

CREATE INDEX space_events_created_idx ON public.space_events USING btree (created_at);

CREATE INDEX space_events_replay_idx ON public.space_events USING btree (id, created_at);

CREATE INDEX space_events_space_idx ON public.space_events USING btree (space_id, id);

CREATE UNIQUE INDEX space_invitations_active_email_idx ON public.space_invitations USING btree (space_id, lower(invited_email)) WHERE ((revoked_at IS NULL) AND (consumed_at IS NULL));

CREATE INDEX space_invitations_active_user_idx ON public.space_invitations USING btree (invited_user_id, expires_at) WHERE ((revoked_at IS NULL) AND (consumed_at IS NULL));

CREATE UNIQUE INDEX space_invitations_token_hash_idx ON public.space_invitations USING btree (token_hash);

CREATE INDEX space_invitations_user_idx ON public.space_invitations USING btree (invited_user_id, expires_at);

CREATE INDEX space_library_audit_space_idx ON public.space_library_audit_events USING btree (space_id, created_at DESC);

CREATE INDEX space_library_uploads_artifact_idx ON public.space_library_uploads USING btree (space_id, user_id, client_sha256, requested_byte_size) WHERE (purpose = 'artifact'::text);

CREATE INDEX space_library_uploads_conversation_idx ON public.space_library_uploads USING btree (conversation_id) WHERE (conversation_id IS NOT NULL);

CREATE INDEX space_library_uploads_expiry_idx ON public.space_library_uploads USING btree (state, expires_at);

CREATE INDEX space_library_uploads_user_idx ON public.space_library_uploads USING btree (space_id, user_id, created_at DESC);

CREATE UNIQUE INDEX space_member_portrait_slot ON public.space_members USING btree (space_id, portrait_slot) WHERE (portrait_slot IS NOT NULL);

CREATE INDEX space_member_roles_role_idx ON public.space_member_roles USING btree (role_id);

CREATE UNIQUE INDEX space_members_one_owner_idx ON public.space_members USING btree (space_id) WHERE (role = 'owner'::text);

CREATE INDEX space_members_user_idx ON public.space_members USING btree (user_id);

CREATE INDEX space_memory_publications_space_idx ON public.space_memory_publications USING btree (space_id, updated_at DESC);

CREATE INDEX space_message_attachments_message_idx ON public.space_message_attachments USING btree (message_id);

CREATE INDEX space_message_attachments_space_idx ON public.space_message_attachments USING btree (space_id, created_at DESC);

CREATE INDEX space_message_attachments_task ON public.space_message_attachments USING btree (task_id, created_at) WHERE (task_id IS NOT NULL);

CREATE INDEX space_message_pins_space_idx ON public.space_message_pins USING btree (space_id, pinned_at DESC);

CREATE INDEX space_message_reactions_message_idx ON public.space_message_reactions USING btree (message_id, created_at);

CREATE INDEX space_message_reactions_space_idx ON public.space_message_reactions USING btree (space_id, created_at DESC);

CREATE INDEX space_messages_expiry_idx ON public.space_messages USING btree (expires_at);

CREATE INDEX space_messages_history_idx ON public.space_messages USING btree (space_id, conversation_id, seq DESC);

CREATE INDEX space_messages_reply_idx ON public.space_messages USING btree (reply_to_message_id);

CREATE INDEX space_messages_search_idx ON public.space_messages USING gin (search_tsv);

CREATE UNIQUE INDEX space_messages_sender_client_nonce_idx ON public.space_messages USING btree (sender_user_id, client_nonce) WHERE (client_nonce IS NOT NULL);

CREATE INDEX space_messages_thread_idx ON public.space_messages USING btree (thread_root_id, seq) WHERE (thread_root_id IS NOT NULL);

CREATE INDEX space_project_columns_project ON public.space_project_columns USING btree (project_id, "position");

CREATE INDEX space_project_fields_project ON public.space_project_fields USING btree (project_id, "position");

CREATE INDEX space_projects_creator ON public.space_projects USING btree (created_by_user_id) WHERE (created_by_user_id IS NOT NULL);

CREATE INDEX space_projects_order ON public.space_projects USING btree (space_id, "position", created_at);

CREATE UNIQUE INDEX space_projects_thread_scope ON public.space_projects USING btree (space_id, id);

CREATE INDEX space_provider_credentials_owner_idx ON public.space_provider_credentials USING btree (user_id, space_id, provider);

CREATE UNIQUE INDEX space_roles_one_default_idx ON public.space_roles USING btree (space_id) WHERE is_default;

CREATE INDEX space_storage_contributions_usage_idx ON public.space_storage_contributions USING btree (space_id, user_id, state);

CREATE INDEX space_task_activity_actor ON public.space_task_activity USING btree (actor_user_id) WHERE (actor_user_id IS NOT NULL);

CREATE INDEX space_task_activity_task ON public.space_task_activity USING btree (task_id, id);

CREATE INDEX space_task_comments_author ON public.space_task_comments USING btree (author_user_id) WHERE (author_user_id IS NOT NULL);

CREATE INDEX space_task_comments_task ON public.space_task_comments USING btree (task_id, created_at);

CREATE INDEX space_task_field_values_field ON public.space_task_field_values USING btree (field_id);

CREATE INDEX space_task_label_links_label ON public.space_task_label_links USING btree (label_id);

CREATE UNIQUE INDEX space_task_labels_name ON public.space_task_labels USING btree (space_id, lower(name));

CREATE INDEX space_task_links_creator ON public.space_task_links USING btree (created_by_user_id) WHERE (created_by_user_id IS NOT NULL);

CREATE INDEX space_task_links_task ON public.space_task_links USING btree (task_id, created_at);

CREATE INDEX space_task_relations_creator ON public.space_task_relations USING btree (created_by_user_id) WHERE (created_by_user_id IS NOT NULL);

CREATE UNIQUE INDEX space_task_relations_pair ON public.space_task_relations USING btree (LEAST(source_task_id, target_task_id), GREATEST(source_task_id, target_task_id));

CREATE INDEX space_task_relations_target ON public.space_task_relations USING btree (target_task_id);

CREATE INDEX space_task_templates_project ON public.space_task_templates USING btree (project_id, "position");

CREATE INDEX space_tasks_assignee ON public.space_tasks USING btree (assignee_user_id) WHERE (assignee_user_id IS NOT NULL);

CREATE INDEX space_tasks_board ON public.space_tasks USING btree (space_id, project_id, status, rank) WHERE (archived_at IS NULL);

CREATE INDEX space_tasks_column ON public.space_tasks USING btree (column_id) WHERE (column_id IS NOT NULL);

CREATE INDEX space_tasks_creator ON public.space_tasks USING btree (created_by_user_id) WHERE (created_by_user_id IS NOT NULL);

CREATE INDEX space_tasks_done ON public.space_tasks USING btree (project_id, completed_at DESC) WHERE (status = ANY (ARRAY['done'::text, 'canceled'::text]));

CREATE INDEX space_tasks_parent ON public.space_tasks USING btree (parent_task_id) WHERE (parent_task_id IS NOT NULL);

CREATE INDEX space_thread_reads_root_idx ON public.space_thread_reads USING btree (thread_root_id);

CREATE INDEX space_upload_reservations_usage_idx ON public.space_upload_reservations USING btree (space_id, user_id, state);

CREATE INDEX spaces_lifecycle_owner_idx ON public.spaces USING btree (owner_user_id, lifecycle_state, created_at);

CREATE INDEX spaces_owner_idx ON public.spaces USING btree (owner_user_id, created_at);

CREATE INDEX spaces_security_domain_idx ON public.spaces USING btree (security_domain_id);

CREATE INDEX user_blocks_blocked_idx ON public.user_blocks USING btree (blocked_id);

CREATE UNIQUE INDEX users_avatar_object_key_idx ON public.users USING btree (avatar_object_key) WHERE (avatar_object_key IS NOT NULL);

CREATE UNIQUE INDEX users_email_normalized_unique_idx ON public.users USING btree (lower(email));

CREATE UNIQUE INDEX users_provider_subject_unique_idx ON public.users USING btree (provider, provider_subject) WHERE (provider_subject IS NOT NULL);

CREATE UNIQUE INDEX users_username_unique_idx ON public.users USING btree (lower(username));

CREATE INDEX web_handoff_codes_expires_idx ON public.web_handoff_codes USING btree (expires_at);

CREATE TRIGGER abuse_block_notify AFTER INSERT OR DELETE OR UPDATE OF blocked_until, block_seconds ON public.abuse_blocks FOR EACH ROW EXECUTE FUNCTION public.misty_notify_worker_queue('abuse-blocks', 'abuse-retention');

CREATE TRIGGER account_closing_notify AFTER INSERT OR UPDATE OF delete_at ON public.account_controls FOR EACH ROW WHEN ((new.delete_at IS NOT NULL)) EXECUTE FUNCTION public.misty_notify_worker_queue('account-deletion');

CREATE TRIGGER account_deletion_insert_notify AFTER INSERT ON public.account_deletion_requests FOR EACH ROW EXECUTE FUNCTION public.misty_notify_worker_queue('account-deletion');

CREATE TRIGGER account_deletion_update_notify AFTER UPDATE OF status, purge_after, cleanup_owner ON public.account_deletion_requests FOR EACH ROW WHEN ((((old.status IS DISTINCT FROM new.status) OR (old.purge_after IS DISTINCT FROM new.purge_after)) OR (old.cleanup_owner IS DISTINCT FROM new.cleanup_owner))) EXECUTE FUNCTION public.misty_notify_worker_queue('account-deletion');

CREATE TRIGGER guard_personal_space BEFORE UPDATE OF is_personal, owner_user_id ON public.spaces FOR EACH ROW EXECUTE FUNCTION public.guard_personal_space();

CREATE TRIGGER misty_drop_empty_domain BEFORE DELETE ON public.users FOR EACH ROW EXECUTE FUNCTION public.misty_drop_empty_personal_domain();

CREATE TRIGGER misty_provision_personal_domain AFTER INSERT ON public.users FOR EACH ROW EXECUTE FUNCTION public.misty_personal_domain_on_signup();

CREATE TRIGGER owner_workspaces_immutable_owner BEFORE UPDATE ON public.owner_workspaces FOR EACH ROW EXECUTE FUNCTION public.misty_owner_workspaces_immutable_owner();

CREATE TRIGGER personal_space_invites BEFORE INSERT OR UPDATE OF space_id, expires_at, revoked_at, consumed_at ON public.space_invitations FOR EACH ROW WHEN (((new.revoked_at IS NULL) AND (new.consumed_at IS NULL))) EXECUTE FUNCTION public.guard_personal_space_access();

CREATE TRIGGER personal_space_joins BEFORE INSERT OR UPDATE OF space_id ON public.space_join_requests FOR EACH ROW EXECUTE FUNCTION public.guard_personal_space_access();

CREATE TRIGGER personal_space_members BEFORE INSERT OR UPDATE OF space_id, user_id, role ON public.space_members FOR EACH ROW EXECUTE FUNCTION public.guard_personal_space_access();

CREATE TRIGGER push_outbox_insert_notify AFTER INSERT ON public.push_outbox FOR EACH ROW EXECUTE FUNCTION public.misty_notify_worker_queue('push');

CREATE TRIGGER push_outbox_update_notify AFTER UPDATE OF send_after ON public.push_outbox FOR EACH ROW WHEN ((old.send_after IS DISTINCT FROM new.send_after)) EXECUTE FUNCTION public.misty_notify_worker_queue('push');

CREATE TRIGGER sessions_ended AFTER DELETE ON public.sessions FOR EACH ROW EXECUTE FUNCTION public.misty_session_ended();

CREATE TRIGGER space_member_assign_portrait BEFORE INSERT OR UPDATE OF space_id, portrait_slot ON public.space_members FOR EACH ROW EXECUTE FUNCTION public.misty_assign_space_portrait();

CREATE TRIGGER space_member_release_portrait AFTER DELETE ON public.space_members FOR EACH ROW WHEN ((old.portrait_slot IS NOT NULL)) EXECUTE FUNCTION public.misty_release_space_portrait();

CREATE TRIGGER space_members_join_group_chats AFTER INSERT ON public.space_members FOR EACH ROW EXECUTE FUNCTION public.misty_space_member_joins_group_chats();

CREATE TRIGGER space_members_left_channels AFTER DELETE ON public.space_members FOR EACH ROW EXECUTE FUNCTION public.misty_space_member_left_channels();

CREATE TRIGGER space_members_left_projects AFTER DELETE ON public.space_members FOR EACH ROW EXECUTE FUNCTION public.misty_space_member_left();

CREATE TRIGGER space_usage_owner_pool_sync AFTER INSERT OR DELETE OR UPDATE ON public.space_storage_usage FOR EACH ROW EXECUTE FUNCTION public.sync_owner_storage_from_space_usage();

CREATE TRIGGER spaces_owner_pool_sync AFTER UPDATE OF owner_user_id, lifecycle_state ON public.spaces FOR EACH ROW EXECUTE FUNCTION public.sync_owner_storage_after_transfer();

ALTER TABLE ONLY public.account_backup_codes
    ADD CONSTRAINT account_backup_codes_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.account_call_sessions
    ADD CONSTRAINT account_call_sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.account_controls
    ADD CONSTRAINT account_controls_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.account_deletion_requests
    ADD CONSTRAINT account_deletion_requests_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.account_devices
    ADD CONSTRAINT account_devices_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.account_notices
    ADD CONSTRAINT account_notices_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.account_second_factors
    ADD CONSTRAINT account_second_factors_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.account_setup_keys
    ADD CONSTRAINT account_setup_keys_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.account_sign_in_keys
    ADD CONSTRAINT account_sign_in_keys_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.cloud_connections
    ADD CONSTRAINT cloud_connections_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.collab_documents
    ADD CONSTRAINT collab_documents_room_id_fkey FOREIGN KEY (room_id) REFERENCES public.collab_rooms(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.collab_history
    ADD CONSTRAINT collab_history_room_id_fkey FOREIGN KEY (room_id) REFERENCES public.collab_rooms(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.collab_rooms
    ADD CONSTRAINT collab_rooms_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.device_presence
    ADD CONSTRAINT device_presence_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.device_sign_in_requests
    ADD CONSTRAINT device_sign_in_requests_approved_user_id_fkey FOREIGN KEY (approved_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.email_outbox
    ADD CONSTRAINT email_outbox_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.google_reauthentication_tokens
    ADD CONSTRAINT google_reauthentication_tokens_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.google_sign_in_flows
    ADD CONSTRAINT google_sign_in_flows_reauthenticate_user_id_fkey FOREIGN KEY (reauthenticate_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.google_sign_in_flows
    ADD CONSTRAINT google_sign_in_flows_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.invite_codes
    ADD CONSTRAINT invite_codes_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.library_blobs
    ADD CONSTRAINT library_blobs_security_domain_id_fkey FOREIGN KEY (security_domain_id) REFERENCES public.security_domains(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.library_derivatives
    ADD CONSTRAINT library_derivatives_derivative_blob_id_fkey FOREIGN KEY (derivative_blob_id) REFERENCES public.library_blobs(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.library_derivatives
    ADD CONSTRAINT library_derivatives_security_domain_id_fkey FOREIGN KEY (security_domain_id) REFERENCES public.security_domains(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.library_derivatives
    ADD CONSTRAINT library_derivatives_source_file_id_fkey FOREIGN KEY (source_file_id) REFERENCES public.library_files(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.library_files
    ADD CONSTRAINT library_files_blob_id_fkey FOREIGN KEY (blob_id) REFERENCES public.library_blobs(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.library_files
    ADD CONSTRAINT library_files_security_domain_id_fkey FOREIGN KEY (security_domain_id) REFERENCES public.security_domains(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.library_files
    ADD CONSTRAINT library_files_uploader_user_id_fkey FOREIGN KEY (uploader_user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.library_legal_holds
    ADD CONSTRAINT library_legal_holds_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.library_legal_holds
    ADD CONSTRAINT library_legal_holds_security_domain_id_fkey FOREIGN KEY (security_domain_id) REFERENCES public.security_domains(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.library_legal_holds
    ADD CONSTRAINT library_legal_holds_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.library_processing_jobs
    ADD CONSTRAINT library_processing_jobs_security_domain_id_fkey FOREIGN KEY (security_domain_id) REFERENCES public.security_domains(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.library_processing_jobs
    ADD CONSTRAINT library_processing_jobs_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_agent_sessions
    ADD CONSTRAINT owner_agent_sessions_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_agent_sessions
    ADD CONSTRAINT owner_agent_sessions_thread_id_fkey FOREIGN KEY (thread_id) REFERENCES public.owner_workspace_threads(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.owner_agent_sessions
    ADD CONSTRAINT owner_agent_sessions_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.owner_workspaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_bot_mentions
    ADD CONSTRAINT owner_bot_mentions_bot_id_fkey FOREIGN KEY (bot_id) REFERENCES public.owner_bots(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_bot_mentions
    ADD CONSTRAINT owner_bot_mentions_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_bot_mentions
    ADD CONSTRAINT owner_bot_mentions_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_bots
    ADD CONSTRAINT owner_bots_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_memory_items
    ADD CONSTRAINT owner_memory_items_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_storage_usage
    ADD CONSTRAINT owner_storage_usage_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_workspace_threads
    ADD CONSTRAINT owner_workspace_threads_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_workspace_threads
    ADD CONSTRAINT owner_workspace_threads_workspace_id_fkey FOREIGN KEY (workspace_id) REFERENCES public.owner_workspaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.owner_workspaces
    ADD CONSTRAINT owner_workspaces_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.password_reset_tokens
    ADD CONSTRAINT password_reset_tokens_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.project_members
    ADD CONSTRAINT project_members_added_by_user_id_fkey FOREIGN KEY (added_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.project_members
    ADD CONSTRAINT project_members_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.project_members
    ADD CONSTRAINT project_members_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.project_members
    ADD CONSTRAINT project_members_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.push_outbox
    ADD CONSTRAINT push_outbox_target_id_fkey FOREIGN KEY (target_id) REFERENCES public.session_push_targets(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.realtime_tickets
    ADD CONSTRAINT realtime_tickets_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.second_factor_challenges
    ADD CONSTRAINT second_factor_challenges_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.security_domains
    ADD CONSTRAINT security_domains_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.security_domains
    ADD CONSTRAINT security_domains_space_fk FOREIGN KEY (space_id) REFERENCES public.spaces(id) DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE ONLY public.session_push_filters
    ADD CONSTRAINT session_push_filters_session_hash_fkey FOREIGN KEY (session_hash) REFERENCES public.sessions(token_hash) ON DELETE CASCADE;

ALTER TABLE ONLY public.session_push_filters
    ADD CONSTRAINT session_push_filters_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.session_push_targets
    ADD CONSTRAINT session_push_targets_session_hash_fkey FOREIGN KEY (session_hash) REFERENCES public.sessions(token_hash) ON DELETE CASCADE;

ALTER TABLE ONLY public.session_push_targets
    ADD CONSTRAINT session_push_targets_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.sessions
    ADD CONSTRAINT sessions_parent_hash_fkey FOREIGN KEY (parent_hash) REFERENCES public.sessions(token_hash) ON DELETE CASCADE;

ALTER TABLE ONLY public.sessions
    ADD CONSTRAINT sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_artifact_versions
    ADD CONSTRAINT space_artifact_versions_blob_key_fkey FOREIGN KEY (blob_key) REFERENCES public.library_blobs(r2_object_key) ON UPDATE CASCADE ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_artifact_versions
    ADD CONSTRAINT space_artifact_versions_saved_by_user_id_fkey FOREIGN KEY (saved_by_user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_artifact_versions
    ADD CONSTRAINT space_artifact_versions_space_id_artifact_id_fkey FOREIGN KEY (space_id, artifact_id) REFERENCES public.space_artifacts(space_id, id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_artifact_versions
    ADD CONSTRAINT space_artifact_versions_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_artifacts
    ADD CONSTRAINT space_artifacts_created_by_fkey FOREIGN KEY (created_by) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_artifacts
    ADD CONSTRAINT space_artifacts_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_artifacts
    ADD CONSTRAINT space_artifacts_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_boosts
    ADD CONSTRAINT space_boosts_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_boosts
    ADD CONSTRAINT space_boosts_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_channel_categories
    ADD CONSTRAINT space_channel_categories_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_conversation_members
    ADD CONSTRAINT space_conversation_members_category_id_fkey FOREIGN KEY (category_id) REFERENCES public.space_channel_categories(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_conversation_members
    ADD CONSTRAINT space_conversation_members_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES public.space_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_conversation_members
    ADD CONSTRAINT space_conversation_members_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_conversation_overwrites
    ADD CONSTRAINT space_conversation_overwrites_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES public.space_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_conversation_overwrites
    ADD CONSTRAINT space_conversation_overwrites_role_id_fkey FOREIGN KEY (role_id) REFERENCES public.space_roles(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_conversation_overwrites
    ADD CONSTRAINT space_conversation_overwrites_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_conversation_reads
    ADD CONSTRAINT space_conversation_reads_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES public.space_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_conversation_reads
    ADD CONSTRAINT space_conversation_reads_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_conversations
    ADD CONSTRAINT space_conversations_category_id_fkey FOREIGN KEY (category_id) REFERENCES public.space_channel_categories(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_conversations
    ADD CONSTRAINT space_conversations_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_conversations
    ADD CONSTRAINT space_conversations_left_user_id_fkey FOREIGN KEY (left_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_conversations
    ADD CONSTRAINT space_conversations_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_creation_requests
    ADD CONSTRAINT space_creation_requests_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_creation_requests
    ADD CONSTRAINT space_creation_requests_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_event_horizon
    ADD CONSTRAINT space_event_horizon_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_events
    ADD CONSTRAINT space_events_actor_user_id_fkey FOREIGN KEY (actor_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_events
    ADD CONSTRAINT space_events_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_invitations
    ADD CONSTRAINT space_invitations_invited_by_user_id_fkey FOREIGN KEY (invited_by_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_invitations
    ADD CONSTRAINT space_invitations_invited_user_id_fkey FOREIGN KEY (invited_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_invitations
    ADD CONSTRAINT space_invitations_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_item_aliases
    ADD CONSTRAINT space_item_aliases_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_item_aliases
    ADD CONSTRAINT space_item_aliases_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_join_requests
    ADD CONSTRAINT space_join_requests_invited_by_user_id_fkey FOREIGN KEY (invited_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_join_requests
    ADD CONSTRAINT space_join_requests_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_join_requests
    ADD CONSTRAINT space_join_requests_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_library_audit_events
    ADD CONSTRAINT space_library_audit_events_actor_user_id_fkey FOREIGN KEY (actor_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_library_audit_events
    ADD CONSTRAINT space_library_audit_events_security_domain_id_fkey FOREIGN KEY (security_domain_id) REFERENCES public.security_domains(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_library_audit_events
    ADD CONSTRAINT space_library_audit_events_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_library_uploads
    ADD CONSTRAINT space_library_uploads_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES public.space_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_library_uploads
    ADD CONSTRAINT space_library_uploads_file_id_fkey FOREIGN KEY (file_id) REFERENCES public.library_files(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_library_uploads
    ADD CONSTRAINT space_library_uploads_security_domain_id_fkey FOREIGN KEY (security_domain_id) REFERENCES public.security_domains(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_library_uploads
    ADD CONSTRAINT space_library_uploads_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_library_uploads
    ADD CONSTRAINT space_library_uploads_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_member_roles
    ADD CONSTRAINT space_member_roles_role_id_fkey FOREIGN KEY (role_id) REFERENCES public.space_roles(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_member_roles
    ADD CONSTRAINT space_member_roles_space_id_role_id_fkey FOREIGN KEY (space_id, role_id) REFERENCES public.space_roles(space_id, id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_member_roles
    ADD CONSTRAINT space_member_roles_space_id_user_id_fkey FOREIGN KEY (space_id, user_id) REFERENCES public.space_members(space_id, user_id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_members
    ADD CONSTRAINT space_members_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_members
    ADD CONSTRAINT space_members_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_memory_publications
    ADD CONSTRAINT space_memory_publications_published_by_fkey FOREIGN KEY (published_by) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_memory_publications
    ADD CONSTRAINT space_memory_publications_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_message_attachments
    ADD CONSTRAINT space_message_attachments_file_id_fkey FOREIGN KEY (file_id) REFERENCES public.library_files(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_message_attachments
    ADD CONSTRAINT space_message_attachments_message_id_fkey FOREIGN KEY (message_id) REFERENCES public.space_messages(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_message_attachments
    ADD CONSTRAINT space_message_attachments_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_message_attachments
    ADD CONSTRAINT space_message_attachments_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.space_tasks(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_message_attachments
    ADD CONSTRAINT space_message_attachments_upload_id_fkey FOREIGN KEY (upload_id) REFERENCES public.space_library_uploads(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_message_attachments
    ADD CONSTRAINT space_message_attachments_uploader_user_id_fkey FOREIGN KEY (uploader_user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_message_pins
    ADD CONSTRAINT space_message_pins_message_id_fkey FOREIGN KEY (message_id) REFERENCES public.space_messages(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_message_pins
    ADD CONSTRAINT space_message_pins_pinned_by_fkey FOREIGN KEY (pinned_by) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_message_pins
    ADD CONSTRAINT space_message_pins_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_message_reactions
    ADD CONSTRAINT space_message_reactions_message_id_fkey FOREIGN KEY (message_id) REFERENCES public.space_messages(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_message_reactions
    ADD CONSTRAINT space_message_reactions_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_message_reactions
    ADD CONSTRAINT space_message_reactions_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_messages
    ADD CONSTRAINT space_messages_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES public.space_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_messages
    ADD CONSTRAINT space_messages_reply_to_message_id_fkey FOREIGN KEY (reply_to_message_id) REFERENCES public.space_messages(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_messages
    ADD CONSTRAINT space_messages_sender_user_id_fkey FOREIGN KEY (sender_user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_messages
    ADD CONSTRAINT space_messages_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_messages
    ADD CONSTRAINT space_messages_thread_root_id_fkey FOREIGN KEY (thread_root_id) REFERENCES public.space_messages(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_project_columns
    ADD CONSTRAINT space_project_columns_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_project_columns
    ADD CONSTRAINT space_project_columns_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_project_fields
    ADD CONSTRAINT space_project_fields_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_project_fields
    ADD CONSTRAINT space_project_fields_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_project_setups
    ADD CONSTRAINT space_project_setups_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_project_setups
    ADD CONSTRAINT space_project_setups_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_projects
    ADD CONSTRAINT space_projects_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_projects
    ADD CONSTRAINT space_projects_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_provider_credentials
    ADD CONSTRAINT space_provider_credentials_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_provider_credentials
    ADD CONSTRAINT space_provider_credentials_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_roles
    ADD CONSTRAINT space_roles_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_storage_contributions
    ADD CONSTRAINT space_storage_contributions_file_id_fkey FOREIGN KEY (file_id) REFERENCES public.library_files(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_storage_contributions
    ADD CONSTRAINT space_storage_contributions_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_storage_contributions
    ADD CONSTRAINT space_storage_contributions_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.space_storage_usage
    ADD CONSTRAINT space_storage_usage_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_activity
    ADD CONSTRAINT space_task_activity_actor_user_id_fkey FOREIGN KEY (actor_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_task_activity
    ADD CONSTRAINT space_task_activity_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_activity
    ADD CONSTRAINT space_task_activity_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.space_tasks(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_comments
    ADD CONSTRAINT space_task_comments_author_user_id_fkey FOREIGN KEY (author_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_task_comments
    ADD CONSTRAINT space_task_comments_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_comments
    ADD CONSTRAINT space_task_comments_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.space_tasks(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_field_values
    ADD CONSTRAINT space_task_field_values_field_id_fkey FOREIGN KEY (field_id) REFERENCES public.space_project_fields(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_field_values
    ADD CONSTRAINT space_task_field_values_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_field_values
    ADD CONSTRAINT space_task_field_values_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.space_tasks(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_label_links
    ADD CONSTRAINT space_task_label_links_label_id_fkey FOREIGN KEY (label_id) REFERENCES public.space_task_labels(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_label_links
    ADD CONSTRAINT space_task_label_links_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_label_links
    ADD CONSTRAINT space_task_label_links_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.space_tasks(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_labels
    ADD CONSTRAINT space_task_labels_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_links
    ADD CONSTRAINT space_task_links_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_task_links
    ADD CONSTRAINT space_task_links_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_links
    ADD CONSTRAINT space_task_links_task_id_fkey FOREIGN KEY (task_id) REFERENCES public.space_tasks(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_relations
    ADD CONSTRAINT space_task_relations_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_task_relations
    ADD CONSTRAINT space_task_relations_source_task_id_fkey FOREIGN KEY (source_task_id) REFERENCES public.space_tasks(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_relations
    ADD CONSTRAINT space_task_relations_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_relations
    ADD CONSTRAINT space_task_relations_target_task_id_fkey FOREIGN KEY (target_task_id) REFERENCES public.space_tasks(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_templates
    ADD CONSTRAINT space_task_templates_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_task_templates
    ADD CONSTRAINT space_task_templates_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_tasks
    ADD CONSTRAINT space_tasks_assignee_user_id_fkey FOREIGN KEY (assignee_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_tasks
    ADD CONSTRAINT space_tasks_column_id_fkey FOREIGN KEY (column_id) REFERENCES public.space_project_columns(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_tasks
    ADD CONSTRAINT space_tasks_created_by_user_id_fkey FOREIGN KEY (created_by_user_id) REFERENCES public.users(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_tasks
    ADD CONSTRAINT space_tasks_parent_task_id_fkey FOREIGN KEY (parent_task_id) REFERENCES public.space_tasks(id) ON DELETE SET NULL;

ALTER TABLE ONLY public.space_tasks
    ADD CONSTRAINT space_tasks_project_id_fkey FOREIGN KEY (project_id) REFERENCES public.space_projects(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_tasks
    ADD CONSTRAINT space_tasks_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_thread_reads
    ADD CONSTRAINT space_thread_reads_thread_root_id_fkey FOREIGN KEY (thread_root_id) REFERENCES public.space_messages(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_thread_reads
    ADD CONSTRAINT space_thread_reads_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_upload_reservations
    ADD CONSTRAINT space_upload_reservations_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_upload_reservations
    ADD CONSTRAINT space_upload_reservations_upload_id_fkey FOREIGN KEY (upload_id) REFERENCES public.space_library_uploads(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.space_upload_reservations
    ADD CONSTRAINT space_upload_reservations_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE RESTRICT;

ALTER TABLE ONLY public.spaces
    ADD CONSTRAINT spaces_owner_user_id_fkey FOREIGN KEY (owner_user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.spaces
    ADD CONSTRAINT spaces_security_domain_fk FOREIGN KEY (security_domain_id) REFERENCES public.security_domains(id) DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE ONLY public.licenses
    ADD CONSTRAINT subscriptions_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.user_blocks
    ADD CONSTRAINT user_blocks_blocked_id_fkey FOREIGN KEY (blocked_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.user_blocks
    ADD CONSTRAINT user_blocks_blocker_id_fkey FOREIGN KEY (blocker_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.user_status
    ADD CONSTRAINT user_status_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.user_work_sync
    ADD CONSTRAINT user_work_sync_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public.users
    ADD CONSTRAINT users_license_id_fkey FOREIGN KEY (license_id) REFERENCES public.licenses(id) ON DELETE RESTRICT DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE ONLY public.web_handoff_codes
    ADD CONSTRAINT web_handoff_codes_user_id_fkey FOREIGN KEY (user_id) REFERENCES public.users(id) ON DELETE CASCADE;

ALTER TABLE public.abuse_blocks ENABLE ROW LEVEL SECURITY;

CREATE POLICY abuse_blocks_service_policy ON public.abuse_blocks USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.account_backup_codes ENABLE ROW LEVEL SECURITY;

CREATE POLICY account_backup_codes_service ON public.account_backup_codes USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.account_call_sessions ENABLE ROW LEVEL SECURITY;

CREATE POLICY account_call_sessions_access ON public.account_call_sessions USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.account_controls ENABLE ROW LEVEL SECURITY;

CREATE POLICY account_controls_access ON public.account_controls USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.account_deletion_requests ENABLE ROW LEVEL SECURITY;

CREATE POLICY account_deletion_requests_service ON public.account_deletion_requests USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.account_devices ENABLE ROW LEVEL SECURITY;

CREATE POLICY account_devices_owner ON public.account_devices USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

ALTER TABLE public.account_notices ENABLE ROW LEVEL SECURITY;

CREATE POLICY account_notices_policy ON public.account_notices USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

ALTER TABLE public.account_second_factors ENABLE ROW LEVEL SECURITY;

CREATE POLICY account_second_factors_service ON public.account_second_factors USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.account_setup_keys ENABLE ROW LEVEL SECURITY;

CREATE POLICY account_setup_keys_service ON public.account_setup_keys USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.account_sign_in_keys ENABLE ROW LEVEL SECURITY;

CREATE POLICY account_sign_in_keys_service ON public.account_sign_in_keys USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.cloud_connections ENABLE ROW LEVEL SECURITY;

CREATE POLICY cloud_connections_owner ON public.cloud_connections USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

ALTER TABLE public.collab_documents ENABLE ROW LEVEL SECURITY;

CREATE POLICY collab_documents_service ON public.collab_documents USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.collab_history ENABLE ROW LEVEL SECURITY;

CREATE POLICY collab_history_service ON public.collab_history USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.collab_rooms ENABLE ROW LEVEL SECURITY;

CREATE POLICY collab_rooms_service ON public.collab_rooms USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.device_presence ENABLE ROW LEVEL SECURITY;

CREATE POLICY device_presence_owner ON public.device_presence FOR SELECT USING ((user_id = public.misty_rls_user_id()));

CREATE POLICY device_presence_service ON public.device_presence USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.device_sign_in_requests ENABLE ROW LEVEL SECURITY;

CREATE POLICY device_sign_in_requests_service ON public.device_sign_in_requests USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.email_outbox ENABLE ROW LEVEL SECURITY;

CREATE POLICY email_outbox_service ON public.email_outbox USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE POLICY google_reauthentication_service ON public.google_reauthentication_tokens USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.google_reauthentication_tokens ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.google_sign_in_flows ENABLE ROW LEVEL SECURITY;

CREATE POLICY google_sign_in_flows_service ON public.google_sign_in_flows USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.invite_codes ENABLE ROW LEVEL SECURITY;

CREATE POLICY invite_codes_service ON public.invite_codes USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE POLICY legal_holds_service_policy ON public.library_legal_holds USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.library_blobs ENABLE ROW LEVEL SECURITY;

CREATE POLICY library_blobs_policy ON public.library_blobs USING ((public.misty_rls_is_service() OR public.misty_can_access_security_domain(security_domain_id))) WITH CHECK ((public.misty_rls_is_service() OR public.misty_can_access_security_domain(security_domain_id)));

ALTER TABLE public.library_derivatives ENABLE ROW LEVEL SECURITY;

CREATE POLICY library_derivatives_policy ON public.library_derivatives USING ((public.misty_rls_is_service() OR public.misty_can_access_security_domain(security_domain_id))) WITH CHECK ((public.misty_rls_is_service() OR public.misty_can_access_security_domain(security_domain_id)));

ALTER TABLE public.library_files ENABLE ROW LEVEL SECURITY;

CREATE POLICY library_files_policy ON public.library_files USING ((public.misty_rls_is_service() OR public.misty_can_access_security_domain(security_domain_id))) WITH CHECK ((public.misty_rls_is_service() OR public.misty_can_access_security_domain(security_domain_id)));

ALTER TABLE public.library_legal_holds ENABLE ROW LEVEL SECURITY;

ALTER TABLE public.library_processing_jobs ENABLE ROW LEVEL SECURITY;

CREATE POLICY library_processing_jobs_service_policy ON public.library_processing_jobs USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.licenses ENABLE ROW LEVEL SECURITY;

CREATE POLICY licenses_delete_policy ON public.licenses FOR DELETE USING (public.misty_rls_is_service());

CREATE POLICY licenses_insert_policy ON public.licenses FOR INSERT WITH CHECK ((public.misty_rls_is_service() OR ((public.misty_rls_mode() = 'registration'::text) AND (user_id = public.misty_rls_user_id()) AND (id = public.misty_rls_license_id()))));

CREATE POLICY licenses_select_policy ON public.licenses FOR SELECT USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

CREATE POLICY licenses_update_policy ON public.licenses FOR UPDATE USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

ALTER TABLE public.login_failures ENABLE ROW LEVEL SECURITY;

CREATE POLICY login_failures_policy ON public.login_failures USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.owner_agent_sessions ENABLE ROW LEVEL SECURITY;

CREATE POLICY owner_agent_sessions_service ON public.owner_agent_sessions USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.owner_bot_mentions ENABLE ROW LEVEL SECURITY;

CREATE POLICY owner_bot_mentions_service ON public.owner_bot_mentions USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.owner_bots ENABLE ROW LEVEL SECURITY;

CREATE POLICY owner_bots_service ON public.owner_bots USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.owner_memory_items ENABLE ROW LEVEL SECURITY;

CREATE POLICY owner_memory_items_service ON public.owner_memory_items USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.owner_storage_usage ENABLE ROW LEVEL SECURITY;

CREATE POLICY owner_storage_usage_policy ON public.owner_storage_usage USING ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())));

ALTER TABLE public.owner_workspace_threads ENABLE ROW LEVEL SECURITY;

CREATE POLICY owner_workspace_threads_service ON public.owner_workspace_threads USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.owner_workspaces ENABLE ROW LEVEL SECURITY;

CREATE POLICY owner_workspaces_service ON public.owner_workspaces USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.password_reset_tokens ENABLE ROW LEVEL SECURITY;

CREATE POLICY password_reset_tokens_all_policy ON public.password_reset_tokens USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.pending_accounts ENABLE ROW LEVEL SECURITY;

CREATE POLICY pending_accounts_service ON public.pending_accounts USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.project_members ENABLE ROW LEVEL SECURITY;

CREATE POLICY project_members_read ON public.project_members USING ((public.misty_rls_is_service() OR public.misty_is_project_member(project_id) OR (user_id = public.misty_rls_user_id()))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.push_outbox ENABLE ROW LEVEL SECURITY;

CREATE POLICY push_outbox_service ON public.push_outbox USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.realtime_tickets ENABLE ROW LEVEL SECURITY;

CREATE POLICY realtime_tickets_user_policy ON public.realtime_tickets USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

ALTER TABLE public.second_factor_challenges ENABLE ROW LEVEL SECURITY;

CREATE POLICY second_factor_challenges_service ON public.second_factor_challenges USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.security_domains ENABLE ROW LEVEL SECURITY;

CREATE POLICY security_domains_policy ON public.security_domains USING ((public.misty_rls_is_service() OR public.misty_can_access_security_domain(id))) WITH CHECK ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id())));

ALTER TABLE public.server_alerts ENABLE ROW LEVEL SECURITY;

CREATE POLICY server_alerts_service ON public.server_alerts USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.server_installation_state ENABLE ROW LEVEL SECURITY;

CREATE POLICY server_installation_state_service ON public.server_installation_state USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.session_push_filters ENABLE ROW LEVEL SECURITY;

CREATE POLICY session_push_filters_service ON public.session_push_filters USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.session_push_targets ENABLE ROW LEVEL SECURITY;

CREATE POLICY session_push_targets_service ON public.session_push_targets USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.sessions ENABLE ROW LEVEL SECURITY;

CREATE POLICY sessions_delete_policy ON public.sessions FOR DELETE USING ((public.misty_rls_is_service() OR ((public.misty_rls_mode() = 'session'::text) AND (token_hash = public.misty_rls_session_token_hash()))));

CREATE POLICY sessions_insert_policy ON public.sessions FOR INSERT WITH CHECK ((public.misty_rls_is_service() OR ((public.misty_rls_mode() = 'session'::text) AND (token_hash = public.misty_rls_session_token_hash()) AND (user_id = public.misty_rls_user_id()))));

CREATE POLICY sessions_select_policy ON public.sessions FOR SELECT USING ((public.misty_rls_is_service() OR ((public.misty_rls_mode() = 'session'::text) AND (token_hash = public.misty_rls_session_token_hash()))));

CREATE POLICY sessions_update_policy ON public.sessions FOR UPDATE USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_artifact_versions ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_artifact_versions_members ON public.space_artifact_versions USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));

ALTER TABLE public.space_artifacts ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_artifacts_members ON public.space_artifacts USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));

ALTER TABLE public.space_boosts ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_boosts_service ON public.space_boosts USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_channel_categories ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_channel_categories_members ON public.space_channel_categories USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_conversation_members ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_conversation_members_creator_write ON public.space_conversation_members USING ((public.misty_rls_is_service() OR (EXISTS ( SELECT 1
   FROM public.space_conversations c
  WHERE ((c.id = space_conversation_members.conversation_id) AND (c.created_by_user_id = public.misty_rls_user_id())))))) WITH CHECK ((public.misty_rls_is_service() OR (EXISTS ( SELECT 1
   FROM public.space_conversations c
  WHERE ((c.id = space_conversation_members.conversation_id) AND (c.created_by_user_id = public.misty_rls_user_id()))))));

CREATE POLICY space_conversation_members_read ON public.space_conversation_members FOR SELECT USING ((public.misty_rls_is_service() OR public.misty_is_space_conversation_member(conversation_id)));

ALTER TABLE public.space_conversation_overwrites ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_conversation_overwrites_service ON public.space_conversation_overwrites USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_conversation_reads ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_conversation_reads_policy ON public.space_conversation_reads USING ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_is_space_conversation_member(conversation_id)))) WITH CHECK ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_is_space_conversation_member(conversation_id))));

ALTER TABLE public.space_conversations ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_conversations_create ON public.space_conversations FOR INSERT WITH CHECK ((public.misty_rls_is_service() OR ((created_by_user_id = public.misty_rls_user_id()) AND public.misty_is_space_member(space_id))));

CREATE POLICY space_conversations_creator_delete ON public.space_conversations FOR DELETE USING ((public.misty_rls_is_service() OR (created_by_user_id = public.misty_rls_user_id())));

CREATE POLICY space_conversations_creator_write ON public.space_conversations FOR UPDATE USING ((public.misty_rls_is_service() OR (created_by_user_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (created_by_user_id = public.misty_rls_user_id())));

CREATE POLICY space_conversations_read ON public.space_conversations FOR SELECT USING ((public.misty_rls_is_service() OR public.misty_is_space_conversation_member(id)));

ALTER TABLE public.space_creation_requests ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_creation_requests_owner ON public.space_creation_requests USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

ALTER TABLE public.space_event_horizon ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_event_horizon_service ON public.space_event_horizon USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_events ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_events_read ON public.space_events FOR SELECT USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));

CREATE POLICY space_events_write ON public.space_events USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));

ALTER TABLE public.space_invitations ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_invites_owner_write ON public.space_invitations USING ((public.misty_rls_is_service() OR (invited_user_id = public.misty_rls_user_id()) OR public.misty_is_space_owner(space_id))) WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_owner(space_id)));

CREATE POLICY space_invites_read ON public.space_invitations FOR SELECT USING ((public.misty_rls_is_service() OR (invited_user_id = public.misty_rls_user_id()) OR public.misty_is_space_owner(space_id)));

ALTER TABLE public.space_item_aliases ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_item_aliases_policy ON public.space_item_aliases USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));

ALTER TABLE public.space_join_requests ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_join_requests_service ON public.space_join_requests USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_library_audit_events ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_library_audit_insert ON public.space_library_audit_events FOR INSERT WITH CHECK ((public.misty_rls_is_service() OR ((space_id IS NOT NULL) AND public.misty_is_space_member(space_id))));

CREATE POLICY space_library_audit_policy ON public.space_library_audit_events FOR SELECT USING ((public.misty_rls_is_service() OR ((space_id IS NOT NULL) AND public.misty_is_space_owner(space_id))));

ALTER TABLE public.space_library_uploads ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_library_uploads_policy ON public.space_library_uploads USING ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_is_space_member(space_id)))) WITH CHECK ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_is_space_member(space_id))));

ALTER TABLE public.space_member_roles ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_member_roles_service ON public.space_member_roles USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_members ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_members_owner_write ON public.space_members USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE POLICY space_members_read ON public.space_members FOR SELECT USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

ALTER TABLE public.space_memory_publications ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_memory_publications_member ON public.space_memory_publications USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));

ALTER TABLE public.space_message_attachments ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_message_attachments_policy ON public.space_message_attachments USING ((public.misty_rls_is_service() OR (public.misty_is_space_member(space_id) AND ((message_id IS NULL) OR public.misty_can_read_space_message(message_id))))) WITH CHECK ((public.misty_rls_is_service() OR (public.misty_is_space_member(space_id) AND ((message_id IS NULL) OR public.misty_can_read_space_message(message_id)))));

ALTER TABLE public.space_message_pins ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_message_pins_policy ON public.space_message_pins USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_message_reactions ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_message_reactions_member_policy ON public.space_message_reactions USING ((public.misty_rls_is_service() OR (public.misty_is_space_member(space_id) AND public.misty_can_read_space_message(message_id)))) WITH CHECK ((public.misty_rls_is_service() OR (public.misty_is_space_member(space_id) AND public.misty_can_read_space_message(message_id))));

ALTER TABLE public.space_messages ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_messages_conversation_policy ON public.space_messages USING ((public.misty_rls_is_service() OR ((conversation_id IS NULL) AND public.misty_is_space_member(space_id)) OR ((conversation_id IS NOT NULL) AND public.misty_is_space_conversation_member(conversation_id)))) WITH CHECK ((public.misty_rls_is_service() OR ((conversation_id IS NULL) AND public.misty_is_space_member(space_id)) OR ((conversation_id IS NOT NULL) AND public.misty_is_space_conversation_member(conversation_id))));

ALTER TABLE public.space_project_columns ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_project_columns_members ON public.space_project_columns USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_project_fields ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_project_fields_members ON public.space_project_fields USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_project_setups ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_project_setups_members ON public.space_project_setups USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_projects ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_projects_members ON public.space_projects USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_provider_credentials ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_provider_credentials_owner ON public.space_provider_credentials USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()) OR (EXISTS ( SELECT 1
   FROM public.spaces s
  WHERE ((s.id = space_provider_credentials.space_id) AND (s.owner_user_id = public.misty_rls_user_id())))))) WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()) OR (EXISTS ( SELECT 1
   FROM public.spaces s
  WHERE ((s.id = space_provider_credentials.space_id) AND (s.owner_user_id = public.misty_rls_user_id()))))));

ALTER TABLE public.space_roles ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_roles_service ON public.space_roles USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_storage_contributions ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_storage_contributions_policy ON public.space_storage_contributions USING ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_is_space_member(space_id)) OR public.misty_is_space_owner(space_id))) WITH CHECK ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_is_space_member(space_id))));

ALTER TABLE public.space_storage_usage ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_storage_usage_policy ON public.space_storage_usage USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id)));

ALTER TABLE public.space_task_activity ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_task_activity_members ON public.space_task_activity USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_task_comments ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_task_comments_members ON public.space_task_comments USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_task_field_values ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_task_field_values_members ON public.space_task_field_values USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_task_label_links ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_task_label_links_members ON public.space_task_label_links USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_task_labels ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_task_labels_members ON public.space_task_labels USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_task_links ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_task_links_members ON public.space_task_links USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_task_relations ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_task_relations_members ON public.space_task_relations USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_task_templates ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_task_templates_members ON public.space_task_templates USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_tasks ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_tasks_members ON public.space_tasks USING ((public.misty_rls_is_service() OR public.misty_is_space_member(space_id))) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.space_thread_reads ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_thread_reads_policy ON public.space_thread_reads USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

ALTER TABLE public.space_upload_reservations ENABLE ROW LEVEL SECURITY;

CREATE POLICY space_upload_reservations_policy ON public.space_upload_reservations USING ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_is_space_member(space_id)))) WITH CHECK ((public.misty_rls_is_service() OR ((user_id = public.misty_rls_user_id()) AND public.misty_is_space_member(space_id))));

ALTER TABLE public.spaces ENABLE ROW LEVEL SECURITY;

CREATE POLICY spaces_owner_write ON public.spaces USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

CREATE POLICY spaces_read ON public.spaces FOR SELECT USING ((public.misty_rls_is_service() OR (owner_user_id = public.misty_rls_user_id()) OR (EXISTS ( SELECT 1
   FROM public.space_members member
  WHERE ((member.space_id = spaces.id) AND (member.user_id = public.misty_rls_user_id()))))));

ALTER TABLE public.user_blocks ENABLE ROW LEVEL SECURITY;

CREATE POLICY user_blocks_policy ON public.user_blocks USING ((public.misty_rls_is_service() OR (blocker_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (blocker_id = public.misty_rls_user_id())));

ALTER TABLE public.user_status ENABLE ROW LEVEL SECURITY;

CREATE POLICY user_status_policy ON public.user_status USING ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (user_id = public.misty_rls_user_id())));

ALTER TABLE public.user_work_sync ENABLE ROW LEVEL SECURITY;

CREATE POLICY user_work_sync_service ON public.user_work_sync USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

ALTER TABLE public.users ENABLE ROW LEVEL SECURITY;

CREATE POLICY users_delete_policy ON public.users FOR DELETE USING (public.misty_rls_is_service());

CREATE POLICY users_insert_policy ON public.users FOR INSERT WITH CHECK (((public.misty_rls_mode() = 'registration'::text) AND (id = public.misty_rls_user_id()) AND (license_id = public.misty_rls_license_id()) AND (lower(email) = public.misty_rls_email())));

CREATE POLICY users_select_policy ON public.users FOR SELECT USING ((public.misty_rls_is_service() OR (id = public.misty_rls_user_id()) OR ((public.misty_rls_mode() = 'anonymous'::text) AND (lower(email) = public.misty_rls_email()))));

CREATE POLICY users_update_policy ON public.users FOR UPDATE USING ((public.misty_rls_is_service() OR (id = public.misty_rls_user_id()))) WITH CHECK ((public.misty_rls_is_service() OR (id = public.misty_rls_user_id())));

ALTER TABLE public.web_handoff_codes ENABLE ROW LEVEL SECURITY;

CREATE POLICY web_handoff_codes_service ON public.web_handoff_codes USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

INSERT INTO public.server_installation_state (singleton, server_id)
VALUES (true, 'srv_' || replace(gen_random_uuid()::text, '-', ''));
