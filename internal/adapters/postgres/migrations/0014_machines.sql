-- 0014_machines.sql - enrolled machines and machine-bound API tokens (S4 §6.1).
-- Forward-only migration: there is intentionally no down migration. Every
-- statement is idempotent so a partially applied run can be repeated.
--
-- machines.id is the client's machine ULID (S1 §4.1); user_id is fixed at the
-- first enrolment, and a second user presenting the same id is refused by the
-- server (machine_owned). revision is a per-machine counter that guards
-- renames and revocations; machines never enter the revisions trail.
-- Deleting a user deletes the user's machines, like api_tokens (CASCADE).
--
-- Compatibility: api_tokens gains a nullable machine_id. Every existing token
-- keeps NULL and works exactly as before; only tokens minted by machine
-- enrolment are bound.
--
-- Locks: CREATE TABLE touches nothing existing. ADD COLUMN without a default
-- is catalog-only, but the foreign key takes ACCESS EXCLUSIVE on api_tokens
-- and checks its rows (all NULL), and the partial index is built under that
-- lock; api_tokens holds one row per token, so this is short. lock_timeout
-- bounds the wait: after 5 s the migration rolls back, the server refuses to
-- start and the upgrade is simply retried.

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS machines (
    id text PRIMARY KEY,
    user_id text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name text NOT NULL,
    os text NOT NULL DEFAULT '',
    arch text NOT NULL DEFAULT '',
    engine_version text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'active',
    -- revoked_by is the user who revoked the machine ('' while active). An
    -- owner may re-enrol only a machine they revoked themselves.
    revoked_by text NOT NULL DEFAULT '',
    revision bigint NOT NULL DEFAULT 1,
    first_seen timestamptz NOT NULL,
    last_seen timestamptz NOT NULL,
    CONSTRAINT machines_id_check CHECK (id ~ '^[0-9a-hjkmnp-tv-z]{26}$'),
    CONSTRAINT machines_name_check CHECK (btrim(name) <> ''),
    CONSTRAINT machines_status_check CHECK (status IN ('active', 'revoked')),
    CONSTRAINT machines_revision_check CHECK (revision > 0)
);
-- Idempotent for a database that ran an earlier draft of this file.
ALTER TABLE machines ADD COLUMN IF NOT EXISTS revoked_by text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS machines_user_seen_idx ON machines (user_id, last_seen DESC, id);

ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS machine_id text REFERENCES machines (id) ON DELETE CASCADE;
CREATE INDEX IF NOT EXISTS api_tokens_machine_idx ON api_tokens (machine_id) WHERE machine_id IS NOT NULL;
