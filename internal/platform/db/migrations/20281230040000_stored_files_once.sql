-- +goose Up
-- A file someone attached points at what is stored, and says itself how much that is. How much a person or a Space uses
-- is counted from the files and versions themselves, so no count can drift from them.
ALTER TABLE public.space_message_attachments
  ADD COLUMN blob_id text REFERENCES public.library_blobs(id) ON DELETE RESTRICT,
  ADD COLUMN byte_size bigint NOT NULL DEFAULT 0;
UPDATE public.space_message_attachments a SET blob_id = b.id, byte_size = b.byte_size
  FROM public.library_files f JOIN public.library_blobs b ON b.id = f.blob_id WHERE f.id = a.file_id;
ALTER TABLE public.space_message_attachments ALTER COLUMN blob_id SET NOT NULL, ALTER COLUMN byte_size DROP DEFAULT,
  ADD CHECK (byte_size > 0), DROP COLUMN file_id;
CREATE INDEX space_message_attachments_blob_idx ON public.space_message_attachments (blob_id);
CREATE INDEX space_message_attachments_uploader_idx ON public.space_message_attachments (uploader_user_id) INCLUDE (byte_size)
  WHERE lifecycle_state IN ('ready', 'recovery');
ALTER TABLE public.space_library_uploads ADD COLUMN blob_id text REFERENCES public.library_blobs(id) ON DELETE RESTRICT;
UPDATE public.space_library_uploads u SET blob_id = f.blob_id FROM public.library_files f WHERE f.id = u.file_id;
ALTER TABLE public.space_library_uploads DROP COLUMN file_id;
-- An upload holds room for as long as it is under way.
UPDATE public.space_library_uploads u SET state = 'expired', error_code = 'upload_expired'
  WHERE state IN ('initiated', 'uploading', 'uploaded_unverified', 'quarantined', 'scanning', 'processing')
    AND NOT EXISTS (SELECT 1 FROM public.space_upload_reservations r WHERE r.upload_id = u.id AND r.state = 'active');
CREATE INDEX space_library_uploads_under_way_idx ON public.space_library_uploads (user_id, space_id)
  WHERE state IN ('initiated', 'uploading', 'uploaded_unverified', 'quarantined', 'scanning', 'processing');
DROP TABLE public.space_storage_contributions;
DROP TABLE public.space_upload_reservations;
DROP TABLE public.space_storage_usage;
DROP TABLE public.library_files;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN RAISE EXCEPTION 'These tables were moved into others; go back by restoring a backup from before'; END $$;
-- +goose StatementEnd
