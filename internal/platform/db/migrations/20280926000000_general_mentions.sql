-- +goose Up
-- Everyone chat is stored with NULL conversation_id. Its internal one-shot
-- run must cascade with the Space, without materializing a new channel.
SELECT set_config('app.rls_mode','service',true);
ALTER TABLE space_agent_threads DROP COLUMN space_channel_ref;
ALTER TABLE space_agent_threads
 ADD COLUMN general_space_ref text GENERATED ALWAYS AS (
   CASE WHEN channel_id='general_'||space_id THEN space_id END) STORED,
 ADD COLUMN space_channel_ref text GENERATED ALWAYS AS (
   CASE WHEN personal_agent_id IS NULL AND channel_id<>'general_'||space_id THEN channel_id END) STORED,
 ADD CONSTRAINT general_mention_coordinates CHECK (
   channel_id<>'general_'||space_id OR (personal_agent_id IS NULL AND NOT main AND NOT imported AND starts_with(id,'agent_mention_')));
ALTER TABLE space_agent_threads
 ADD FOREIGN KEY (general_space_ref) REFERENCES spaces(id) ON DELETE CASCADE,
 ADD FOREIGN KEY (space_channel_ref) REFERENCES space_conversations(id) ON DELETE CASCADE;
CREATE INDEX space_agent_threads_shared_channel ON space_agent_threads(space_channel_ref) WHERE space_channel_ref IS NOT NULL;
CREATE INDEX space_agent_threads_general ON space_agent_threads(general_space_ref) WHERE general_space_ref IS NOT NULL;

-- +goose Down
SELECT 1;
