-- +goose Up
-- Keep personal_library_active_grant. A timed share occupies the same unique
-- slot until revoked or retired under the existing social actor lock.
ALTER TABLE personal_library_grants ADD COLUMN expires_at timestamptz;

-- An older server may still check only revoked_at during a rolling upgrade.
-- The existing forced service-only RLS policy still applies. Maintenance may
-- expose stale rows solely for cleanup within one transaction and recipient.
CREATE POLICY personal_library_grant_expiry ON personal_library_grants
 AS RESTRICTIVE FOR SELECT
 USING (expires_at IS NULL OR expires_at > clock_timestamp()
        OR (misty_rls_is_service() AND recipient_id = NULLIF(current_setting('misty.retiring_library_recipient', true), '')));

-- +goose Down
-- Never turn a temporary share into indefinite access on downgrade.
SELECT set_config('app.rls_mode', 'service', true);
DROP POLICY personal_library_grant_expiry ON personal_library_grants;
UPDATE personal_library_grants SET revoked_at=clock_timestamp()
 WHERE expires_at IS NOT NULL AND revoked_at IS NULL;
ALTER TABLE personal_library_grants DROP COLUMN expires_at;
