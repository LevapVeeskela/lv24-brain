-- 0019_proposals.sql - proposals on the server (S4 §8). Forward-only
-- migration: there is intentionally no down migration. Every statement is
-- idempotent so a partially applied run can be repeated.
--
-- A proposal is owned by a user: in server mode the table replaces the
-- machine-local proposals folder, so each user has their own proposal zone
-- and the primary key is (created_by, id) (a proposal id is derived from the
-- project, the connection and the item, so two users may hold the same id).
-- data keeps the whole domain.Proposal as JSON; the columns copy what the
-- listings filter and order by. A proposal is never shared: its owner reads
-- it, an admin reads another user's proposals through the access audit.
--
-- claim_token and claimed_until are the promotion lease: a client claims a
-- pending proposal before it creates the record (compare-and-set: one claim
-- at a time, 409 for the loser) and releases it afterwards; a claim of a
-- crashed client expires at claimed_until, so the proposal is never stuck.
--
-- Locks: the table is new; nothing existing is locked. lock_timeout matches
-- 0013-0016 so a stuck upgrade rolls back and is retried.

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS proposals (
    created_by text NOT NULL,
    id text NOT NULL,
    project_id text NOT NULL,
    kind text NOT NULL,
    status text NOT NULL,
    connection_id text NOT NULL DEFAULT '',
    rule text NOT NULL DEFAULT '',
    data jsonb NOT NULL,
    claim_token text NOT NULL DEFAULT '',
    claimed_until timestamptz,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    PRIMARY KEY (created_by, id),
    CONSTRAINT proposals_status_check CHECK (status IN ('pending', 'stale', 'promoted', 'dismissed')),
    -- The kinds of domain.ProposalKind; a test compares the lists.
    CONSTRAINT proposals_kind_check CHECK (kind IN ('decision', 'attempt', 'note', 'idea'))
);
-- GET /v1/proposals?project=, newest update first.
CREATE INDEX IF NOT EXISTS proposals_owner_project_idx ON proposals (created_by, project_id, updated_at DESC, id);
