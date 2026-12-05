-- +goose Up
-- Every Space has one built-in category, Channels, which holds every channel not in a custom
-- category. It sorts and moves as any category does, but is never renamed or deleted.
SELECT set_config('app.rls_mode', 'service', true);

ALTER TABLE space_channel_categories ADD COLUMN is_default boolean NOT NULL DEFAULT false;
CREATE UNIQUE INDEX space_channel_categories_default ON space_channel_categories(space_id) WHERE is_default;

UPDATE space_channel_categories SET position = position + 1;

INSERT INTO space_channel_categories(id, space_id, name, position, is_default)
SELECT 'space_category_' || gen_random_uuid()::text, s.id, 'Channels', 0, true FROM spaces s;

UPDATE space_conversations c SET category_id = k.id
FROM space_channel_categories k
WHERE c.category_id IS NULL AND c.kind = 'standard' AND k.space_id = c.space_id AND k.is_default;

-- +goose Down
SELECT set_config('app.rls_mode', 'service', true);
UPDATE space_conversations c SET category_id = NULL
FROM space_channel_categories k WHERE c.category_id = k.id AND k.is_default;
DELETE FROM space_channel_categories WHERE is_default;
DROP INDEX IF EXISTS space_channel_categories_default;
ALTER TABLE space_channel_categories DROP COLUMN IF EXISTS is_default;
