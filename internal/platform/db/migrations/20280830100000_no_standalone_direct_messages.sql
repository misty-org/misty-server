-- +goose Up
-- Misty has only Spaces (plans/agents-t3-code-herdr.md, step 3): direct messages outside a Space, friends, friend
-- privacy and the keys their calls used go. Two people talk on their own in a direct chat inside a Space they share.
SELECT set_config('app.rls_mode', 'service', true);

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'spaces' AND column_name = 'kind') THEN
        EXECUTE 'DELETE FROM spaces WHERE kind = ''direct''';
    END IF;
END $$;
-- +goose StatementEnd

DROP TABLE IF EXISTS call_keys, user_privacy, friend_request_sends, friendships;
ALTER TABLE account_controls DROP COLUMN IF EXISTS friend_requests_per_day;
DROP INDEX IF EXISTS spaces_direct_key_idx;
ALTER TABLE spaces DROP CONSTRAINT IF EXISTS spaces_kind_check;
ALTER TABLE spaces DROP COLUMN IF EXISTS direct_key, DROP COLUMN IF EXISTS kind;

-- +goose Down
SELECT 1;
