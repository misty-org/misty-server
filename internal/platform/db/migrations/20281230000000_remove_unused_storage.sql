-- +goose Up

-- Old versions knew permissions that no longer exist.
UPDATE public.space_roles SET permissions = ARRAY(
    SELECT p FROM unnest(permissions) p WHERE p <> ALL (ARRAY['library.view','library.upload','library.add','library.edit',
        'library.download','library.import','apps.manage','drive.write','drive.purge']))
WHERE permissions && ARRAY['library.view','library.upload','library.add','library.edit','library.download','library.import',
    'apps.manage','drive.write','drive.purge'];

-- Rules saved before their history was kept get their first entry here, not on their next change.
INSERT INTO public.space_permission_document_history(id, space_id, page, revision, rules, plain_policy, summary, updated_by, created_at)
SELECT 'pdhist_' || gen_random_uuid(), space_id, page, revision, rules, NULL, 'Previous saved revision', updated_by, updated_at
FROM public.space_permission_documents WHERE revision > 0
ON CONFLICT (space_id, page, revision) DO NOTHING;

-- Space levels and boosts were never on anywhere.
DROP TABLE public.space_boosts;

-- Kept up to date by triggers, read by nobody.
DROP TRIGGER space_usage_owner_pool_sync ON public.space_storage_usage;
DROP TRIGGER spaces_owner_pool_sync ON public.spaces;
DROP FUNCTION public.sync_owner_storage_from_space_usage();
DROP FUNCTION public.sync_owner_storage_after_transfer();
DROP FUNCTION public.refresh_owner_storage_usage(text);
DROP TABLE public.owner_storage_usage;

-- Written on every upload, read by nobody. What happened in a Space is in space_events.
DROP TABLE public.space_library_audit_events;

-- A security domain only repeated its Space.
ALTER TABLE public.library_blobs ADD COLUMN space_id text;
UPDATE public.library_blobs b SET space_id = d.space_id FROM public.security_domains d WHERE d.id = b.security_domain_id;
ALTER TABLE public.library_blobs ALTER COLUMN space_id SET NOT NULL,
    ADD CONSTRAINT library_blobs_space_id_fkey FOREIGN KEY (space_id) REFERENCES public.spaces(id) DEFERRABLE INITIALLY DEFERRED;
DROP POLICY library_blobs_policy ON public.library_blobs;
DROP POLICY library_files_policy ON public.library_files;
ALTER TABLE public.library_blobs DROP COLUMN security_domain_id;
ALTER TABLE public.library_files DROP COLUMN security_domain_id;
ALTER TABLE public.space_library_uploads DROP COLUMN security_domain_id;
ALTER TABLE public.spaces DROP COLUMN security_domain_id;
DROP TABLE public.security_domains;
DROP FUNCTION public.misty_can_access_security_domain(text);
CREATE UNIQUE INDEX library_blobs_space_digest_idx ON public.library_blobs (space_id, sha256, byte_size) WHERE lifecycle_state <> 'deleted';
CREATE POLICY library_blobs_service ON public.library_blobs
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());
CREATE POLICY library_files_service ON public.library_files
    USING (public.misty_rls_is_service()) WITH CHECK (public.misty_rls_is_service());

-- Each of these repeats the start of another index of its table.
DROP INDEX public.idx_sessions_user_id;
DROP INDEX public.memory_file_versions_file_idx;
DROP INDEX public.owner_bot_card_versions_bot_idx;

ALTER TABLE public.owner_run_sources DROP COLUMN first_read_at;

-- +goose Down

SELECT 'Going back needs a backup from before this version: what it removed is gone.' AS note;
