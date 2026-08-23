DROP INDEX IF EXISTS idx_dead_letter_pending;
DROP INDEX IF EXISTS uq_dead_letter_site_event;

ALTER TABLE dead_letter_events DROP COLUMN IF EXISTS replay_status;
ALTER TABLE dead_letter_events DROP COLUMN IF EXISTS replay_attempts;
ALTER TABLE dead_letter_events DROP COLUMN IF EXISTS replayed_at;
ALTER TABLE dead_letter_events DROP COLUMN IF EXISTS status;
ALTER TABLE dead_letter_events DROP COLUMN IF EXISTS last_failed_at;
ALTER TABLE dead_letter_events DROP COLUMN IF EXISTS error_code;

ALTER TABLE dead_letter_events RENAME COLUMN first_failed_at TO failed_at;
ALTER TABLE dead_letter_events RENAME COLUMN failure_reason TO error_reason;
