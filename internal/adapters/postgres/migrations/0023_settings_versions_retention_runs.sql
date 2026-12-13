-- 0023_settings_versions_retention_runs.sql - a version per setting key for
-- the console's write guard, and the state of the last retention run for
-- GET /v1/admin/status (S5 /admin/settings, /admin/health). Forward-only
-- migration: there is intentionally no down migration. It is idempotent.
--
-- server_setting_versions counts the changes of one key, a clear included,
-- so it survives the clear that deletes the server_settings row. A key
-- without a row has version 0 (never changed since this migration). PUT
-- /v1/settings/{key} with expectedVersion compares under the key's advisory
-- lock and refuses a stale write with 409 conflict.
--
-- retention_runs holds one row (id 1): the last finished sweep of any
-- replica, with its outcome and the rows each table lost in it. Older runs
-- stay in the server log only.
--
-- Locks: both tables are new; nothing existing is locked. lock_timeout
-- matches 0013-0022 so a stuck upgrade rolls back and is retried.

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS server_setting_versions (
    key text PRIMARY KEY,
    version bigint NOT NULL,
    CONSTRAINT server_setting_versions_version_check CHECK (version > 0)
);

CREATE TABLE IF NOT EXISTS retention_runs (
    id smallint PRIMARY KEY,
    started_at timestamptz NOT NULL,
    finished_at timestamptz NOT NULL,
    outcome text NOT NULL,
    removed jsonb NOT NULL,
    error text,
    CONSTRAINT retention_runs_single_row CHECK (id = 1),
    CONSTRAINT retention_runs_outcome_check CHECK (outcome IN ('completed', 'failed'))
);
