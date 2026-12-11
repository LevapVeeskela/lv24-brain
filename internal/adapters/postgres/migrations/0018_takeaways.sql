-- 0018_takeaways.sql - takeaways, their votes and their status trail on the
-- server (S4 §8, S2 §4). Forward-only migration: there is intentionally no
-- down migration. Every statement is idempotent so a partially applied run
-- can be repeated.
--
-- takeaways keeps the whole S2 takeaway (domain.Takeaway) as JSON in data and
-- copies the fields every listing filters or orders by into columns.
-- project_id is '' for a takeaway of scope global. created_by is the user who
-- created it and never changes; visibility is private | project | org with
-- the S4 §5 rule (default from the setting visibility.takeaways). updated_at
-- is the compare-and-swap revision (whole seconds, as in the file store).
--
-- idempotency_key is the id the server derives from a creator's
-- Idempotency-Key (empty without one) and request_hash the hash of the create
-- request: a repeat with the same key and body replays the takeaway, the same
-- key with another body is refused.
--
-- search_tsv is the full-text column of GET /v1/takeaways?query=: the
-- trigger and the recommendation with weight A, the body with weight B, in
-- the 'simple' configuration the record search uses (0007).
--
-- takeaway_votes holds one helpful/unhelpful vote per user and takeaway
-- (S2 §9: votes order injection, so the server bounds them per voter). A
-- deleted takeaway deletes its votes.
--
-- takeaway_status_log is the status trail: one row per status change with
-- the user who made it and the optional reason; it carries no takeaway text.
--
-- Locks: the tables are new; nothing existing is locked. lock_timeout matches
-- 0013-0016 so a stuck upgrade rolls back and is retried.

SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS takeaways (
    id text PRIMARY KEY,
    project_id text NOT NULL DEFAULT '',
    scope text NOT NULL,
    polarity text NOT NULL,
    status text NOT NULL,
    origin text NOT NULL,
    fingerprint text NOT NULL DEFAULT '',
    data jsonb NOT NULL,
    created_by text NOT NULL DEFAULT '',
    visibility text NOT NULL DEFAULT 'private',
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    idempotency_key text NOT NULL DEFAULT '',
    request_hash text NOT NULL DEFAULT '',
    search_tsv tsvector GENERATED ALWAYS AS (
        setweight(to_tsvector('simple', coalesce(data->>'trigger', '') || ' ' ||
            coalesce(data->>'recommendation', '')), 'A') ||
        setweight(to_tsvector('simple', coalesce(data->>'body', '')), 'B')
    ) STORED,
    -- The enums of domain.Takeaway; a test compares the lists.
    CONSTRAINT takeaways_status_check CHECK (status IN ('proposed', 'accepted', 'rejected', 'retired')),
    CONSTRAINT takeaways_scope_check CHECK (scope IN ('project', 'harness', 'global')),
    CONSTRAINT takeaways_polarity_check CHECK (polarity IN ('positive', 'negative')),
    CONSTRAINT takeaways_origin_check CHECK (origin IN ('agent', 'worker', 'human')),
    CONSTRAINT takeaways_visibility_check CHECK (visibility IN ('private', 'project', 'org'))
);
-- GET /v1/takeaways?project=, newest revision first.
CREATE INDEX IF NOT EXISTS takeaways_project_idx ON takeaways (project_id, updated_at DESC, id);
-- Listings across projects and the status filter of review.
CREATE INDEX IF NOT EXISTS takeaways_status_idx ON takeaways (status, updated_at DESC, id);
-- The owner's private takeaways.
CREATE INDEX IF NOT EXISTS takeaways_owner_idx ON takeaways (created_by, updated_at DESC);
-- One takeaway per creator and Idempotency-Key.
CREATE UNIQUE INDEX IF NOT EXISTS takeaways_idempotency_idx ON takeaways (created_by, idempotency_key)
    WHERE idempotency_key <> '';
-- GET /v1/takeaways?query=.
CREATE INDEX IF NOT EXISTS takeaways_search_tsv_idx ON takeaways USING GIN (search_tsv);

CREATE TABLE IF NOT EXISTS takeaway_votes (
    takeaway_id text NOT NULL REFERENCES takeaways (id) ON DELETE CASCADE,
    user_id text NOT NULL,
    helpful boolean NOT NULL,
    at timestamptz NOT NULL,
    PRIMARY KEY (takeaway_id, user_id)
);

CREATE TABLE IF NOT EXISTS takeaway_status_log (
    id bigserial PRIMARY KEY,
    takeaway_id text NOT NULL REFERENCES takeaways (id) ON DELETE CASCADE,
    from_status text NOT NULL,
    to_status text NOT NULL,
    actor_id text NOT NULL DEFAULT '',
    reason text NOT NULL DEFAULT '',
    at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS takeaway_status_log_takeaway_idx ON takeaway_status_log (takeaway_id, id);
