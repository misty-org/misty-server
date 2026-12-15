-- +goose Up
SELECT set_config('app.rls_mode', 'service', true);

-- Empty scope means an import, a move or an old in-flight lease. None may
-- authorize a new request without an execution scope.
ALTER TABLE space_agent_leases ADD COLUMN session_scope text NOT NULL DEFAULT '';
ALTER TABLE space_agent_threads ADD COLUMN session_scope text;
CREATE TABLE space_agent_requests (
    id text PRIMARY KEY,
    thread_id text NOT NULL REFERENCES space_agent_threads(id) ON DELETE CASCADE,
    message_id text NOT NULL REFERENCES space_agent_messages(id) ON DELETE CASCADE,
    turn_id text NOT NULL REFERENCES space_agent_messages(id) ON DELETE CASCADE,
    connection_id text NOT NULL,
    actor_id text NOT NULL,
    invocation_id text NOT NULL,
    request_id text NOT NULL,
    request_kind text NOT NULL CHECK (request_kind IN ('approval_request','input_request','proposed_plan')),
    action_hash text NOT NULL,
    client_nonce text NOT NULL DEFAULT '',
    session_scope text NOT NULL,
    state text NOT NULL CHECK (state IN ('pending','answered','delivered','expired','revoked','unknown_outcome')),
    decision bytea,
    created_at timestamptz NOT NULL DEFAULT now(),
    answered_at timestamptz,
    delivered_at timestamptz,
    next_attempt timestamptz,
    UNIQUE(thread_id,invocation_id,request_id),
    UNIQUE(turn_id,request_id),
    CHECK ((state IN ('answered','delivered','unknown_outcome')) = (decision IS NOT NULL))
);
CREATE INDEX space_agent_requests_outbox ON space_agent_requests(next_attempt) WHERE state='answered';
ALTER TABLE space_agent_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE space_agent_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY space_agent_requests_service ON space_agent_requests USING (misty_rls_is_service()) WITH CHECK (misty_rls_is_service());

-- Lease retirement covers disconnects, dead instances, cancellation and membership changes.
-- A new lease may never inherit or replay an old answer.
-- +goose StatementBegin
CREATE FUNCTION misty_retire_agent_requests() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 UPDATE space_agent_requests
 SET state=CASE WHEN state='answered' THEN 'unknown_outcome' ELSE 'expired' END, next_attempt=NULL
 WHERE thread_id=OLD.thread_id AND connection_id=OLD.connection_id AND state IN ('pending','answered');
 RETURN OLD;
END
$$;
-- +goose StatementEnd
CREATE TRIGGER retire_agent_requests AFTER DELETE ON space_agent_leases FOR EACH ROW EXECUTE FUNCTION misty_retire_agent_requests();

-- +goose StatementBegin
DO $$
BEGIN
 IF EXISTS(SELECT FROM pg_roles WHERE rolname='misty_app') THEN
  GRANT SELECT,INSERT,UPDATE,DELETE ON space_agent_requests TO misty_app;
 END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER retire_agent_requests ON space_agent_leases;
DROP FUNCTION misty_retire_agent_requests();
DROP TABLE space_agent_requests;
ALTER TABLE space_agent_threads DROP COLUMN session_scope;
ALTER TABLE space_agent_leases DROP COLUMN session_scope;
