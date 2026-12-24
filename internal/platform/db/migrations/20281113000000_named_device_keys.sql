-- +goose Up

-- Signing in used to keep a session's own key as the device's user-present key. Apps always send both
-- named keys together, so a device with no background key holds such a key, and it could never store its
-- real ones. Emptied, the confirmed device sends its own keys the next time it starts.
UPDATE public.account_devices
SET user_present_jkt = '', user_present_jwk = '{}'::jsonb
WHERE background_jkt = '' AND user_present_jkt <> '';

-- +goose Down

-- The keys that were taken out belonged to sessions, so there is nothing to put back.
SELECT 1;
