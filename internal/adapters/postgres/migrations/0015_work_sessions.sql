-- 0015_work_sessions.sql - work sessions and their events (S4 §6.2).
-- Forward-only migration: there is intentionally no down migration. Every
-- statement is idempotent so a partially applied run can be repeated.
--
-- work_sessions holds the S1 session record of a server-mode client, owned by
-- the user and the enrolled machine of the machine token that first wrote it;
-- neither ever changes. Columns beyond S4 §6.2 that the S1 record needs to
-- round-trip: machine_label (the label the client shows, S1 §4.1),
-- journal_user (the record's "user" field) and schema_version.
-- visibility is private | project (sessions are never org, S4 §5) and
-- defaults to private.
--
-- session_events holds the uploaded events; (session_id, seq) is the
-- idempotency of an upload: a repeated seq is ignored. seq is bigint because
-- the client numbers events with its clock in microseconds. Deleting a
-- session deletes its events (CASCADE).
--
-- The partial indexes on the session attribution of the four knowledge
-- tables serve GET /v1/sessions/{id}/records and the session-owner check of
-- record writes; only rows with an attribution are indexed.
--
-- Locks: the two CREATE TABLE statements touch nothing existing. CREATE INDEX
-- on a knowledge table takes a SHARE lock (writes wait, reads continue) while
-- it builds; lock_timeout bounds the wait for that lock to 5 s, after which the
-- migration rolls back, the server refuses to start and the upgrade is simply
-- retried.

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS work_sessions (
    id text PRIMARY KEY,
    user_id text NOT NULL,
    machine_id text NOT NULL,
    project_id text,
    harness text NOT NULL,
    native_id text NOT NULL,
    status text NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz,
    end_reason text,
    git jsonb,
    counters jsonb,
    model text,
    capture text,
    outcome text,
    outcome_note text,
    summary text,
    visibility text NOT NULL DEFAULT 'private',
    updated_at timestamptz NOT NULL,
    machine_label text NOT NULL DEFAULT '',
    journal_user text NOT NULL DEFAULT '',
    schema_version integer NOT NULL DEFAULT 1,
    CONSTRAINT work_sessions_status_check CHECK (status IN ('open', 'closed', 'abandoned')),
    CONSTRAINT work_sessions_visibility_check CHECK (visibility IN ('private', 'project'))
);
CREATE INDEX IF NOT EXISTS work_sessions_user_started_idx ON work_sessions (user_id, started_at DESC, id);
CREATE INDEX IF NOT EXISTS work_sessions_started_idx ON work_sessions (started_at DESC, id);
CREATE INDEX IF NOT EXISTS work_sessions_machine_idx ON work_sessions (machine_id, status);
CREATE INDEX IF NOT EXISTS work_sessions_project_idx ON work_sessions (project_id, started_at DESC);
CREATE INDEX IF NOT EXISTS work_sessions_native_idx ON work_sessions (native_id);
CREATE INDEX IF NOT EXISTS idx_work_sessions_status_started ON work_sessions (status, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_work_sessions_harness_started ON work_sessions (harness, started_at DESC);

CREATE TABLE IF NOT EXISTS session_events (
    session_id text NOT NULL REFERENCES work_sessions (id) ON DELETE CASCADE,
    seq bigint NOT NULL,
    at timestamptz NOT NULL,
    event text NOT NULL,
    data jsonb,
    PRIMARY KEY (session_id, seq),
    CONSTRAINT session_events_seq_check CHECK (seq > 0)
);

CREATE INDEX IF NOT EXISTS notes_session_idx ON notes (session) WHERE session <> '';
CREATE INDEX IF NOT EXISTS decisions_session_idx ON decisions (session) WHERE session <> '';
CREATE INDEX IF NOT EXISTS attempts_session_idx ON attempts (session) WHERE session <> '';
CREATE INDEX IF NOT EXISTS handoffs_session_idx ON handoffs (session) WHERE session <> '';
