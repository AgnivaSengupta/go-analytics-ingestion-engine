-- Dead-letter queue upgrade (v2 plan 1.7): explicit lifecycle + replay
-- tracking. failed_at becomes first_failed_at (it always was the first
-- failure); every further failure updates last_failed_at on the same row
-- via the partial unique index below.

ALTER TABLE dead_letter_events RENAME COLUMN error_reason TO failure_reason;
ALTER TABLE dead_letter_events RENAME COLUMN failed_at TO first_failed_at;

ALTER TABLE dead_letter_events ADD COLUMN IF NOT EXISTS error_code TEXT;
ALTER TABLE dead_letter_events ADD COLUMN IF NOT EXISTS last_failed_at TIMESTAMPTZ;
ALTER TABLE dead_letter_events ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'pending';
ALTER TABLE dead_letter_events ADD COLUMN IF NOT EXISTS replayed_at TIMESTAMPTZ;
ALTER TABLE dead_letter_events ADD COLUMN IF NOT EXISTS replay_attempts INT NOT NULL DEFAULT 0;
ALTER TABLE dead_letter_events ADD COLUMN IF NOT EXISTS replay_status TEXT NOT NULL DEFAULT 'never';

UPDATE dead_letter_events SET last_failed_at = first_failed_at WHERE last_failed_at IS NULL;

-- One row per identified poison event: repeat dead-lettering updates the
-- existing row instead of accumulating duplicates. Parse failures carry no
-- site/event identity (NULLs) and stay append-only.
CREATE UNIQUE INDEX IF NOT EXISTS uq_dead_letter_site_event
    ON dead_letter_events (site_id, event_id)
    WHERE site_id IS NOT NULL AND event_id IS NOT NULL;

-- Replay tooling scans pending rows only.
CREATE INDEX IF NOT EXISTS idx_dead_letter_pending
    ON dead_letter_events (first_failed_at)
    WHERE status = 'pending';
