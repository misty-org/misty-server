-- +goose Up
-- Existing schedules retain the original sender's ordinary queue delivery.
ALTER TABLE space_schedules ADD COLUMN target_device_id TEXT NOT NULL DEFAULT '';
ALTER TABLE space_workflow_runs ADD COLUMN target_device_id TEXT NOT NULL DEFAULT '';

-- +goose Down
-- A downgraded worker cannot honor a host pin.
UPDATE space_schedules SET enabled=FALSE,next_run_at=NULL WHERE target_device_id<>'';
UPDATE space_workflow_runs SET status='cancelled',pending_approval_json=NULL,finished_at=now()
WHERE target_device_id<>'' AND status='waiting_approval';
ALTER TABLE space_schedules DROP COLUMN target_device_id;
ALTER TABLE space_workflow_runs DROP COLUMN target_device_id;
