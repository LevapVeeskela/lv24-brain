-- 0011_record_attribution.sql - session and harness attribution on records.
ALTER TABLE notes
    ADD COLUMN IF NOT EXISTS session text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS harness text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_session text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_harness text NOT NULL DEFAULT '';

ALTER TABLE decisions
    ADD COLUMN IF NOT EXISTS session text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS harness text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_session text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_harness text NOT NULL DEFAULT '';

ALTER TABLE attempts
    ADD COLUMN IF NOT EXISTS session text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS harness text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_session text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_harness text NOT NULL DEFAULT '';

ALTER TABLE handoffs
    ADD COLUMN IF NOT EXISTS session text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS harness text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_session text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS last_harness text NOT NULL DEFAULT '';
