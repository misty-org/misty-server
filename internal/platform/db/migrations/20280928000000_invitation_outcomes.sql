-- +goose Up
-- Consuming a token can create a pending request. Deletion of the request is
-- ambiguous: only a recorded decision can distinguish refusal from later removal.
ALTER TABLE space_invitations ADD COLUMN join_outcome text CHECK (join_outcome IN ('pending','joined','denied'));
UPDATE space_invitations i SET join_outcome='pending'
FROM space_join_requests j WHERE i.space_id=j.space_id AND i.invited_user_id=j.user_id
 AND i.consumed_at=j.created_at AND i.revoked_at IS NULL;

-- +goose Down
ALTER TABLE space_invitations DROP COLUMN join_outcome;
