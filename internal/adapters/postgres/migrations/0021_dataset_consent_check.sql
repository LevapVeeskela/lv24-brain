-- 0021_dataset_consent_check.sql - repairs users_dataset_consent_check.
-- Forward-only migration: there is intentionally no down migration. It is
-- idempotent.
--
-- 0020 added the check only when no constraint of that name existed in the
-- whole database: its lookup was not scoped to the users table, so a schema
-- migrated while another schema of the same database already had the
-- constraint was left without it. 0020 stays as applied (applied migrations
-- are immutable); this migration adds the check to the users table of the
-- current schema when that table lacks it. The values are those of
-- domain.DatasetConsents, as in 0020.
--
-- Locks: ADD CONSTRAINT ... CHECK takes an ACCESS EXCLUSIVE lock on users
-- and scans it once to validate the rows; every row holds a value 0020's
-- column default and the server wrote, so the scan finds none to refuse.
-- lock_timeout matches 0013-0020 so a stuck upgrade rolls back and is retried.

SET LOCAL lock_timeout = '5s';

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                   WHERE conrelid = 'users'::regclass AND conname = 'users_dataset_consent_check') THEN
        ALTER TABLE users ADD CONSTRAINT users_dataset_consent_check
            CHECK (dataset_consent IN ('none', 'own', 'org'));
    END IF;
END $$;
