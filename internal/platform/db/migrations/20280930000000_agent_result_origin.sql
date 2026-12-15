-- +goose Up
-- A binding can be replaced while the original response remains in history.
-- NULL means this row predates provenance recording. Do not guess an old
-- grant from the latest configuration or rewrite historical messages.
ALTER TABLE space_agent_messages ADD COLUMN space_result_only boolean;

-- Record the grant on the first checkpoint, even for an older writer during
-- rollout. Replacing a grant invalidates the lease that could update the row.
-- +goose StatementBegin
CREATE FUNCTION misty_agent_result_origin() RETURNS trigger
LANGUAGE plpgsql SET search_path TO pg_catalog, public, pg_temp AS $$
BEGIN
  NEW.space_result_only := EXISTS (
    SELECT FROM space_agent_environments e
    WHERE e.thread_id=NEW.thread_id AND e.artifact_id IS NOT NULL
  );
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER space_agent_result_origin BEFORE INSERT ON space_agent_messages
  FOR EACH ROW WHEN (NEW.kind='agent') EXECUTE FUNCTION misty_agent_result_origin();

-- +goose Down
DROP TRIGGER space_agent_result_origin ON space_agent_messages;
DROP FUNCTION misty_agent_result_origin();
ALTER TABLE space_agent_messages DROP COLUMN space_result_only;
