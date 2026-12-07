-- 0013_record_visibility.sql - visibility of knowledge records (S4 §5).
-- Forward-only migration: there is intentionally no down migration. Every
-- statement is idempotent so a partially applied run can be repeated.
--
-- visibility is private | project | org. Every existing row, including rows
-- with an unknown owner (created_by = ''), reads as 'project', so nothing
-- changes in who can read what until someone writes 'private' or 'org'.
--
-- Lock and duration on a large table: ADD COLUMN with a constant default is
-- a catalog-only change since PostgreSQL 11 (no table rewrite, no UPDATE of
-- existing rows; they read the default). It still takes an ACCESS EXCLUSIVE
-- lock on each of the four tables, held until the migration transaction
-- commits. A lock request that waits also blocks every later reader of that
-- table, so lock_timeout is short: each lock waits at most 5 s, after which
-- the whole migration rolls back (releasing the locks already taken), the
-- server refuses to start, and the upgrade is simply retried (every statement
-- is idempotent).
-- The CHECK constraints are added NOT VALID and intentionally never
-- validated: VALIDATE CONSTRAINT would scan every row for nothing, since every
-- existing row holds the default 'project'; new and updated rows are checked.
-- No index is added (the filter runs on rows already narrowed by project or
-- primary key), so nothing builds under the lock.
--
-- work_sessions gets the same column when it is created (S4 WP4, default
-- 'private').

SET LOCAL lock_timeout = '5s';

ALTER TABLE notes ADD COLUMN IF NOT EXISTS visibility text NOT NULL DEFAULT 'project';
ALTER TABLE decisions ADD COLUMN IF NOT EXISTS visibility text NOT NULL DEFAULT 'project';
ALTER TABLE attempts ADD COLUMN IF NOT EXISTS visibility text NOT NULL DEFAULT 'project';
ALTER TABLE handoffs ADD COLUMN IF NOT EXISTS visibility text NOT NULL DEFAULT 'project';

ALTER TABLE notes DROP CONSTRAINT IF EXISTS notes_visibility_check;
ALTER TABLE notes ADD CONSTRAINT notes_visibility_check
    CHECK (visibility IN ('private', 'project', 'org')) NOT VALID;
ALTER TABLE decisions DROP CONSTRAINT IF EXISTS decisions_visibility_check;
ALTER TABLE decisions ADD CONSTRAINT decisions_visibility_check
    CHECK (visibility IN ('private', 'project', 'org')) NOT VALID;
ALTER TABLE attempts DROP CONSTRAINT IF EXISTS attempts_visibility_check;
ALTER TABLE attempts ADD CONSTRAINT attempts_visibility_check
    CHECK (visibility IN ('private', 'project', 'org')) NOT VALID;
ALTER TABLE handoffs DROP CONSTRAINT IF EXISTS handoffs_visibility_check;
ALTER TABLE handoffs ADD CONSTRAINT handoffs_visibility_check
    CHECK (visibility IN ('private', 'project', 'org')) NOT VALID;
