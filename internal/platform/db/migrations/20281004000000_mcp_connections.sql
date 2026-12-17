-- +goose Up
-- The browser holds the finish secret. Only the signed-in desktop can decide.
CREATE TABLE oauth_connections (
    id TEXT PRIMARY KEY,
    client_id TEXT NOT NULL REFERENCES oauth_clients(client_id) ON DELETE CASCADE,
    redirect_uri TEXT NOT NULL,
    scope TEXT NOT NULL,
    resource TEXT NOT NULL DEFAULT '',
    requested_space TEXT NOT NULL DEFAULT '',
    browser_state TEXT NOT NULL DEFAULT '',
    challenge TEXT NOT NULL DEFAULT '',
    review_hash TEXT UNIQUE,
    finish_hash TEXT UNIQUE,
    status TEXT NOT NULL CHECK (status IN ('pending','approved','denied','active')),
    user_id TEXT,
    space_id TEXT,
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (space_id, user_id) REFERENCES space_members(space_id,user_id) ON DELETE CASCADE,
    CHECK (status NOT IN ('approved','active') OR (space_id IS NOT NULL AND user_id IS NOT NULL))
);
CREATE INDEX oauth_connections_owner ON oauth_connections(user_id, created_at DESC);
CREATE INDEX oauth_connections_expiry ON oauth_connections(expires_at);
ALTER TABLE oauth_auth_codes ADD COLUMN connection_id TEXT REFERENCES oauth_connections(id) ON DELETE CASCADE;
ALTER TABLE oauth_refresh_tokens ADD COLUMN connection_id TEXT REFERENCES oauth_connections(id) ON DELETE CASCADE;
CREATE INDEX oauth_auth_codes_connection ON oauth_auth_codes(connection_id);
CREATE INDEX oauth_refresh_tokens_connection ON oauth_refresh_tokens(connection_id);

-- +goose Down
-- A rollback must not turn revocable grants into untracked legacy credentials.
DELETE FROM oauth_connections;
ALTER TABLE oauth_refresh_tokens DROP COLUMN connection_id;
ALTER TABLE oauth_auth_codes DROP COLUMN connection_id;
DROP TABLE oauth_connections;
