-- 0022_user_disabled.sql - a user can be disabled (S5 /admin/users). Forward-
-- only migration: there is intentionally no down migration. It is idempotent.
--
-- users.disabled_at is NULL for an enabled account and the instant it was
-- disabled otherwise. A disabled account keeps its records, sessions and
-- machines; every credential of it refuses (sign-in, refresh, API and
-- machine tokens, event-stream tickets) until it is enabled again.
--
-- Locks: ADD COLUMN without a default is a catalog-only change under a short
-- ACCESS EXCLUSIVE lock on users; nothing is rewritten. lock_timeout matches
-- 0013-0021 so a stuck upgrade rolls back and is retried.

SET LOCAL lock_timeout = '5s';

ALTER TABLE users ADD COLUMN IF NOT EXISTS disabled_at timestamptz;
