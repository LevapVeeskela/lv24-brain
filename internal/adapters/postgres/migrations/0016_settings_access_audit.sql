-- 0016_settings_access_audit.sql - runtime settings and the audit of reads
-- (S4 §7, §9). Forward-only migration: there is intentionally no down
-- migration. Every statement is idempotent so a partially applied run can be
-- repeated.
--
-- server_settings holds only the keys an operator set; a key without a row
-- takes its default from the engine's settings table (internal/domain). The
-- engine validates keys and values; value is the JSON value of the key.
-- updated_by is the user id of the last writer.
--
-- access_audit records reads of other users' private data by admins and
-- superadmins: one row per entity for a detail read, one row per subject
-- user and record kind with count for a list. count is a column beyond S4
-- §9 so reason keeps only the reason the reader gave (X-Access-Reason).
-- action is read, list, stream or write (the record returned by a write).
--
-- Locks: both tables are new; nothing existing is locked. lock_timeout
-- matches 0013-0015 so a stuck upgrade rolls back and is retried.

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS server_settings (
    key text PRIMARY KEY,
    value jsonb NOT NULL,
    updated_by text,
    updated_at timestamptz
);

CREATE TABLE IF NOT EXISTS access_audit (
    id bigserial PRIMARY KEY,
    at timestamptz NOT NULL,
    actor_id text NOT NULL,
    subject_user_id text NOT NULL,
    entity_kind text NOT NULL,
    entity_id text,
    action text NOT NULL,
    route text,
    reason text,
    count integer NOT NULL DEFAULT 1,
    CONSTRAINT access_audit_count_check CHECK (count > 0)
);
-- GET /v1/access-audit/mine and the subject filter, newest first.
CREATE INDEX IF NOT EXISTS access_audit_subject_idx ON access_audit (subject_user_id, id DESC);
-- The actor filter of GET /v1/access-audit.
CREATE INDEX IF NOT EXISTS access_audit_actor_idx ON access_audit (actor_id, id DESC);
-- since/until filters and the retention sweep.
CREATE INDEX IF NOT EXISTS access_audit_at_idx ON access_audit (at, id);
