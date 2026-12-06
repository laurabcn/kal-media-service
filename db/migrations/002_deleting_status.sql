-- A media item being removed is hidden from clients and skipped by workers
-- until its files and then its row are gone, so an interrupted delete can resume.
ALTER TABLE media DROP CONSTRAINT media_status_check;
ALTER TABLE media ADD CONSTRAINT media_status_check
    CHECK (status IN ('awaiting_upload', 'queued', 'processing', 'ready', 'failed', 'deleting'));
