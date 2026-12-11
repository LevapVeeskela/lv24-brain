-- 0020_dataset_jobs.sql - dataset jobs on the server and the user dataset
-- consent (S6 §7, §8). Forward-only migration: there is intentionally no
-- down migration. Every statement is idempotent so a partially applied run
-- can be repeated.
--
-- users.dataset_consent is a user's consent to dataset use of their data:
-- none (the default for every existing and new user), own or org. The
-- column is added with a constant default, which PostgreSQL 11+ stores in
-- the catalog without rewriting the table.
--
-- dataset_jobs holds one row per job. request and result keep the domain
-- values as JSON; the columns copy what the queue and the listings filter
-- and order by. projects is the set of projects the requester could read when
-- the job was created; the job reads no other. A job's files live under the
-- server data directory, named by the job id; the row never holds record
-- text. user_id references users with ON DELETE CASCADE: deleting an
-- account deletes its jobs (the server sweep then removes the files of jobs
-- that have no row).
--
-- Locks: users gets ADD COLUMN with a constant default (a short ACCESS
-- EXCLUSIVE lock, no rewrite) and, from the new foreign key, a SHARE ROW
-- EXCLUSIVE lock on users while the empty job table is created. lock_timeout
-- matches 0013-0019 so a stuck upgrade rolls back and is retried.

SET LOCAL lock_timeout = '5s';

ALTER TABLE users ADD COLUMN IF NOT EXISTS dataset_consent text NOT NULL DEFAULT 'none';

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'users_dataset_consent_check') THEN
        -- The values of domain.DatasetConsents; a test compares the lists.
        ALTER TABLE users ADD CONSTRAINT users_dataset_consent_check
            CHECK (dataset_consent IN ('none', 'own', 'org'));
    END IF;
END $$;

CREATE TABLE IF NOT EXISTS dataset_jobs (
    id text PRIMARY KEY,
    user_id text NOT NULL,
    scope text NOT NULL,
    status text NOT NULL,
    recipe text NOT NULL,
    projects text[] NOT NULL DEFAULT '{}',
    request jsonb NOT NULL,
    reason text NOT NULL DEFAULT '',
    error_code text NOT NULL DEFAULT '',
    error_message text NOT NULL DEFAULT '',
    result jsonb,
    created_at timestamptz NOT NULL,
    started_at timestamptz,
    finished_at timestamptz,
    expires_at timestamptz NOT NULL,
    CONSTRAINT dataset_jobs_user_fk FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE,
    -- The values of domain.DatasetJobScopes and domain.DatasetJobStatuses; a
    -- test compares the lists.
    CONSTRAINT dataset_jobs_scope_check CHECK (scope IN ('me', 'org')),
    CONSTRAINT dataset_jobs_status_check CHECK (status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled'))
);
-- GET /v1/datasets: a user's jobs, newest first.
CREATE INDEX IF NOT EXISTS dataset_jobs_user_idx ON dataset_jobs (user_id, created_at DESC, id);
-- The queue (oldest queued first) and the restart recovery (running).
CREATE INDEX IF NOT EXISTS dataset_jobs_status_idx ON dataset_jobs (status, created_at, id);
-- Retention.
CREATE INDEX IF NOT EXISTS dataset_jobs_expires_idx ON dataset_jobs (expires_at);
