-- +goose Up
-- Browser links are a separate credential class. Only the text projection
-- may consume them. Existing programmatic guest links retain their API.
ALTER TABLE space_guest_links ADD COLUMN browser_view BOOLEAN NOT NULL DEFAULT false;
CREATE TABLE guest_browser_sessions (
    session_hash TEXT PRIMARY KEY,
    link_id TEXT NOT NULL REFERENCES space_guest_links(id) ON DELETE CASCADE,
    guest_name TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX guest_browser_session_expiry ON guest_browser_sessions(expires_at);
CREATE INDEX guest_browser_session_link ON guest_browser_sessions(link_id);

-- +goose Down
DROP TABLE guest_browser_sessions;
-- Browser credentials may never become legacy full-message credentials.
DELETE FROM space_guest_links WHERE browser_view;
ALTER TABLE space_guest_links DROP COLUMN browser_view;
